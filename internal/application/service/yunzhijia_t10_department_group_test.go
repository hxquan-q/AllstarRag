package service

// T10 TDD 红阶段：云之家部门 → 权限组（AC-6 / AC-14，用户 2026-12-03 定稿
// 「部门组以同步完全覆盖，个人例外保留」）。
//
// 本轮锁定的实现契约（测试用运行时类型断言检查，缺失时直接给出红证据）：
//   func (l *YunzhijiaLifecycle) WithPermissionGroups(
//       repo interfaces.PermissionGroupRepository,
//   ) *YunzhijiaLifecycle
//   func (s *YunzhijiaSyncService) WithSingleTenantService(
//       svc interfaces.SingleTenantService,
//   ) *YunzhijiaSyncService
//
// 行为契约：
//   - 外壳开启：员工 TenantID 固定为 single_tenant.default_tenant_id（10024）；
//     外壳关闭/未接线：保持旧 TenantDefault/TenantHR 映射。
//   - 在职员工部门 trim 后非空：EnsureDepartmentGroup(tenant, dept, dept)，
//     并 AddMember(tenant, groupID, userID) 写入 permission_group_members。
//   - 部门 trim 后为空：不建组、不加成员，记 unknown_department（只对 active）。
//   - 部门组成员以同步为准（完全覆盖）：除目标部门组外，用户在本租户的其它
//     部门组成员行必须移除；手工移除的目标组成员必须被加回。
//   - 个人例外 permission_user_grants 不随同步变化；全员组不写显式成员行。
//   - blocked / 管理员封禁 / 组操作失败：不误写、不误删（错误向上传递）。
//
// 「与员工 upsert 同事务」在现有窄接口下无法用替身观测 DB 事务；本文件验证
// 「组写入属于同一次 ApplyEmployee 处理单元且失败向上传递」，DB 原子性作为
// open question 交队长（见 05-tests）。
//
// 所有姓名、open_id、userId 均为占位数据，不使用真实员工信息。

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const (
	yzjT10TenantDefault uint64 = 10024
	yzjT10TenantHR      uint64 = 10022
)

// ---------------------------------------------------------------------------
// 契约注入（运行时检查；缺失即红）
// ---------------------------------------------------------------------------

type yzjT10PermissionGroupInjector interface {
	WithPermissionGroups(repo interfaces.PermissionGroupRepository) *YunzhijiaLifecycle
}

type yzjT10SingleTenantInjector interface {
	WithSingleTenantService(svc interfaces.SingleTenantService) *YunzhijiaSyncService
}

func yzjT10InjectGroups(
	t *testing.T, lifecycle *YunzhijiaLifecycle, repo interfaces.PermissionGroupRepository,
) {
	t.Helper()
	injector, ok := any(lifecycle).(yzjT10PermissionGroupInjector)
	if !ok {
		t.Fatalf("T10 契约缺失：*YunzhijiaLifecycle 必须提供 " +
			"WithPermissionGroups(interfaces.PermissionGroupRepository) *YunzhijiaLifecycle")
	}
	injector.WithPermissionGroups(repo)
}

func yzjT10InjectShell(
	t *testing.T, syncSvc *YunzhijiaSyncService, svc interfaces.SingleTenantService,
) {
	t.Helper()
	injector, ok := any(syncSvc).(yzjT10SingleTenantInjector)
	if !ok {
		t.Fatalf("T10 契约缺失：*YunzhijiaSyncService 必须提供 " +
			"WithSingleTenantService(interfaces.SingleTenantService) *YunzhijiaSyncService")
	}
	injector.WithSingleTenantService(svc)
}

// yzjT10SingleTenant 是单租户外壳开关替身。
type yzjT10SingleTenant struct {
	enabled   bool
	defaultID uint64
}

func (s *yzjT10SingleTenant) IsEnabled() bool          { return s.enabled }
func (s *yzjT10SingleTenant) DefaultTenantID() uint64  { return s.defaultID }
func (s *yzjT10SingleTenant) PlatformTenantID() uint64 { return 10000 }
func (s *yzjT10SingleTenant) DefaultRole() string      { return "viewer" }

// ---------------------------------------------------------------------------
// 权限组仓储替身（并发安全；只实现 T10 需要的读写）
// ---------------------------------------------------------------------------

type yzjT10GroupRepo struct {
	interfaces.PermissionGroupRepository

	mu      sync.Mutex
	groups  map[string]*types.PermissionGroup // id -> group
	deptIdx map[string]string                 // tenant|dept -> id
	members map[string]map[string]struct{}    // groupID -> userID set
	grants  map[string]map[string]struct{}    // tenant|user|type -> resource set
	nextID  int

	ensureCalls int
	addCalls    int
	removeCalls int
	ensureErr   error
	listErr     error
	addErr      error
	removeErr   error
}

func newYZJT10GroupRepo() *yzjT10GroupRepo {
	return &yzjT10GroupRepo{
		groups:  map[string]*types.PermissionGroup{},
		deptIdx: map[string]string{},
		members: map[string]map[string]struct{}{},
		grants:  map[string]map[string]struct{}{},
	}
}

func yzjT10DeptKey(tenantID uint64, dept string) string {
	return fmt.Sprintf("%d|%s", tenantID, dept)
}

func (r *yzjT10GroupRepo) EnsureDepartmentGroup(
	_ context.Context, tenantID uint64, departmentKey, name string,
) (*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureCalls++
	if r.ensureErr != nil {
		return nil, r.ensureErr
	}
	key := yzjT10DeptKey(tenantID, departmentKey)
	if id, ok := r.deptIdx[key]; ok {
		return r.groups[id], nil
	}
	r.nextID++
	group := &types.PermissionGroup{
		ID:            fmt.Sprintf("group-%d", r.nextID),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
	}
	r.groups[group.ID] = group
	r.deptIdx[key] = group.ID
	return group, nil
}

func (r *yzjT10GroupRepo) EnsureAllMembersGroup(
	_ context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, group := range r.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			return group, nil
		}
	}
	r.nextID++
	group := &types.PermissionGroup{
		ID:           fmt.Sprintf("group-%d", r.nextID),
		TenantID:     tenantID,
		Name:         name,
		IsAllMembers: true,
	}
	r.groups[group.ID] = group
	return group, nil
}

func (r *yzjT10GroupRepo) ListGroupsByMember(
	_ context.Context, tenantID uint64, userID string,
) ([]*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listErr != nil {
		return nil, r.listErr
	}
	var out []*types.PermissionGroup
	for groupID, users := range r.members {
		if _, ok := users[userID]; !ok {
			continue
		}
		if group := r.groups[groupID]; group != nil && group.TenantID == tenantID {
			out = append(out, group)
		}
	}
	return out, nil
}

func (r *yzjT10GroupRepo) ListAllMembersGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listErr != nil {
		return nil, r.listErr
	}
	var out []*types.PermissionGroup
	for _, group := range r.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			out = append(out, group)
		}
	}
	return out, nil
}

func (r *yzjT10GroupRepo) AddMember(
	_ context.Context, _ uint64, groupID, userID string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addCalls++
	if r.addErr != nil {
		return r.addErr
	}
	if r.members[groupID] == nil {
		r.members[groupID] = map[string]struct{}{}
	}
	r.members[groupID][userID] = struct{}{}
	return nil
}

func (r *yzjT10GroupRepo) RemoveMember(
	_ context.Context, _ uint64, groupID, userID string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeCalls++
	if r.removeErr != nil {
		return r.removeErr
	}
	delete(r.members[groupID], userID)
	return nil
}

func (r *yzjT10GroupRepo) AddUserGrant(
	_ context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	if r.grants[key] == nil {
		r.grants[key] = map[string]struct{}{}
	}
	r.grants[key][resourceID] = struct{}{}
	return nil
}

func (r *yzjT10GroupRepo) RemoveUserGrant(
	_ context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	delete(r.grants[key], resourceID)
	return nil
}

func (r *yzjT10GroupRepo) ListUserGrantIDs(
	_ context.Context, tenantID uint64, userID, resourceType string,
) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	out := make([]string, 0, len(r.grants[key]))
	for id := range r.grants[key] {
		out = append(out, id)
	}
	return out, nil
}

func (r *yzjT10GroupRepo) snapshotCounts() (ensure, add, remove, groups int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureCalls, r.addCalls, r.removeCalls, len(r.groups)
}

func (r *yzjT10GroupRepo) groupByDept(tenantID uint64, dept string) *types.PermissionGroup {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.deptIdx[yzjT10DeptKey(tenantID, dept)]
	if !ok {
		return nil
	}
	return r.groups[id]
}

func (r *yzjT10GroupRepo) hasMember(groupID, userID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.members[groupID][userID]
	return ok
}

func (r *yzjT10GroupRepo) memberCount(groupID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.members[groupID])
}

func (r *yzjT10GroupRepo) departmentGroups() []*types.PermissionGroup {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*types.PermissionGroup
	for _, group := range r.groups {
		if !group.IsAllMembers {
			out = append(out, group)
		}
	}
	return out
}

func (r *yzjT10GroupRepo) hasGrant(tenantID uint64, userID, resourceType, resourceID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	_, ok := r.grants[key][resourceID]
	return ok
}

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------

func yzjT10NewLifecycle(
	t *testing.T, groups interfaces.PermissionGroupRepository,
) (*YunzhijiaLifecycle, *yzjT06UserRepo, *yzjT06MemberService, *yzjT06EmployeeRepo) {
	t.Helper()
	users := newYZJT06UserRepo()
	members := newYZJT06MemberService()
	employees := newYZJT06EmployeeRepo()
	lifecycle := yzjT06NewLifecycle(yzjT06Config(true), users, members, employees)
	yzjT10InjectGroups(t, lifecycle, groups)
	return lifecycle, users, members, employees
}

func yzjT10SeedActiveEmployee(
	t *testing.T,
	users *yzjT06UserRepo,
	members *yzjT06MemberService,
	employees *yzjT06EmployeeRepo,
	userID, openID, department string,
) *types.YunzhijiaEmployee {
	t.Helper()
	user := yzjT06SeedActiveUser(users, userID)
	user.TenantID = yzjT10TenantDefault
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	employee := yzjT06Employee(openID, "占位员工"+openID, yzjT10TenantDefault)
	employee.Department = department
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employees, employee)
	return employee
}

func yzjT10SeedGroup(
	t *testing.T, groups *yzjT10GroupRepo, tenantID uint64, department string, userIDs ...string,
) *types.PermissionGroup {
	t.Helper()
	group, err := groups.EnsureDepartmentGroup(context.Background(), tenantID, department, department)
	require.NoError(t, err)
	for _, userID := range userIDs {
		require.NoError(t, groups.AddMember(context.Background(), tenantID, group.ID, userID))
	}
	return group
}

// ---------------------------------------------------------------------------
// 1. 外壳开关与固定 10024
// ---------------------------------------------------------------------------

func TestYunzhijiaT10EnabledFixesTenantToDefault(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{
		enabled: true, defaultID: yzjT10TenantDefault,
	})

	hrTenant, known := syncSvc.departmentTenant(`研发中心\人力资源部`)
	require.True(t, known)
	require.Equal(t, yzjT10TenantDefault, hrTenant,
		"外壳开启时员工 tenant_id 必须固定为默认空间，不再走 TenantHR")

	row := syncSvc.employeeRow(
		yunzhijia.Employee{OpenID: "open-t10-hr", Name: "占位员工", Department: "人力资源部"},
		types.YunzhijiaEmployeeStatusActive, time.Now(),
	)
	require.Equal(t, yzjT10TenantDefault, row.TenantID)
}

func TestYunzhijiaT10DisabledKeepsLegacyTenantMapping(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{
		enabled: false, defaultID: yzjT10TenantDefault,
	})

	hrTenant, known := syncSvc.departmentTenant("人力资源部")
	require.True(t, known)
	require.Equal(t, yzjT10TenantHR, hrTenant, "外壳关闭时必须保持旧 TenantHR 行为")

	defaultTenant, known := syncSvc.departmentTenant("研发中心")
	require.True(t, known)
	require.Equal(t, yzjT10TenantDefault, defaultTenant)

	emptyTenant, known := syncSvc.departmentTenant("   ")
	require.False(t, known, "空部门仍按未知部门处理")
	require.Equal(t, yzjT10TenantDefault, emptyTenant)
}

func TestYunzhijiaT10NilShellKeepsLegacyTenantMapping(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	hrTenant, known := syncSvc.departmentTenant("人力资源部")
	require.True(t, known)
	require.Equal(t, yzjT10TenantHR, hrTenant, "未接线外壳时必须保持旧行为")
}

func TestYunzhijiaT10EnabledButZeroDefaultFallsBackToLegacy(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	yzjT10InjectShell(t, syncSvc, &yzjT10SingleTenant{enabled: true, defaultID: 0})
	hrTenant, _ := syncSvc.departmentTenant("人力资源部")
	require.Equal(t, yzjT10TenantHR, hrTenant,
		"默认空间 ID 未配置时不得把员工租户写成 0，按 fail-safe 回落旧映射")
}

// ---------------------------------------------------------------------------
// 2. 空部门异常：只对 active 记 unknown_department（修 32 条误报）
// ---------------------------------------------------------------------------

func TestYunzhijiaT10BuildPlanUnknownDepartmentOnlyActive(t *testing.T) {
	syncSvc := NewYunzhijiaSyncService(yzjT06Config(true), nil, nil, nil, nil)
	plan := syncSvc.buildPlan(&yzjFetched{
		active: []yunzhijia.Employee{
			{OpenID: "open-t10-active-empty", Name: "占位在职空部门", Department: "   "},
			{OpenID: "open-t10-active-dept", Name: "占位在职有部门", Department: "研发中心"},
		},
		inactive: []yunzhijia.Employee{
			{OpenID: "open-t10-inactive-empty", Name: "占位离职空部门", Department: ""},
		},
	})

	require.Equal(t, 1, yzjT05AnomalyCount(
		plan.anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-active-empty"),
		"在职空部门必须记 unknown_department")
	require.Equal(t, 0, yzjT05AnomalyCount(
		plan.anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-inactive-empty"),
		"离职空部门不得再记 unknown_department（修复 32 条误报）")
	require.Len(t, plan.active, 2, "空部门在职员工仍需进入同步，只是没有部门组")
	require.Len(t, plan.inactive, 1)
}

func TestYunzhijiaT10RunAnomaliesOnlyActiveUnknownDepartment(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 2,
		yzjT05Employee("open-t10-run-active-empty", "占位在职空部门", ""),
		yzjT05Employee("open-t10-run-active-dept", "占位在职有部门", "研发中心"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 1,
		yzjT05Employee("open-t10-run-inactive-empty", "占位离职空部门", ""),
	))
	syncSvc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), client, newYZJT05EmployeeRepo(), &yzjT05RunRepo{}, newYZJT05Lifecycle())

	run, err := syncSvc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	anomalies := yzjT05RunAnomalies(t, run)
	require.True(t, yzjT05HasAnomaly(
		anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-run-active-empty"))
	require.False(t, yzjT05HasAnomaly(
		anomalies, types.YunzhijiaAnomalyUnknownDepartment, "open-t10-run-inactive-empty"))
}

// ---------------------------------------------------------------------------
// 3. 新部门自动建同名组 + 成员写入 permission_group_members
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ApplyEmployeeCreatesDepartmentGroupAndMember(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-new-dept", "open-t10-new-dept", " 研发中心 ")

	// 个人例外必须不随同步变化。
	require.NoError(t, groups.AddUserGrant(
		context.Background(), yzjT10TenantDefault, "u-t10-new-dept", types.PermissionResourceKB, "kb-grant"))

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	group := groups.groupByDept(yzjT10TenantDefault, "研发中心")
	require.NotNil(t, group, "首次同步必须自动创建 trim 后的同名部门组")
	require.Equal(t, "研发中心", group.Name)
	require.False(t, group.IsAllMembers)
	require.True(t, groups.hasMember(group.ID, "u-t10-new-dept"),
		"成员关系必须写入 permission_group_members（唯一事实源）")
	require.True(t, groups.hasGrant(
		yzjT10TenantDefault, "u-t10-new-dept", types.PermissionResourceKB, "kb-grant"),
		"个人例外不得被同步覆盖")
}

func TestYunzhijiaT10NewAccountGetsDepartmentGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, _, _ := yzjT10NewLifecycle(t, groups)
	employee := yzjT06Employee("open-t10-brand-new", "占位新员工", yzjT10TenantDefault)
	employee.Department = "交付中心"

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.Equal(t, types.YunzhijiaAccountResultCreated, result)
	require.Len(t, users.createCalls, 1)

	group := groups.groupByDept(yzjT10TenantDefault, "交付中心")
	require.NotNil(t, group)
	require.True(t, groups.hasMember(group.ID, users.createCalls[0].ID),
		"新开号员工也必须在同一次同步内写入部门组")
}

func TestYunzhijiaT10RepeatedSyncIsIdempotent(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-idem", "open-t10-idem", "研发中心")

	for i := 0; i < 2; i++ {
		_, err := lifecycle.ApplyEmployee(context.Background(), employee)
		require.NoError(t, err)
	}

	require.Len(t, groups.departmentGroups(), 1, "重复同步只能保留一行部门组")
	group := groups.groupByDept(yzjT10TenantDefault, "研发中心")
	require.NotNil(t, group)
	require.Equal(t, 1, groups.memberCount(group.ID), "重复同步不得产生重复成员行")
}

func TestYunzhijiaT10ConcurrentSyncCreatesSingleGroupRow(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	first := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-conc-a", "open-t10-conc-a", "并发部门")
	second := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-conc-b", "open-t10-conc-b", "并发部门")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, employee := range []*types.YunzhijiaEmployee{first, second} {
		wg.Add(1)
		go func(emp *types.YunzhijiaEmployee) {
			defer wg.Done()
			_, err := lifecycle.ApplyEmployee(context.Background(), emp)
			errs <- err
		}(employee)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Len(t, groups.departmentGroups(), 1, "并发同步同一部门只能建一行组")
	group := groups.groupByDept(yzjT10TenantDefault, "并发部门")
	require.NotNil(t, group)
	require.True(t, groups.hasMember(group.ID, "u-t10-conc-a"))
	require.True(t, groups.hasMember(group.ID, "u-t10-conc-b"))
}

// ---------------------------------------------------------------------------
// 4. 调岗只改部门组，不触发空间 RemoveMember/AddMember
// ---------------------------------------------------------------------------

func TestYunzhijiaT10TransferChangesGroupWithoutTenantMemberOps(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-transfer", "open-t10-transfer", "新部门")
	oldGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "旧部门", "u-t10-transfer")

	result, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.Equal(t, types.YunzhijiaAccountResultUpdated, result,
		"同空间调岗不是空间迁移，计数应为 updated")

	require.Empty(t, members.removeCalls, "调岗不得移除空间成员（会吊销会话）")
	require.Empty(t, members.addCalls, "调岗不得重复加入空间")
	require.True(t, members.hasMembership("u-t10-transfer", yzjT10TenantDefault),
		"账号与会话归属的空间保持不变")

	newGroup := groups.groupByDept(yzjT10TenantDefault, "新部门")
	require.NotNil(t, newGroup)
	require.True(t, groups.hasMember(newGroup.ID, "u-t10-transfer"))
	require.False(t, groups.hasMember(oldGroup.ID, "u-t10-transfer"),
		"调岗后必须从旧部门组移除")
}

// ---------------------------------------------------------------------------
// 5. 覆盖口径：部门组以同步为准，个人例外保留
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ManualAddIsRemovedAndManualRemoveIsRestored(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-override", "open-t10-override", "金蝶社区")

	syncedGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "金蝶社区", "u-t10-override")
	manualGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "手工组", "u-t10-override")
	require.NoError(t, groups.AddUserGrant(
		context.Background(), yzjT10TenantDefault, "u-t10-override",
		types.PermissionResourceAgent, "agent-grant"))

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.True(t, groups.hasMember(syncedGroup.ID, "u-t10-override"),
		"同步成员保持")
	require.False(t, groups.hasMember(manualGroup.ID, "u-t10-override"),
		"手工加入部门组的成员必须被下一次同步移除")

	// 模拟超管手工移除同步成员，下一轮同步必须加回。
	require.NoError(t, groups.RemoveMember(
		context.Background(), yzjT10TenantDefault, syncedGroup.ID, "u-t10-override"))
	require.False(t, groups.hasMember(syncedGroup.ID, "u-t10-override"))

	_, err = lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	require.True(t, groups.hasMember(syncedGroup.ID, "u-t10-override"),
		"手工移除的同步成员必须被下一次同步加回")

	require.True(t, groups.hasGrant(
		yzjT10TenantDefault, "u-t10-override", types.PermissionResourceAgent, "agent-grant"),
		"个人例外 permission_user_grants 不随同步变化")
}

func TestYunzhijiaT10EmptyDepartmentRemovesDepartmentGroups(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-empty", "open-t10-empty", "")
	oldGroup := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "旧部门", "u-t10-empty")

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.Equal(t, 0, groups.ensureCallsSafe(), "空部门不得创建部门组")
	require.False(t, groups.hasMember(oldGroup.ID, "u-t10-empty"),
		"空部门员工必须从原部门组移除")
	require.Len(t, groups.departmentGroups(), 1, "空部门不得新增组")
}

func TestYunzhijiaT10AllMembersGroupGetsNoExplicitMemberRow(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	allGroup, err := groups.EnsureAllMembersGroup(
		context.Background(), yzjT10TenantDefault, "全员")
	require.NoError(t, err)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-all", "open-t10-all", "研发中心")

	_, err = lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)

	require.Equal(t, 0, groups.memberCount(allGroup.ID),
		"全员组动态展开，不得写 permission_group_members 行")
}

// ---------------------------------------------------------------------------
// 6. 守卫：非 active / 缺部门 / 同步失败不误写、不误删
// ---------------------------------------------------------------------------

func TestYunzhijiaT10BlockedEmployeeWritesNoGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-blocked", "open-t10-blocked", "研发中心")
	employee.Blocked = true
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.NoError(t, err)
	ensure, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove, "blocked 员工不得写任何权限组数据")
}

func TestYunzhijiaT10AdminBannedWritesNoGroup(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	userID := "u-t10-banned"
	user := yzjT06SeedActiveUser(users, userID)
	user.IsActive = false
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	employee := yzjT06Employee("open-t10-banned", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, ErrYunzhijiaAccountBanned)
	ensure, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, ensure+add+remove, "管理员封禁账号不得被同步写组或移组")
}

func TestYunzhijiaT10GroupEnsureFailurePropagatesWithoutPartialWrite(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := errors.New("permission group store unavailable")
	groups.ensureErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-ensure-err", "open-t10-ensure-err", "研发中心")

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom, "组写入失败必须向上传递，由同步记 provision_failed")
	_, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, add, "组创建失败后不得继续写成员")
	require.Zero(t, remove, "组创建失败后不得误删成员")
}

func TestYunzhijiaT10GroupListFailureFailsClosed(t *testing.T) {
	groups := newYZJT10GroupRepo()
	boom := errors.New("permission group list unavailable")
	groups.listErr = boom
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-list-err", "open-t10-list-err", "研发中心")

	_, err := lifecycle.ApplyEmployee(context.Background(), employee)
	require.ErrorIs(t, err, boom,
		"无法读取现有部门组时不得继续写，否则会残留手工成员（fail-closed）")
	_, add, remove, _ := groups.snapshotCounts()
	require.Zero(t, add, "读取现有组失败后不得继续加成员")
	require.Zero(t, remove, "读取现有组失败后不得误删成员")
}

func TestYunzhijiaT10InactiveBlockedNoGroupRemoval(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-inactive-blocked", "open-t10-inactive-blocked", "研发中心")
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	employee.Blocked = true
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	_, _, remove, _ := groups.snapshotCounts()
	require.Zero(t, remove, "blocked 离职员工不得被误删组")
}

func TestYunzhijiaT10InactiveAdminBannedNoGroupRemoval(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	userID := "u-t10-inactive-banned"
	user := yzjT06SeedActiveUser(users, userID)
	user.IsActive = false
	yzjT06MarkUserEmployee(user)
	yzjT06SeedMembership(members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	employee := yzjT06Employee("open-t10-inactive-banned", "占位员工", yzjT10TenantDefault)
	employee.Department = "研发中心"
	employee.UserID = yzjT06Ptr(userID)
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	_, _, remove, _ := groups.snapshotCounts()
	require.Zero(t, remove, "管理员封禁的离职行不得被同步误删组")
}

func TestYunzhijiaT10InactiveRemovesDepartmentGroups(t *testing.T) {
	groups := newYZJT10GroupRepo()
	lifecycle, users, members, employees := yzjT10NewLifecycle(t, groups)
	employee := yzjT10SeedActiveEmployee(
		t, users, members, employees, "u-t10-leave", "open-t10-leave", "研发中心")
	group := yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "研发中心", "u-t10-leave")
	employee.Status = types.YunzhijiaEmployeeStatusInactive
	yzjT06SeedEmployeeRow(employees, employee)

	_, err := lifecycle.ApplyInactive(context.Background(), employee)
	require.NoError(t, err)
	require.False(t, groups.hasMember(group.ID, "u-t10-leave"),
		"正常离职必须移除部门组成员（与移除空间成员同向收权）")
}

// ---------------------------------------------------------------------------
// 7. ACL 恒生效（D41）：默认空间的有效集合与外壳开关无关
// ---------------------------------------------------------------------------

func TestYunzhijiaT10ACLIndependentOfShellSwitch(t *testing.T) {
	newService := func(enabled bool) *PermissionGroupService {
		repo := newFakePermissionGroupRepo()
		all, err := repo.EnsureAllMembersGroup(context.Background(), testTenantID, "全员")
		require.NoError(t, err)
		require.NoError(t, repo.BindKnowledgeBase(
			context.Background(), testTenantID, all.ID, "kb-d41"))
		svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
		svc.WithSingleTenantService(&yzjT10SingleTenant{
			enabled: enabled, defaultID: testTenantID,
		})
		return svc
	}

	for _, enabled := range []bool{true, false} {
		svc := newService(enabled)
		caller := viewer("u-d41")
		access, err := svc.EffectiveAccess(viewerContext(caller), caller)
		require.NoError(t, err)
		require.True(t, access.AllowsKB("kb-d41"),
			"外壳开关 enabled=%v 时默认空间 ACL 必须继续生效（D41）", enabled)
	}
}

// ---------------------------------------------------------------------------
// 辅助
// ---------------------------------------------------------------------------

func (r *yzjT10GroupRepo) ensureCallsSafe() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureCalls
}

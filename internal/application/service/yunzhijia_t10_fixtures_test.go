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
	"fmt"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// 拆分说明：原单文件拆为 fixtures / behavior / guards 三个同包文件，
// 仅移动与整理，所有断言与预期逐字保留。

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

func (r *yzjT10GroupRepo) ensureCallsSafe() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureCalls
}

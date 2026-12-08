package service

// T11 票级验收：同步摘要的瞬时计数（预检 new_group_count / transferred_count，
// 手动同步 created_group_count / transferred_count）与真实运行结果一致。
//
// 只新增测试文件，不改生产实现；矩阵见 docs/devflow/single-tenant/05-tests.md
// 「P3 T11 票级验收」。所有姓名 / open_id / user_id 均为占位数据。

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 权限组管理仓储替身：T11 只读调用 ListGroups。
// ---------------------------------------------------------------------------

type yzjT11AdminRepo struct {
	interfaces.PermissionGroupAdminRepository

	mu        sync.Mutex
	byTenant  map[uint64][]*types.PermissionGroup
	listErr   error
	failFirst bool
	listCalls int
}

func newYZJT11AdminRepo() *yzjT11AdminRepo {
	return &yzjT11AdminRepo{byTenant: map[uint64][]*types.PermissionGroup{}}
}

func (r *yzjT11AdminRepo) seed(tenantID uint64, departmentKey string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byTenant[tenantID] = append(r.byTenant[tenantID], &types.PermissionGroup{
		ID:            "group-" + departmentKey,
		TenantID:      tenantID,
		Name:          departmentKey,
		DepartmentKey: departmentKey,
	})
}

func (r *yzjT11AdminRepo) ListGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listCalls++
	if r.listErr != nil {
		return nil, r.listErr
	}
	if r.failFirst && r.listCalls == 1 {
		return nil, errors.New("t11 fake: 摘要基线读取失败")
	}
	return append([]*types.PermissionGroup(nil), r.byTenant[tenantID]...), nil
}

// t11SharedGroupRepo 同时满足基础仓储与 AdminRepository，并共享
// yzjT10GroupRepo 的存储：生命周期建组后，同步摘要能读到同一批组。
type t11SharedGroupRepo struct {
	// T11 只通过同步摘要调用 ListGroups；其余管理端方法由本替身显式保留
	// 未实现（nil 时调用即 panic），避免替身假装完成未覆盖的契约。
	interfaces.PermissionGroupAdminRepository

	base *yzjT10GroupRepo

	mu        sync.Mutex
	failFirst bool
	listCalls int
	listErr   error
}

func (r *t11SharedGroupRepo) ListGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	r.mu.Lock()
	r.listCalls++
	fail := r.failFirst && r.listCalls == 1
	listErr := r.listErr
	r.mu.Unlock()
	if listErr != nil {
		return nil, listErr
	}
	if fail {
		return nil, errors.New("t11 fake: 摘要基线读取失败")
	}

	r.base.mu.Lock()
	defer r.base.mu.Unlock()
	var out []*types.PermissionGroup
	for _, group := range r.base.groups {
		if group.TenantID == tenantID {
			out = append(out, group)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 共享员工仓储：同一份存储在同步服务与生命周期之间可见（贴近生产同一张表）。
// ---------------------------------------------------------------------------

type t11EmployeeStore struct {
	interfaces.YunzhijiaEmployeeRepository

	mu   sync.Mutex
	rows map[string]*types.YunzhijiaEmployee
}

func newT11EmployeeStore(rows ...*types.YunzhijiaEmployee) *t11EmployeeStore {
	store := &t11EmployeeStore{rows: map[string]*types.YunzhijiaEmployee{}}
	for _, row := range rows {
		store.rows[row.OpenID] = yzjT11CloneEmployee(row)
	}
	return store
}

func yzjT11CloneEmployee(e *types.YunzhijiaEmployee) *types.YunzhijiaEmployee {
	if e == nil {
		return nil
	}
	cp := *e
	if e.UserID != nil {
		v := *e.UserID
		cp.UserID = &v
	}
	if e.Mobile != nil {
		v := *e.Mobile
		cp.Mobile = &v
	}
	if e.BlockedAt != nil {
		v := *e.BlockedAt
		cp.BlockedAt = &v
	}
	if e.BlockedBy != nil {
		v := *e.BlockedBy
		cp.BlockedBy = &v
	}
	return &cp
}

func (s *t11EmployeeStore) UpsertByOpenID(
	_ context.Context, employee *types.YunzhijiaEmployee,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.rows[employee.OpenID]
	if !ok {
		s.rows[employee.OpenID] = yzjT11CloneEmployee(employee)
		return nil
	}
	cur.Name = employee.Name
	cur.Department = employee.Department
	cur.TenantID = employee.TenantID
	cur.Status = employee.Status
	cur.LastSyncedAt = employee.LastSyncedAt
	cur.Mobile = yzjT11CloneEmployee(employee).Mobile
	return nil
}

func (s *t11EmployeeStore) GetByOpenID(
	_ context.Context, openID string,
) (*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return yzjT11CloneEmployee(s.rows[openID]), nil
}

func (s *t11EmployeeStore) GetByUserID(
	_ context.Context, userID string,
) (*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if row.UserID != nil && *row.UserID == userID {
			return yzjT11CloneEmployee(row), nil
		}
	}
	return nil, nil
}

func (s *t11EmployeeStore) SetUserID(
	_ context.Context, openID, userID string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[openID]
	if row == nil {
		return repository.ErrYunzhijiaEmployeeNotFound
	}
	value := userID
	row.UserID = &value
	return nil
}

func (s *t11EmployeeStore) FindActiveByName(
	_ context.Context, name string,
) ([]*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*types.YunzhijiaEmployee
	for _, row := range s.rows {
		if row.Status == types.YunzhijiaEmployeeStatusActive && row.Name == name {
			out = append(out, yzjT11CloneEmployee(row))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenID < out[j].OpenID })
	return out, nil
}

func (s *t11EmployeeStore) ListByStatus(
	_ context.Context, status types.YunzhijiaEmployeeStatus,
) ([]*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*types.YunzhijiaEmployee
	for _, row := range s.rows {
		if row.Status == status {
			out = append(out, yzjT11CloneEmployee(row))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenID < out[j].OpenID })
	return out, nil
}

func (s *t11EmployeeStore) ListBlocked(
	_ context.Context,
) ([]*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*types.YunzhijiaEmployee
	for _, row := range s.rows {
		if row.Blocked {
			out = append(out, yzjT11CloneEmployee(row))
		}
	}
	return out, nil
}

func (s *t11EmployeeStore) MarkBlocked(_ context.Context, openID, blockedBy string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[openID]
	if row == nil {
		return repository.ErrYunzhijiaEmployeeNotFound
	}
	row.Blocked = true
	row.BlockedBy = &blockedBy
	return nil
}

func (s *t11EmployeeStore) Unblock(_ context.Context, openID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[openID]
	if row == nil || !row.Blocked {
		return repository.ErrYunzhijiaEmployeeNotFound
	}
	row.Blocked = false
	row.BlockedAt = nil
	row.BlockedBy = nil
	row.UserID = nil
	return nil
}

func (s *t11EmployeeStore) SetDisabledBySync(
	_ context.Context, openID string, disabled bool,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[openID]
	if row == nil {
		return repository.ErrYunzhijiaEmployeeNotFound
	}
	row.DisabledBySync = disabled
	return nil
}

// t11FlakyEmployeeStore 让首次 ListByStatus 失败，用于验证摘要基线读取失败
// 不得中止整轮同步。
type t11FlakyEmployeeStore struct {
	*t11EmployeeStore
	mu        sync.Mutex
	listCalls int
}

func (s *t11FlakyEmployeeStore) ListByStatus(
	ctx context.Context, status types.YunzhijiaEmployeeStatus,
) ([]*types.YunzhijiaEmployee, error) {
	s.mu.Lock()
	s.listCalls++
	fail := s.listCalls == 1
	s.mu.Unlock()
	if fail {
		return nil, errors.New("t11 fake: 摘要基线员工读取失败")
	}
	return s.t11EmployeeStore.ListByStatus(ctx, status)
}

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------

func yzjT11ActiveRow(openID, department, userID string) *types.YunzhijiaEmployee {
	row := &types.YunzhijiaEmployee{
		OpenID:     openID,
		Name:       "占位员工" + openID,
		Department: department,
		TenantID:   yzjT10TenantDefault,
		Status:     types.YunzhijiaEmployeeStatusActive,
	}
	if userID != "" {
		value := userID
		row.UserID = &value
	}
	return row
}

func yzjT11PreviewService(
	client *yzjT05Client,
	rows []*types.YunzhijiaEmployee,
	groups interfaces.PermissionGroupAdminRepository,
	shell *yzjT10SingleTenant,
) *YunzhijiaSyncService {
	svc := NewYunzhijiaSyncService(
		yzjT05Config(50, true), client, newYZJT05EmployeeRepo(rows...),
		&yzjT05RunRepo{}, newYZJT05Lifecycle(),
	)
	if shell != nil {
		svc.WithSingleTenantService(shell)
	}
	if groups != nil {
		svc.WithPermissionGroups(groups)
	}
	return svc
}

// ---------------------------------------------------------------------------
// B1：Preview new_group_count
// ---------------------------------------------------------------------------

func TestYunzhijiaT11PreviewNewGroupCount(t *testing.T) {
	t.Run("已有部门组不重复计，新部门计数，trim 空不计", func(t *testing.T) {
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 4,
			yzjT05Employee("oid-a", "占位A", "部门A"),
			yzjT05Employee("oid-b", "占位B", "部门B"),
			yzjT05Employee("oid-blank", "占位空", "   "),
			yzjT05Employee("oid-a-space", "占位A2", " 部门A "),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		groups := newYZJT11AdminRepo()
		groups.seed(yzjT10TenantDefault, "部门A")

		result, err := yzjT11PreviewService(client, nil, groups, nil).Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, result.NewGroupCount,
			"只有新部门 B 计 1；已有 A、trim 后空部门、带空白但与 A 同名的部门都不计")
	})

	t.Run("外壳开启时 HR 部门按默认租户的现有组判断", func(t *testing.T) {
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-hr", "占位HR", "人力资源部"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))

		defaultGroups := newYZJT11AdminRepo()
		defaultGroups.seed(yzjT10TenantDefault, "人力资源部")
		shellOn := yzjT11PreviewService(client, nil, defaultGroups, &yzjT10SingleTenant{
			enabled: true, defaultID: yzjT10TenantDefault,
		})
		result, err := shellOn.Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 0, result.NewGroupCount,
			"外壳开启时 HR 部门归默认租户，默认租户已有同名组则不计新建")

		legacyGroups := newYZJT11AdminRepo()
		legacyGroups.seed(yzjT10TenantDefault, "人力资源部")
		legacy := yzjT11PreviewService(client, nil, legacyGroups, nil)
		result, err = legacy.Preview(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, result.NewGroupCount,
			"外壳未接线时 HR 部门仍映射 TenantHR，默认租户的同名组不算已存在")
	})
}

// ---------------------------------------------------------------------------
// B2：Preview transferred_count
// ---------------------------------------------------------------------------

func TestYunzhijiaT11PreviewTransferredCount(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 5,
		yzjT05Employee("oid-transfer", "占位调岗", "部门Y"),
		yzjT05Employee("oid-same", "占位未变", "部门X"),
		yzjT05Employee("oid-new", "占位新员工", "部门Z"),
		yzjT05Employee("oid-no-user", "占位未开号", "部门Y"),
		yzjT05Employee("oid-trim", "占位空白", "部门X"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	rows := []*types.YunzhijiaEmployee{
		yzjT11ActiveRow("oid-transfer", "部门X", "u-transfer"),
		yzjT11ActiveRow("oid-same", "部门X", "u-same"),
		yzjT11ActiveRow("oid-no-user", "部门X", ""),
		yzjT11ActiveRow("oid-trim", " 部门X ", "u-trim"),
	}

	result, err := yzjT11PreviewService(client, rows, nil, nil).Preview(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, result.TransferredCount,
		"只有已有账号且部门实质变化的人计 1；旧=新、新员工 user_id 空、仅空白差异都不计")
}

// ---------------------------------------------------------------------------
// B3：Run 计数与真实运行结果一致，二次运行 0/0
// ---------------------------------------------------------------------------

type yzjT11RunFixture struct {
	store     *t11EmployeeStore
	groups    *yzjT10GroupRepo
	admin     *t11SharedGroupRepo
	users     *yzjT06UserRepo
	members   *yzjT06MemberService
	lifecycle *YunzhijiaLifecycle
	client    *yzjT05Client
	svc       *YunzhijiaSyncService
}

func yzjT11NewRunFixture(t *testing.T) *yzjT11RunFixture {
	t.Helper()
	store := newT11EmployeeStore(
		yzjT11ActiveRow("oid-a", "部门A", "u-a"),
		yzjT11ActiveRow("oid-b", "部门B", "u-b"),
	)
	groups := newYZJT10GroupRepo()
	// 运行前已有部门A组，用来验证 created_group_count 只统计新增组。
	yzjT10SeedGroup(t, groups, yzjT10TenantDefault, "部门A")
	admin := &t11SharedGroupRepo{base: groups}
	t11 := &yzjT11RunFixture{
		store: store, groups: groups, admin: admin,
		users: newYZJT06UserRepo(), members: newYZJT06MemberService(),
		client: newYZJT05Client(),
	}

	for _, userID := range []string{"u-a", "u-b"} {
		user := yzjT06SeedActiveUser(t11.users, userID)
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(t11.members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	}

	provisioner := NewYunzhijiaProvisioner(
		yzjT05Config(50, true), t11.users, t11.members, store, &yzjT06Remover{},
	)
	t11.lifecycle = NewYunzhijiaLifecycle(
		yzjT05Config(50, true), provisioner, t11.users, t11.members, store,
	).WithPermissionGroups(groups)

	t11.client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 3,
		yzjT05Employee("oid-a", "占位A", "部门A"),
		yzjT05Employee("oid-b", "占位B", "部门C"),
		yzjT05Employee("oid-c", "占位C", "部门D"),
	))
	t11.client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))

	t11.svc = NewYunzhijiaSyncService(
		yzjT05Config(50, true), t11.client, store, &yzjT05RunRepo{}, t11.lifecycle,
	).WithPermissionGroups(admin)
	return t11
}

func TestYunzhijiaT11RunCountsMatchActualGroups(t *testing.T) {
	fixture := yzjT11NewRunFixture(t)
	ctx := context.Background()

	first, err := fixture.svc.Run(ctx, types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	require.Equal(t, 2, first.CreatedGroupCount,
		"运行前只有部门A；本轮创建部门C（调岗）与部门D（新员工）")
	require.Equal(t, 1, first.TransferredCount, "只有 oid-b 从部门B调到部门C")
	require.Len(t, fixture.groups.departmentGroups(), 3,
		"真实建组数必须与 created_group_count 一致")

	second, err := fixture.svc.Run(ctx, types.YunzhijiaSyncTriggerManual)
	require.NoError(t, err)
	require.Equal(t, 0, second.CreatedGroupCount, "组已存在、部门未变时新建组数为 0")
	require.Equal(t, 0, second.TransferredCount, "部门未变时调岗数为 0")
}

// ---------------------------------------------------------------------------
// B4：组仓储未注入（旧装配 / 替身）时计数为 0，不报错
// ---------------------------------------------------------------------------

func TestYunzhijiaT11WithoutGroupRepo(t *testing.T) {
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 2,
		yzjT05Employee("oid-a", "占位A", "部门A"),
		yzjT05Employee("oid-b", "占位B", "部门C"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
	rows := []*types.YunzhijiaEmployee{
		yzjT11ActiveRow("oid-a", "部门A", "u-a"),
		yzjT11ActiveRow("oid-b", "部门B", "u-b"),
	}

	t.Run("preview", func(t *testing.T) {
		result, err := yzjT11PreviewService(client, rows, nil, nil).Preview(context.Background())
		require.NoError(t, err, "未注入组仓储不得报错")
		require.Equal(t, 0, result.NewGroupCount)
		require.Equal(t, 1, result.TransferredCount, "调岗数仍按员工表计算")
	})

	t.Run("run", func(t *testing.T) {
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, newYZJT05EmployeeRepo(rows...),
			&yzjT05RunRepo{}, newYZJT05Lifecycle(),
		)
		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "未注入组仓储不得把同步判失败")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount)
		require.Equal(t, 1, run.TransferredCount, "调岗数仍按员工表计算")
	})
}

// ---------------------------------------------------------------------------
// B5：JSON 字段名
// ---------------------------------------------------------------------------

func TestYunzhijiaT11JSONFieldNames(t *testing.T) {
	previewJSON, err := json.Marshal(YunzhijiaPreviewResult{})
	require.NoError(t, err)
	for _, key := range []string{`"new_group_count"`, `"transferred_count"`} {
		require.Contains(t, string(previewJSON), key)
	}

	runJSON, err := json.Marshal(types.YunzhijiaSyncRun{})
	require.NoError(t, err)
	for _, key := range []string{`"created_group_count"`, `"transferred_count"`} {
		require.Contains(t, string(runJSON), key)
	}
}

// ---------------------------------------------------------------------------
// B8（队长追加）：摘要基线读取失败不得中止整轮同步
// ---------------------------------------------------------------------------

func TestYunzhijiaT11SummaryBaselineFailureDoesNotAbort(t *testing.T) {
	t.Run("组列表基线失败仍开号与收敛部门组", func(t *testing.T) {
		store := newT11EmployeeStore(yzjT11ActiveRow("oid-a", "部门A", "u-a"))
		groups := newYZJT10GroupRepo()
		admin := &t11SharedGroupRepo{base: groups, failFirst: true}
		users := newYZJT06UserRepo()
		members := newYZJT06MemberService()
		user := yzjT06SeedActiveUser(users, "u-a")
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(members, "u-a", yzjT10TenantDefault, types.TenantRoleViewer)

		provisioner := NewYunzhijiaProvisioner(
			yzjT05Config(50, true), users, members, store, &yzjT06Remover{},
		)
		lifecycle := NewYunzhijiaLifecycle(
			yzjT05Config(50, true), provisioner, users, members, store,
		).WithPermissionGroups(groups)
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-a", "占位A", "部门A"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, store, &yzjT05RunRepo{}, lifecycle,
		).WithPermissionGroups(admin)

		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "摘要基线读取失败不得中止整轮同步")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount, "基线不可读时计数置 0")
		require.Equal(t, 0, run.TransferredCount, "基线不可读时计数置 0")
		require.Len(t, groups.departmentGroups(), 1, "部门组收敛必须照常执行")
	})

	t.Run("员工列表基线失败仍开号与收敛部门组", func(t *testing.T) {
		flaky := &t11FlakyEmployeeStore{
			t11EmployeeStore: newT11EmployeeStore(
				yzjT11ActiveRow("oid-a", "部门A", "u-a"),
			),
		}
		groups := newYZJT10GroupRepo()
		users := newYZJT06UserRepo()
		members := newYZJT06MemberService()
		user := yzjT06SeedActiveUser(users, "u-a")
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(members, "u-a", yzjT10TenantDefault, types.TenantRoleViewer)

		provisioner := NewYunzhijiaProvisioner(
			yzjT05Config(50, true), users, members, flaky, &yzjT06Remover{},
		)
		lifecycle := NewYunzhijiaLifecycle(
			yzjT05Config(50, true), provisioner, users, members, flaky,
		).WithPermissionGroups(groups)
		client := newYZJT05Client()
		client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 1,
			yzjT05Employee("oid-a", "占位A", "部门A"),
		))
		client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))
		svc := NewYunzhijiaSyncService(
			yzjT05Config(50, true), client, flaky, &yzjT05RunRepo{}, lifecycle,
		).WithPermissionGroups(&t11SharedGroupRepo{base: groups})

		run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
		require.NoError(t, err, "摘要基线读取失败不得中止整轮同步")
		require.Equal(t, types.YunzhijiaSyncStatusSuccess, run.Status)
		require.Equal(t, 0, run.CreatedGroupCount, "基线不可读时计数置 0")
		require.Equal(t, 0, run.TransferredCount, "基线不可读时计数置 0")
		require.Len(t, groups.departmentGroups(), 1, "部门组收敛必须照常执行")
	})
}

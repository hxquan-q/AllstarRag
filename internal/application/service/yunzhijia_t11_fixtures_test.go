package service

// T11 票级验收的测试替身与夹具：权限组只读仓储、共享员工仓储、真实生命周期
// 装配。行为断言见 yunzhijia_t11_summary_test.go。
//
// 只新增测试文件，不改生产实现。所有姓名 / open_id / user_id 均为占位数据。

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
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

// t11SharedGroupRepo 把 T10 的部门组存储暴露为管理端只读接口：生命周期建组
// 后，同步摘要能读到同一批组。T11 只调用 ListGroups；其余管理端方法显式
// 保留未实现（nil 时调用即 panic），不假装完成未覆盖的契约。
type t11SharedGroupRepo struct {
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
	fixture := &yzjT11RunFixture{
		store: store, groups: groups, admin: admin,
		users: newYZJT06UserRepo(), members: newYZJT06MemberService(),
		client: newYZJT05Client(),
	}

	for _, userID := range []string{"u-a", "u-b"} {
		user := yzjT06SeedActiveUser(fixture.users, userID)
		yzjT06MarkUserEmployee(user)
		yzjT06SeedMembership(fixture.members, userID, yzjT10TenantDefault, types.TenantRoleViewer)
	}

	provisioner := NewYunzhijiaProvisioner(
		yzjT05Config(50, true), fixture.users, fixture.members, store, &yzjT06Remover{},
	)
	fixture.lifecycle = NewYunzhijiaLifecycle(
		yzjT05Config(50, true), provisioner, fixture.users, fixture.members, store,
	).WithPermissionGroups(groups)

	fixture.client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 50, 3,
		yzjT05Employee("oid-a", "占位A", "部门A"),
		yzjT05Employee("oid-b", "占位B", "部门C"),
		yzjT05Employee("oid-c", "占位C", "部门D"),
	))
	fixture.client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 50, 0))

	fixture.svc = NewYunzhijiaSyncService(
		yzjT05Config(50, true), fixture.client, store, &yzjT05RunRepo{}, fixture.lifecycle,
	).WithPermissionGroups(admin)
	return fixture
}

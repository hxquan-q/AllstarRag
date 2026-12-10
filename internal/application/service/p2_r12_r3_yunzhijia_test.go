package service

// P2 fix_round 12 R12-R3 红阶段（M1）：云之家登录不得抢先写默认空间 viewer。
//
// 来源：REVIEW-ALLSTARRAG-P2-FULL-2026-12-07-SUMMARY.md medium#1；
// 06-review-fixes.md「P2 R12-R3」M1。
//
// 现状：`loginDefaultSpaceRestricted` 在 member==nil 时返回 false，登录随后
// 调 `ensureViewerMembership` 写 10024 active viewer；`SingleTenantSession →
// ensureDefaultSpaceMembership` 看到 active 行直接返回，系统管理员 admin 分支
// 与 pending 邀请受限分支都走不到。
//
// 期望：外壳开启 + employee.TenantID==DefaultTenantID + member==nil 时跳过
// ensureViewerMembership，交给 ensureDefaultSpaceMembership：系统管理员按
// D56（默认空间无 owner → owner），pending 邀请→受限会话，普通员工仍 viewer。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// p2R12R3MemberService 区分 AddMember（ensureViewerMembership 路径）与
// JoinDefaultSpace（ensureDefaultSpaceMembership 路径），用于断言登录没有
// 先写 viewer。行语义尽量贴近生产：AddMember 复活非 active 行，JoinDefaultSpace
// 已有行原样返回。
type p2R12R3MemberService struct {
	interfaces.TenantMemberService

	mu          sync.Mutex
	rows        map[string]map[uint64]*types.TenantMember
	addCalls    int
	joinCalls   int
	joinedRoles []types.TenantRole
}

func newP2R12R3MemberService() *p2R12R3MemberService {
	return &p2R12R3MemberService{rows: map[string]map[uint64]*types.TenantMember{}}
}

func (m *p2R12R3MemberService) raw(userID string, tenantID uint64) *types.TenantMember {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := m.rows[userID][tenantID]
	if row == nil {
		return nil
	}
	cp := *row
	return &cp
}

func (m *p2R12R3MemberService) GetMembership(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	row := m.raw(userID, tenantID)
	if row == nil || row.DeletedAt.Valid {
		return nil, nil
	}
	return row, nil
}

// getMembershipIncludingDeleted 对应生产 defaultSpaceMembershipReader：单租户
// 登录用它识别软删行，避免把「已移除」当成「从未加入」。
func (m *p2R12R3MemberService) getMembershipIncludingDeleted(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	return m.raw(userID, tenantID), nil
}

func (m *p2R12R3MemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, invitedBy *string,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addCalls++
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	if row := m.rows[userID][tenantID]; row != nil {
		if row.Status == types.TenantMemberStatusActive && !row.DeletedAt.Valid {
			return nil, ErrMembershipAlreadyExists
		}
		row.Status = types.TenantMemberStatusActive
		row.Role = role
		row.InvitedBy = invitedBy
		row.DeletedAt = gorm.DeletedAt{}
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, InvitedBy: invitedBy, JoinedAt: time.Now(),
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *p2R12R3MemberService) ListByUser(
	_ context.Context, userID string,
) ([]*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*types.TenantMember{}
	for _, row := range m.rows[userID] {
		if row.DeletedAt.Valid || row.Status != types.TenantMemberStatusActive {
			continue
		}
		cp := *row
		out = append(out, &cp)
	}
	return out, nil
}

// ListByTenant 返回未软删的行（含 invited/suspended），与生产仓储
// ListByTenant 的 deleted_at IS NULL 语义一致。D56 用它判断空间是否已有 owner。
func (m *p2R12R3MemberService) ListByTenant(
	_ context.Context, tenantID uint64,
) ([]*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*types.TenantMember{}
	for _, rows := range m.rows {
		row := rows[tenantID]
		if row == nil || row.DeletedAt.Valid {
			continue
		}
		cp := *row
		out = append(out, &cp)
	}
	return out, nil
}

// CountActiveOwners 对应生产服务同名方法：只数 role=owner、status=active、
// 未软删的行（D56「无 owner」口径）。
func (m *p2R12R3MemberService) CountActiveOwners(
	_ context.Context, tenantID uint64,
) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var count int64
	for _, rows := range m.rows {
		row := rows[tenantID]
		if row == nil || row.DeletedAt.Valid {
			continue
		}
		if row.Role == types.TenantRoleOwner && row.Status == types.TenantMemberStatusActive {
			count++
		}
	}
	return count, nil
}

func (m *p2R12R3MemberService) HasAnyMembers(
	ctx context.Context, tenantID uint64,
) (bool, error) {
	rows, err := m.ListByTenant(ctx, tenantID)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// UpdateRole 保留 owner 唯一语义；本文件的 D56 用例不涉及提升，但补上
// 契约避免实现走到该方法时因嵌入 nil 接口而 panic。
func (m *p2R12R3MemberService) UpdateRole(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if role == types.TenantRoleOwner {
		for otherID, rows := range m.rows {
			if otherID == userID {
				continue
			}
			if other := rows[tenantID]; other != nil && !other.DeletedAt.Valid &&
				other.Role == types.TenantRoleOwner {
				return ownerUniqueConflictError()
			}
		}
	}
	row := m.rows[userID][tenantID]
	if row == nil || row.DeletedAt.Valid {
		return ErrMembershipNotFound
	}
	row.Role = role
	return nil
}

func (m *p2R12R3MemberService) JoinDefaultSpace(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.joinCalls++
	m.joinedRoles = append(m.joinedRoles, role)
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	if row := m.rows[userID][tenantID]; row != nil {
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *p2R12R3MemberService) counts() (add, join int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addCalls, m.joinCalls
}

func (m *p2R12R3MemberService) lastJoinedRole() (types.TenantRole, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.joinedRoles) == 0 {
		return "", false
	}
	return m.joinedRoles[len(m.joinedRoles)-1], true
}

type p2R12R3YZJEnv struct {
	login   *YunzhijiaLoginService
	users   *yzjT03UserRepo
	members *p2R12R3MemberService
}

func newP2R12R3YZJEnv(
	t *testing.T,
	enabled bool,
	employee *types.YunzhijiaEmployee,
	invRepo interfaces.TenantInvitationRepository,
) *p2R12R3YZJEnv {
	t.Helper()
	env := newYZJT03Env(yzjT03Config(), employee)
	env.client.name = employee.Name

	tenants := &p2YZJTenantService{yzjT03TenantService: env.tenants}
	members := newP2R12R3MemberService()
	userSvc := NewUserService(&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, tenants, members, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(r8Shell{enabled: enabled})
	if invRepo != nil {
		userSvc.(interface {
			WithInvitationRepository(interfaces.TenantInvitationRepository)
		}).WithInvitationRepository(invRepo)
	}
	provisioner := NewYunzhijiaProvisioner(
		env.cfg, env.users, members, env.employees, env.remover).
		WithSingleTenantService(r8Shell{enabled: enabled})
	login := NewYunzhijiaLoginService(
		env.cfg, env.client, env.employees, provisioner, userSvc, tenants)
	return &p2R12R3YZJEnv{login: login, users: env.users, members: members}
}

func p2R12R3User(id string, systemAdmin bool) *types.User {
	return &types.User{
		ID: id, Username: id, Email: id + "@yunzhijia.local",
		IsActive: true, TenantID: p2DefaultTenant, IsSystemAdmin: systemAdmin,
		Preferences: yzjT03EmployeePreferences(),
	}
}

func p2R12R3SeedUser(t *testing.T, env *p2R12R3YZJEnv, user *types.User) {
	t.Helper()
	env.users.storeLocked(user)
}

// M1-1（预期红）：系统管理员在默认空间没有成员行、也没有 owner 时，登录
// 必须自动得到 owner，且不得先经 ensureViewerMembership 写 viewer。
func TestP2R12R3M1SystemAdminGetsOwnerWithoutViewerWrite(t *testing.T) {
	ctx := context.Background()
	user := p2R12R3User("p2-r12-r3-admin", true)
	employee := r8YZJEmployeeWithUser(
		"openid-r3-admin", "测试员工系统管理员", p2DefaultTenant, user.ID)
	env := newP2R12R3YZJEnv(t, true, employee, nil)
	p2R12R3SeedUser(t, env, user)

	resp, err := env.login.Login(ctx, "ticket-r3-admin")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant, "系统管理员应拿到默认空间完整会话")
	require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID)

	add, join := env.members.counts()
	require.Zero(t, add,
		"member==nil 时登录不得先经 ensureViewerMembership 写 viewer；实际 addCalls=%d", add)
	require.Equal(t, 1, join, "应交给 ensureDefaultSpaceMembership 补成员")
	role, ok := env.members.lastJoinedRole()
	require.True(t, ok)
	require.Equal(t, types.TenantRoleOwner, role,
		"无 owner 时首个登录的系统管理员必须成为 owner，实际=%s", role)

	row := env.members.raw(user.ID, p2DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// M1-2（预期红）：默认空间存在 pending 邀请且没有成员行时，登录必须先签
// 受限会话引导接受邀请，不得被 ensureViewerMembership 抢先激活。
func TestP2R12R3M1PendingInvitationStaysRestrictedWithoutViewerWrite(t *testing.T) {
	ctx := context.Background()
	user := p2R12R3User("p2-r12-r3-pending", false)
	employee := r8YZJEmployeeWithUser(
		"openid-r3-pending", "测试员工待接受", p2DefaultTenant, user.ID)
	invRepo := &p2r10PendingInvitationRepo{pending: &types.TenantInvitation{
		ID: 1, TenantID: p2DefaultTenant, InviteeUserID: user.ID,
		Role: types.TenantRoleViewer, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}}
	env := newP2R12R3YZJEnv(t, true, employee, invRepo)
	p2R12R3SeedUser(t, env, user)

	resp, err := env.login.Login(ctx, "ticket-r3-pending")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.Nil(t, resp.ActiveTenant,
		"有 pending 邀请时必须签受限会话，等用户先接受邀请")
	require.Empty(t, resp.Memberships)

	add, join := env.members.counts()
	require.Zero(t, add,
		"不得先写 viewer 把 pending 邀请挤掉；实际 addCalls=%d", add)
	require.Zero(t, join, "pending 邀请不应自动加入")
	require.Nil(t, env.members.raw(user.ID, p2DefaultTenant),
		"受限会话不得留下成员行")
}

// M1 守卫（预期绿）：普通员工仍以 viewer 加入默认空间并拿到完整会话。
func TestP2R12R3M1OrdinaryEmployeeStaysViewer(t *testing.T) {
	ctx := context.Background()
	user := p2R12R3User("p2-r12-r3-employee", false)
	employee := r8YZJEmployeeWithUser(
		"openid-r3-employee", "测试员工普通", p2DefaultTenant, user.ID)
	env := newP2R12R3YZJEnv(t, true, employee, nil)
	p2R12R3SeedUser(t, env, user)

	resp, err := env.login.Login(ctx, "ticket-r3-employee")
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID)

	row := env.members.raw(user.ID, p2DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"普通员工仍应是 viewer，不得借本次改动升级")
}

// M1 守卫（预期绿）：employee.TenantID 非默认空间时保持原开号语义，
// 仍按 employee.TenantID 补 viewer 成员行。
func TestP2R12R3M1NonDefaultTenantKeepsLegacyMembership(t *testing.T) {
	ctx := context.Background()
	user := p2R12R3User("p2-r12-r3-hr", false)
	employee := r8YZJEmployeeWithUser(
		"openid-r3-hr", "测试员工旧租户", yzjT03TenantHR, user.ID)
	env := newP2R12R3YZJEnv(t, true, employee, nil)
	p2R12R3SeedUser(t, env, user)

	resp, err := env.login.Login(ctx, "ticket-r3-hr")
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)

	row := env.members.raw(user.ID, yzjT03TenantHR)
	require.NotNil(t, row,
		"非默认租户的员工仍应按 employee.TenantID 补成员关系")
	require.Equal(t, types.TenantRoleViewer, row.Role)
	add, _ := env.members.counts()
	require.GreaterOrEqual(t, add, 1,
		"非默认租户路径仍应调用 ensureViewerMembership")
}

// M1 守卫（预期绿）：外壳关闭时保持 employee.TenantID 旧语义。
func TestP2R12R3M1DisabledShellKeepsEmployeeTenant(t *testing.T) {
	ctx := context.Background()
	user := p2R12R3User("p2-r12-r3-off", false)
	employee := r8YZJEmployeeWithUser(
		"openid-r3-off", "测试员工关闭", yzjT03TenantHR, user.ID)
	env := newP2R12R3YZJEnv(t, false, employee, nil)
	p2R12R3SeedUser(t, env, user)

	resp, err := env.login.Login(ctx, "ticket-r3-off")
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, yzjT03TenantHR, resp.ActiveTenant.ID,
		"外壳关闭时登录仍落 employee.TenantID")
	row := env.members.raw(user.ID, yzjT03TenantHR)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role)
}

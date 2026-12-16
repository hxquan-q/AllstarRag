package service

// P2 R8 红阶段（C4，Codex #4）：云之家登录不得先补成员再判断受限状态。
//
// 场景：员工账号在默认空间的成员行被暂停 / 软删后再次登录。
//   - 期望：不复活成员行，签发受限会话（无 active_tenant、空 memberships、
//     JWT tenant=0）；新员工开号与关闭外壳旧语义保持（守卫）。
// 预期红：当前 EnsureAccount 的 ensureViewerMembership 会先 AddMember，
// 生产实现会把 suspended 行恢复成 active（软删则新建），随后拿到默认空间
// 完整访问。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type r8YZJMemberService struct {
	interfaces.TenantMemberService
	rows       map[string]map[uint64]*types.TenantMember
	addCalls   int
	reactivate int
	create     int
}

func newR8YZJMemberService() *r8YZJMemberService {
	return &r8YZJMemberService{rows: map[string]map[uint64]*types.TenantMember{}}
}

func (m *r8YZJMemberService) put(row *types.TenantMember) {
	if m.rows[row.UserID] == nil {
		m.rows[row.UserID] = map[uint64]*types.TenantMember{}
	}
	cp := *row
	m.rows[row.UserID][row.TenantID] = &cp
}

func (m *r8YZJMemberService) rawRow(userID string, tenantID uint64) *types.TenantMember {
	if byTenant, ok := m.rows[userID]; ok {
		return byTenant[tenantID]
	}
	return nil
}

func (m *r8YZJMemberService) GetMembership(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	row := m.rawRow(userID, tenantID)
	if row == nil || row.DeletedAt.Valid {
		return nil, nil
	}
	cp := *row
	return &cp, nil
}

// getMembershipIncludingDeleted 对应生产 defaultSpaceMembershipReader：
// 单租户登录用它识别软删行，避免把「已移除」当成「从未加入」。
func (m *r8YZJMemberService) getMembershipIncludingDeleted(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	row := m.rawRow(userID, tenantID)
	if row == nil {
		return nil, nil
	}
	cp := *row
	return &cp, nil
}

// AddMember 模拟生产语义：已有非 active 行（suspended / 软删）会被复活，
// 没有行则新建 active。这正是 C4 红用例要抓的「先补成员」。
func (m *r8YZJMemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, invitedBy *string,
) (*types.TenantMember, error) {
	m.addCalls++
	row := m.rawRow(userID, tenantID)
	if row != nil {
		if row.Status == types.TenantMemberStatusActive && !row.DeletedAt.Valid {
			return nil, ErrMembershipAlreadyExists
		}
		row.Status = types.TenantMemberStatusActive
		row.Role = role
		row.InvitedBy = invitedBy
		row.DeletedAt = gorm.DeletedAt{}
		row.JoinedAt = time.Now()
		m.reactivate++
		cp := *row
		return &cp, nil
	}
	created := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	m.put(created)
	m.create++
	cp := *created
	return &cp, nil
}

func (m *r8YZJMemberService) ListByUser(
	_ context.Context, userID string,
) ([]*types.TenantMember, error) {
	out := []*types.TenantMember{}
	for _, row := range m.rows[userID] {
		if row.DeletedAt.Valid {
			continue
		}
		cp := *row
		out = append(out, &cp)
	}
	return out, nil
}

func (m *r8YZJMemberService) EnsureOwner(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	return nil, ErrMembershipAlreadyExists
}

type r8YZJEnv struct {
	login   *YunzhijiaLoginService
	users   *yzjT03UserRepo
	members *r8YZJMemberService
}

func newR8YZJEnv(
	t *testing.T, enabled bool, employee *types.YunzhijiaEmployee, seeds ...*types.User,
) *r8YZJEnv {
	t.Helper()
	env := newYZJT03Env(yzjT03Config(), employee)
	env.client.name = employee.Name
	for _, u := range seeds {
		env.users.storeLocked(u)
	}
	members := newR8YZJMemberService()
	tenants := &p2YZJTenantService{yzjT03TenantService: env.tenants}
	userSvc := NewUserService(&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, tenants, members, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	provisioner := NewYunzhijiaProvisioner(env.cfg, env.users, members, env.employees, env.remover)
	login := NewYunzhijiaLoginService(env.cfg, env.client, env.employees, provisioner, userSvc, tenants)
	return &r8YZJEnv{login: login, users: env.users, members: members}
}

func r8YZJEmployeeWithUser(openID, name string, tenantID uint64, userID string) *types.YunzhijiaEmployee {
	e := yzjT03Employee(openID, name, tenantID)
	id := userID
	e.UserID = &id
	return e
}

func r8YZJUser(id string) *types.User {
	return &types.User{
		ID: id, Username: id, Email: id + "@yunzhijia.local",
		IsActive: true, TenantID: p2DefaultTenant, Preferences: yzjT03EmployeePreferences(),
	}
}

// C4-1（预期红）：默认空间成员被暂停 → 不得复活，必须签受限会话。
func TestP2R8C4SuspendedDefaultMembershipNotRevived(t *testing.T) {
	user := r8YZJUser("yzj-c4-suspended")
	employee := r8YZJEmployeeWithUser("openid-c4-suspended", "测试员工乙", p2DefaultTenant, user.ID)
	env := newR8YZJEnv(t, true, employee, user)
	env.members.put(&types.TenantMember{
		UserID: user.ID, TenantID: p2DefaultTenant, Role: types.TenantRoleViewer,
		Status: types.TenantMemberStatusSuspended, JoinedAt: time.Now(),
	})

	resp, err := env.login.Login(context.Background(), "ticket-c4-suspended")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.Nil(t, resp.ActiveTenant, "成员被暂停时不得拿到默认空间完整会话")
	require.Empty(t, resp.Memberships)
	require.Equal(t, uint64(0), p2TokenTenant(t, resp.Token))
	require.Zero(t, env.members.reactivate,
		"登录不得先把 suspended 成员恢复成 active 再判断受限状态")
	row := env.members.rawRow(user.ID, p2DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantMemberStatusSuspended, row.Status)
}

// C4-2（预期红）：默认空间成员软删 → 不得新建/复活成员行。
func TestP2R8C4SoftDeletedDefaultMembershipNotResurrected(t *testing.T) {
	user := r8YZJUser("yzj-c4-deleted")
	employee := r8YZJEmployeeWithUser("openid-c4-deleted", "测试员工丙", p2DefaultTenant, user.ID)
	env := newR8YZJEnv(t, true, employee, user)
	env.members.put(&types.TenantMember{
		UserID: user.ID, TenantID: p2DefaultTenant, Role: types.TenantRoleViewer,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
		DeletedAt: gorm.DeletedAt{Valid: true, Time: time.Now()},
	})

	resp, err := env.login.Login(context.Background(), "ticket-c4-deleted")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.Nil(t, resp.ActiveTenant, "软删成员不得被登录复活")
	require.Empty(t, resp.Memberships)
	require.Zero(t, env.members.reactivate+env.members.create,
		"软删成员行不得被复活或重建")
}

// C4-3（守卫，预期绿）：新员工正常开号并拿到默认空间。
func TestP2R8C4NewEmployeeStillProvisioned(t *testing.T) {
	employee := yzjT03Employee("openid-c4-new", "测试员工丁", p2DefaultTenant)
	env := newR8YZJEnv(t, true, employee)

	resp, err := env.login.Login(context.Background(), "ticket-c4-new")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID)
	require.Equal(t, 1, env.members.create)
}

// C4-4（守卫，预期绿）：关闭外壳时保持 employee.TenantID 旧语义。
func TestP2R8C4DisabledShellKeepsEmployeeTenant(t *testing.T) {
	user := r8YZJUser("yzj-c4-off")
	employee := r8YZJEmployeeWithUser("openid-c4-off", "测试员工戊", yzjT03TenantHR, user.ID)
	env := newR8YZJEnv(t, false, employee, user)
	env.members.put(&types.TenantMember{
		UserID: user.ID, TenantID: yzjT03TenantHR, Role: types.TenantRoleViewer,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	})

	resp, err := env.login.Login(context.Background(), "ticket-c4-off")
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, yzjT03TenantHR, resp.ActiveTenant.ID)
}

// ---------------------------------------------------------------------------
// P2 R8c RED4（C4 fail-closed，2026-12-03）：默认空间成员探测读库失败时
// 必须按受限处理。现状 `loginDefaultSpaceRestricted` / `defaultSpaceRestricted`
// 在查询报错时返回 false（不限制），调用方会继续补成员，极端下可复活被移除
// 的成员。预期红：两条探测错误用例当前返回 false。
//
// 守卫：active/false、suspended/deleted/true、外壳关闭或未接线/false。
// ---------------------------------------------------------------------------

// r8cRed4MembershipProbe 实现 defaultSpaceMembershipReader，可注入错误或
// 指定成员行，用于直接驱动 YunzhijiaProvisioner 的受限探测。
type r8cRed4MembershipProbe struct {
	interfaces.TenantMemberService
	member *types.TenantMember
	err    error
}

func (p *r8cRed4MembershipProbe) getMembershipIncludingDeleted(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.member, nil
}

func newR8cRed4Provisioner(probe *r8cRed4MembershipProbe) *YunzhijiaProvisioner {
	return (&YunzhijiaProvisioner{memberService: probe}).
		WithSingleTenantService(r8Shell{enabled: true})
}

// C4-RED4-1（预期红）：成员读取报错 → 必须视为受限（true），防止继续补成员。
func TestP2R8CRed4ProvisionerMemberReadErrorIsRestricted(t *testing.T) {
	probe := &r8cRed4MembershipProbe{err: errors.New("member read failed (injected)")}
	provisioner := newR8cRed4Provisioner(probe)

	require.True(t,
		provisioner.loginDefaultSpaceRestricted(context.Background(), "u-c4-red4-error"),
		"成员读取失败时必须 fail-closed（按受限处理），不得返回 false 继续补成员")
}

// C4 守卫：正常状态判定不受本次修复影响。
func TestP2R8CRed4ProvisionerRestrictionGuards(t *testing.T) {
	ctx := context.Background()
	active := &types.TenantMember{
		UserID: "u", TenantID: r8DefaultTenant, Status: types.TenantMemberStatusActive,
	}
	suspended := &types.TenantMember{
		UserID: "u", TenantID: r8DefaultTenant, Status: types.TenantMemberStatusSuspended,
	}
	softDeleted := &types.TenantMember{
		UserID: "u", TenantID: r8DefaultTenant, Status: types.TenantMemberStatusActive,
		DeletedAt: gorm.DeletedAt{Valid: true, Time: time.Now()},
	}

	require.False(t, newR8cRed4Provisioner(&r8cRed4MembershipProbe{member: active}).
		loginDefaultSpaceRestricted(ctx, "u"), "active 成员不得被判受限")
	require.True(t, newR8cRed4Provisioner(&r8cRed4MembershipProbe{member: suspended}).
		loginDefaultSpaceRestricted(ctx, "u"), "suspended 成员必须被判受限")
	require.True(t, newR8cRed4Provisioner(&r8cRed4MembershipProbe{member: softDeleted}).
		loginDefaultSpaceRestricted(ctx, "u"), "软删成员必须被判受限")
	require.False(t, newR8cRed4Provisioner(&r8cRed4MembershipProbe{}).
		loginDefaultSpaceRestricted(ctx, "u"), "无成员行（新员工）不得被判受限")

	readErr := errors.New("member read failed (injected)")
	disabled := (&YunzhijiaProvisioner{
		memberService: &r8cRed4MembershipProbe{err: readErr},
	}).WithSingleTenantService(r8Shell{enabled: false})
	require.False(t, disabled.loginDefaultSpaceRestricted(ctx, "u"),
		"外壳关闭时保持旧语义（不限制），即使读取报错")

	unwired := &YunzhijiaProvisioner{
		memberService: &r8cRed4MembershipProbe{err: readErr},
	}
	require.False(t, unwired.loginDefaultSpaceRestricted(ctx, "u"),
		"外壳未接线时保持旧语义（不限制），即使读取报错")
}

// r8cRed4LoginGate 实现 defaultSpaceLoginGate（defaultSpaceLoginRestricted），
// 用嵌入接口满足 UserService 类型断言，避免构造整套用户服务。
type r8cRed4LoginGate struct {
	interfaces.UserService
	restricted bool
	err        error
}

func (g *r8cRed4LoginGate) defaultSpaceLoginRestricted(
	context.Context, string,
) (bool, error) {
	return g.restricted, g.err
}

// C4-RED4-2（预期红）：登录服务探测 gate 报错 → 必须按受限（true）。
func TestP2R8CRed4LoginServiceGateErrorIsRestricted(t *testing.T) {
	svc := &YunzhijiaLoginService{
		userService: &r8cRed4LoginGate{err: errors.New("member read failed (injected)")},
	}
	require.True(t, svc.defaultSpaceRestricted(context.Background(), "u-c4-red4-login"),
		"默认空间成员状态检查报错时必须 fail-closed（按受限处理）")
}

// C4 登录守卫：gate 正常返回与未接线时保持既有行为。
func TestP2R8CRed4LoginServiceRestrictionGuards(t *testing.T) {
	ctx := context.Background()

	restricted := &YunzhijiaLoginService{
		userService: &r8cRed4LoginGate{restricted: true},
	}
	require.True(t, restricted.defaultSpaceRestricted(ctx, "u"), "gate 返回受限时必须透传 true")

	allowed := &YunzhijiaLoginService{
		userService: &r8cRed4LoginGate{restricted: false},
	}
	require.False(t, allowed.defaultSpaceRestricted(ctx, "u"), "gate 返回不限制时必须透传 false")

	unwired := &YunzhijiaLoginService{}
	require.False(t, unwired.defaultSpaceRestricted(ctx, "u"),
		"用户服务未接线（不实现 gate）时保持旧语义（不限制）")
}

package service

// P2 T08 票级验收（服务层，非 TDD）：注册/登录/切换/建空间的单租户外壳行为。
//
// 断言行为，不读实现内部字段：
//   - enabled 时自助注册 / 管理员建号 / OIDC 建号都落 10024 viewer，且不建个人空间；
//   - enabled 时登录 memberships 只含 10024，缺成员自动补 viewer（保留旧空间成员关系、
//     幂等、不复活 suspended），系统管理员保留 CanAccessAllTenants；
//   - enabled=false 恢复上游多空间语义（建个人空间、登录按原偏好落点）。
//
// 复用同包既有替身 yzjT03UserRepo / stubAuthTokenRepo，避免再引入整套仓储假实现。

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

const (
	t08DefaultTenant  = uint64(10024)
	t08PlatformTenant = uint64(10000)
	t08OtherTenant    = uint64(20000)
	t08Password       = "T08-Passw0rd!"
)

type t08Shell struct {
	enabled bool
}

func (s t08Shell) IsEnabled() bool            { return s.enabled }
func (s t08Shell) DefaultTenantID() uint64    { return t08DefaultTenant }
func (s t08Shell) PlatformTenantID() uint64   { return t08PlatformTenant }
func (s t08Shell) DefaultRole() string        { return string(types.TenantRoleViewer) }

// ---------------------------------------------------------------------------
// 空间服务替身
// ---------------------------------------------------------------------------

type t08TenantService struct {
	interfaces.TenantService

	tenants     map[uint64]*types.Tenant
	createCalls int
	nextID      uint64
}

func newT08TenantService(ids ...uint64) *t08TenantService {
	s := &t08TenantService{tenants: map[uint64]*types.Tenant{}, nextID: 30000}
	for _, id := range ids {
		s.tenants[id] = &types.Tenant{ID: id, Name: "space-" + itoaT08(id), Status: "active"}
	}
	return s
}

func itoaT08(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func (s *t08TenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	t, ok := s.tenants[id]
	if !ok {
		return nil, errors.New("tenant not found")
	}
	cp := *t
	return &cp, nil
}

func (s *t08TenantService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := map[uint64]*types.Tenant{}
	for _, id := range ids {
		if t, ok := s.tenants[id]; ok {
			cp := *t
			out[id] = &cp
		}
	}
	return out, nil
}

func (s *t08TenantService) CreateTenant(_ context.Context, tenant *types.Tenant) (*types.Tenant, error) {
	s.createCalls++
	s.nextID++
	tenant.ID = s.nextID
	tenant.Status = "active"
	cp := *tenant
	s.tenants[tenant.ID] = &cp
	return tenant, nil
}

func (s *t08TenantService) DeleteTenant(_ context.Context, id uint64) error {
	delete(s.tenants, id)
	return nil
}

// ---------------------------------------------------------------------------
// 成员服务替身（含单租户登录专用的 JoinDefaultSpace）
// ---------------------------------------------------------------------------

type t08MemberService struct {
	interfaces.TenantMemberService

	mu         sync.Mutex
	rows       map[string]map[uint64]*types.TenantMember
	joinCalls  int
	addCalls   int
	ownerCalls int
}

func newT08MemberService() *t08MemberService {
	return &t08MemberService{rows: map[string]map[uint64]*types.TenantMember{}}
}

func (m *t08MemberService) seed(
	userID string, tenantID uint64, role types.TenantRole, status types.TenantMemberStatus,
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}
}

func (m *t08MemberService) get(userID string, tenantID uint64) *types.TenantMember {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := m.rows[userID][tenantID]
	if row == nil {
		return nil
	}
	cp := *row
	return &cp
}

func (m *t08MemberService) GetMembership(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	return m.get(userID, tenantID), nil
}

func (m *t08MemberService) ListByUser(
	_ context.Context, userID string,
) ([]*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rowMap := m.rows[userID]
	ids := make([]uint64, 0, len(rowMap))
	for id := range rowMap {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]*types.TenantMember, 0, len(ids))
	for _, id := range ids {
		cp := *rowMap[id]
		out = append(out, &cp)
	}
	return out, nil
}

func (m *t08MemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addCalls++
	if row := m.rows[userID][tenantID]; row != nil {
		return nil, errors.New("membership already exists")
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *t08MemberService) EnsureOwner(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ownerCalls++
	if row := m.rows[userID][tenantID]; row != nil {
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: types.TenantRoleOwner,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

// JoinDefaultSpace 只在不执行一号一空间守卫上区别于 AddMember；已有任意状态
// 行直接返回，不复活。
func (m *t08MemberService) JoinDefaultSpace(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.joinCalls++
	if row := m.rows[userID][tenantID]; row != nil {
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *t08MemberService) counts() (join, add, owner int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.joinCalls, m.addCalls, m.ownerCalls
}

// ---------------------------------------------------------------------------
// 环境
// ---------------------------------------------------------------------------

type t08Env struct {
	svc     interfaces.UserService
	users   *yzjT03UserRepo
	members *t08MemberService
	tenants *t08TenantService
	tokens  *stubAuthTokenRepo
}

func newT08Env(enabled bool) *t08Env {
	env := &t08Env{
		users:   newYZJT03UserRepo(),
		members: newT08MemberService(),
		tenants: newT08TenantService(t08DefaultTenant, t08PlatformTenant, t08OtherTenant),
		tokens:  &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}},
	}
	env.svc = NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, env.tenants, env.members, nil,
	)
	env.svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	return env
}

func t08PasswordHash(t *testing.T) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(t08Password), bcrypt.MinCost)
	require.NoError(t, err)
	return string(hash)
}

func (e *t08Env) seedUser(t *testing.T, email string, mutate func(*types.User)) *types.User {
	t.Helper()
	user := &types.User{
		Username:     email,
		Email:        email,
		PasswordHash: t08PasswordHash(t),
		IsActive:     true,
	}
	if mutate != nil {
		mutate(user)
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

// ---------------------------------------------------------------------------
// 1. 注册（enabled）：自助 / 管理员 / OIDC 建号 → 10024 viewer，不建个人空间
// ---------------------------------------------------------------------------

func TestT08RegisterJoinsDefaultSpace(t *testing.T) {
	ctx := context.Background()

	t.Run("自助注册 create_personal 被改写为加入 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "self-t08", Email: "self-t08@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningCreatePersonal,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID, "注册返回的家空间必须是 10024")
		require.Zero(t, env.tenants.createCalls, "单租户注册不得创建个人空间")
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row, "注册成功必须有 10024 成员关系")
		require.Equal(t, types.TenantRoleViewer, row.Role)
		require.Equal(t, types.TenantMemberStatusActive, row.Status)
	})

	t.Run("空 provisioning 也落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "empty-mode", Email: "empty-mode@example.com", Password: t08Password,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("显式 join_default（handler 传入）落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "join-default", Email: "join-default@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningJoinDefault,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		require.Equal(t, types.TenantRoleViewer, env.members.get(user.ID, t08DefaultTenant).Role)
	})

	t.Run("管理员建号同样落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		pwd := t08Password
		user, _, err := env.svc.AdminCreateUser(ctx, &types.AdminCreateUserRequest{
			Username: "admin-created", Email: "admin-created@example.com", Password: &pwd,
		}, types.TenantProvisioningCreatePersonal)
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("OIDC 建号路径落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.(*userService).provisionOIDCUser(ctx, &types.OIDCUserInfo{
			Username: "oidc-t08", Email: "oidc-t08@example.com", Subject: "sub-t08",
		}, types.TenantProvisioningJoinDefault)
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls, "OIDC 建号不得创建个人空间")
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("开关关闭恢复上游：建个人空间并成为 owner", func(t *testing.T) {
		env := newT08Env(false)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "multi-space", Email: "multi-space@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningCreatePersonal,
		})
		require.NoError(t, err)
		require.Equal(t, 1, env.tenants.createCalls, "关闭外壳后必须恢复 create_personal")
		require.NotEqual(t, t08DefaultTenant, user.TenantID)
		row := env.members.get(user.ID, user.TenantID)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleOwner, row.Role)
	})
}

// ---------------------------------------------------------------------------
// 2. 登录（enabled）：memberships 只 10024、自动补成员、幂等、不复活 suspended
// ---------------------------------------------------------------------------

func TestT08LoginFixedToDefaultSpace(t *testing.T) {
	ctx := context.Background()

	t.Run("已在 10024：memberships 只含 10024，旧成员关系保留", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "both@example.com", nil)
		env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.NotNil(t, resp.ActiveTenant)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role, "已有角色不能被降级")
		require.NotEmpty(t, resp.Token)
		join, _, _ := env.members.counts()
		require.Zero(t, join, "已有 10024 成员关系时不得重复加入")
		require.NotNil(t, env.members.get(user.ID, t08OtherTenant), "旧成员关系必须保留")
	})

	t.Run("只在其他空间：自动加入 10024 viewer，旧成员关系保留且幂等", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "other-only@example.com", nil)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.Equal(t, types.TenantRoleViewer, resp.Memberships[0].Role)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
		require.NotNil(t, env.members.get(user.ID, t08OtherTenant), "旧空间成员关系不得删除")
		join, _, _ := env.members.counts()
		require.Equal(t, 1, join)

		// 第二次登录：幂等，不再补成员。
		_, err = env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		join, _, _ = env.members.counts()
		require.Equal(t, 1, join, "登录自动加入必须幂等")
	})

	t.Run("10024 已有 suspended 行：不复活，memberships 为空", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "suspended@example.com", nil)
		env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusSuspended)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Empty(t, resp.Memberships, "被移除的账号不得通过登录重新获得默认空间")
		join, _, _ := env.members.counts()
		require.Zero(t, join, "不得为 suspended 行补成员")
		require.Equal(t, types.TenantMemberStatusSuspended,
			env.members.get(user.ID, t08DefaultTenant).Status, "suspended 状态不得被改写")
	})

	t.Run("系统管理员：保留跨空间能力，memberships 仍只 10024", func(t *testing.T) {
		env := newT08Env(true)
		user := env.seedUser(t, "sysadmin@example.com", func(u *types.User) {
			u.IsSystemAdmin = true
			u.CanAccessAllTenants = true
		})
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1, "系统管理员的 memberships 也只展示 10024")
		require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
		require.True(t, resp.User.CanAccessAllTenants, "跨空间能力位必须保留")
		require.True(t, resp.User.IsSystemAdmin)
	})

	t.Run("开关关闭恢复上游：登录落在原空间，不自动加入", func(t *testing.T) {
		env := newT08Env(false)
		user := env.seedUser(t, "legacy@example.com", nil)
		env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

		resp, err := env.svc.Login(ctx, &types.LoginRequest{Email: user.Email, Password: t08Password})
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
		require.Equal(t, t08OtherTenant, resp.ActiveTenant.ID)
		require.Len(t, resp.Memberships, 1)
		require.Equal(t, t08OtherTenant, resp.Memberships[0].TenantID)
		join, _, _ := env.members.counts()
		require.Zero(t, join, "关闭外壳后不得自动加入 10024")
		require.Nil(t, env.members.get(user.ID, t08DefaultTenant))
	})
}

// ---------------------------------------------------------------------------
// 3. 刷新/重新签发路径固定 10024（AC-4 的一部分）
// ---------------------------------------------------------------------------

func TestT08GenerateTokensFixedToDefaultSpaceWhenEnabled(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "refresh@example.com", nil)
	env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.members.seed(user.ID, t08OtherTenant, types.TenantRoleOwner, types.TenantMemberStatusActive)

	_, _, err := env.svc.GenerateTokens(ctx, user)
	require.NoError(t, err)

	// 通过 Login 模拟 refresh 解析路径更直接；这里断言解析函数固定 10024。
	svc := env.svc.(*userService)
	require.Equal(t, t08DefaultTenant, svc.resolveLoginTenantID(ctx, user),
		"刷新/重新签发必须固定默认空间")
}

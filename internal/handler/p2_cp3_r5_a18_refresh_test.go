package handler

// P2 CP3 R5 A18 红阶段（Codex P2R4-REFRESH：RefreshToken 丢受限会话）。
//
// 问题：登录走 singleTenantSession 时，invited/suspended/无默认空间成员的用户
// 会拿到 tenant_id=0 的受限 refresh token；但 RefreshToken 只解析 user_id，
// 随后调用 GenerateTokens → resolveLoginTenantID，在单租户外壳开启时**无条件**
// 返回默认空间 10024，于是 refresh 把受限会话洗成 10024 身份。
//
// 期望（STATE 2026-12-02T15:40 / A18）：
//   - 受限会话（invited / suspended / 无默认空间 active 成员）refresh 后仍为
//     tenant_id=0，数据路由 403/409，不得借 refresh 获得默认空间身份；
//   - enable_rbac=false 时同样不得 fail-open 成 10024 Admin；
//   - 默认空间 active 成员 refresh 后保持 10024（守卫）；
//   - enabled=false 时保持旧 home/偏好语义（守卫）；
//   - 接受邀请后 refresh 才能拿到 10024；接受前 refresh 仍受限（与 A17 一致）。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 service + SQLite 仓储；
// 租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。实现未修时红。

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const p2R5A18Password = "P2R5A18Pass123!"

type p2R5A18Env struct {
	db          *gorm.DB
	engine      *gin.Engine
	users       interfaces.UserRepository
	members     interfaces.TenantMemberRepository
	invitations interfaces.TenantInvitationRepository
	memberSvc   interfaces.TenantMemberService
	userSvc     interfaces.UserService
}

// p2R5A18Probe 是被 middleware.Auth 保护的数据路由（不在
// isTenantOptionalAPI 列表里）：放行时回显解析到的租户，拒绝时中间件写
// 403/409。
func p2R5A18Probe(c *gin.Context) {
	tenantID, _ := types.TenantIDFromContext(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"success": true, "tenant_id": tenantID})
}

func newP2R5A18Env(t *testing.T, enabled, rbac bool) *p2R5A18Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r5-a18.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.User{}, &types.Tenant{}, &types.TenantMember{},
		&types.TenantInvitation{}, &types.AuthToken{}))
	for _, id := range []uint64{p2R4DefaultTenant, p2R4OldTenant, p2R4OtherTenant} {
		require.NoError(t, db.Create(&types.Tenant{
			ID: id, Name: "tenant-" + itoa(id), Status: "active",
		}).Error)
	}

	users := repository.NewUserRepository(db)
	members := repository.NewTenantMemberRepository(db)
	invitations := repository.NewTenantInvitationRepository(db)
	tokens := repository.NewAuthTokenRepository(db)

	shell := r2ScopeShell{enabled: enabled}
	memberSvc := service.NewTenantMemberService(members, nil, users, tokens)
	inviteSvc := service.NewTenantInvitationService(invitations, memberSvc, nil)
	r2WireSingleTenant(inviteSvc, shell)

	enabledValue := enabled
	rbacValue := rbac
	cfg := &config.Config{
		Auth:   &config.AuthConfig{},
		Tenant: &config.TenantConfig{EnableRBAC: &rbacValue},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &enabledValue,
			DefaultTenantID:  p2R4DefaultTenant,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		},
	}
	tenantSvc := &r2ScopeTenantService{}
	userSvc := service.NewUserService(cfg, users, tokens, tenantSvc, memberSvc, nil)
	r2WireSingleTenant(userSvc, shell)
	userSvc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	}).WithInvitationRepository(invitations)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(tenantSvc, userSvc, memberSvc, nil, cfg))

	authHandler := NewAuthHandler(cfg, userSvc, tenantSvc, nil, inviteSvc, nil, nil, memberSvc)
	r2WireSingleTenant(authHandler, shell)
	invHandler := NewTenantInvitationHandler(inviteSvc, userSvc, tenantSvc, memberSvc, nil, cfg)
	r2WireSingleTenant(invHandler, shell)

	v1 := engine.Group("/api/v1")
	v1.POST("/auth/refresh", authHandler.RefreshToken)
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.GET("/_tenant-probe", p2R5A18Probe)
	v1.POST("/me/invitations/accept-by-token", invHandler.AcceptMyInvitationByToken)

	return &p2R5A18Env{
		db: db, engine: engine, users: users, members: members,
		invitations: invitations, memberSvc: memberSvc, userSvc: userSvc,
	}
}

func (e *p2R5A18Env) seedUser(
	t *testing.T, id, email string, homeTenant uint64,
) *types.User {
	t.Helper()
	return e.seedUserWithLastActive(t, id, email, homeTenant, nil)
}

func (e *p2R5A18Env) seedUserWithLastActive(
	t *testing.T, id, email string, homeTenant uint64, lastActive *uint64,
) *types.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(p2R5A18Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: string(hash),
		TenantID: homeTenant, IsActive: true,
	}
	if lastActive != nil {
		user.Preferences.LastActiveTenantID = lastActive
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

func (e *p2R5A18Env) seedMember(
	t *testing.T, userID string, tenantID uint64,
	role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.members.Create(context.Background(), &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}))
}

func (e *p2R5A18Env) seedPendingInvitation(
	t *testing.T, userID string, tenantID uint64, role types.TenantRole, token string,
) *types.TenantInvitation {
	t.Helper()
	inv := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: userID, Token: token, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, e.invitations.Create(context.Background(), inv))
	return inv
}

func (e *p2R5A18Env) login(t *testing.T, email string) *types.LoginResponse {
	t.Helper()
	resp, err := e.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: email, Password: p2R5A18Password,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, "登录必须成功")
	return resp
}

// refresh 走真实 POST /auth/refresh（公开路由，与生产一致）。
func (e *p2R5A18Env) refresh(t *testing.T, refreshToken string) map[string]any {
	t.Helper()
	w := p2R4PostJSON(t, e.engine, "/api/v1/auth/refresh", "",
		map[string]string{"refreshToken": refreshToken})
	require.Equal(t, http.StatusOK, w.Code, "refresh 必须成功；body=%s", w.Body.String())
	payload := p2R2HTTPJSON(t, w)
	require.Equal(t, true, payload["success"], "body=%s", w.Body.String())
	access, ok := payload["access_token"].(string)
	require.True(t, ok, "refresh 响应缺 access_token: %s", w.Body.String())
	require.NotEmpty(t, access)
	return payload
}

func p2R5A18ProbeTenant(t *testing.T, env *p2R5A18Env, token string) (int, uint64) {
	t.Helper()
	w := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/_tenant-probe", token)
	if w.Code != http.StatusOK {
		return w.Code, 0
	}
	payload := p2R2HTTPJSON(t, w)
	tenantID, ok := payload["tenant_id"].(float64)
	require.True(t, ok, "probe 响应缺 tenant_id: %s", w.Body.String())
	return w.Code, uint64(tenantID)
}

func p2R5A18Me(t *testing.T, env *p2R5A18Env, token string) map[string]any {
	t.Helper()
	w := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", token)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	return p2R4Data(t, w)
}

// p2R5A18AssertRestricted 断言 tenant_id=0 的受限会话：/auth/me 无 tenant，
// 数据路由 403/409。
func p2R5A18AssertRestricted(t *testing.T, env *p2R5A18Env, accessToken, label string) {
	t.Helper()
	require.Equal(t, uint64(0), p2R4TokenTenant(t, accessToken),
		"%s：refresh 后 access token 必须保持 tenant_id=0（受限会话不得被洗成默认空间身份）", label)

	data := p2R5A18Me(t, env, accessToken)
	require.Nil(t, data["tenant"],
		"%s：/auth/me 不得回显默认空间 tenant（当前=%v）", label, data["tenant"])
	require.Equal(t, true, data["tenant_required"],
		"%s：/auth/me 必须标记 tenant_required", label)

	code, tenantID := p2R5A18ProbeTenant(t, env, accessToken)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
		"%s：数据路由必须拒绝（当前 status=%d tenant=%d）", label, code, tenantID)
}

// A18-1（预期红）：默认空间只有 invited 行、旧空间 active 的用户，登录得到
// tenant=0 受限会话；刷新后必须仍受限，不得变成 10024 身份。
func TestP2R5A18InvitedRestrictedRefreshStaysTenantless(t *testing.T) {
	env := newP2R5A18Env(t, true, true)
	user := env.seedUser(t, "p2-r5-a18-invited", "p2-r5-a18-invited@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusInvited)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：默认空间 invited 行下登录必须是受限会话")

	rotated := env.refresh(t, login.RefreshToken)
	p2R5A18AssertRestricted(t, env, rotated["access_token"].(string), "invited")
}

// A18-2（预期红）：默认空间成员行 suspended 时，刷新后同样必须保持受限。
func TestP2R5A18SuspendedRestrictedRefreshStaysTenantless(t *testing.T) {
	env := newP2R5A18Env(t, true, true)
	user := env.seedUser(t, "p2-r5-a18-suspended", "p2-r5-a18-suspended@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusSuspended)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：默认空间 suspended 行下登录必须是受限会话")

	rotated := env.refresh(t, login.RefreshToken)
	p2R5A18AssertRestricted(t, env, rotated["access_token"].(string), "suspended")
}

// A18-3（预期红）：默认空间无成员行（登录时 pending 邀请，随后被撤回）时，
// 刷新后必须保持受限，不得借 refresh 落回默认空间。
func TestP2R5A18NoMembershipRestrictedRefreshStaysTenantless(t *testing.T) {
	env := newP2R5A18Env(t, true, true)
	user := env.seedUser(t, "p2-r5-a18-nomember", "p2-r5-a18-nomember@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, "p2-r5-a18-invite")

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：pending 邀请下登录必须是受限会话")

	// 撤回邀请，复现「tenant=0 会话 + 默认空间既无成员行也无待接受邀请」。
	require.NoError(t, env.db.Unscoped().
		Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
		Delete(&types.TenantInvitation{}).Error)
	row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.Nil(t, row, "前置：默认空间不得有成员行")

	rotated := env.refresh(t, login.RefreshToken)
	p2R5A18AssertRestricted(t, env, rotated["access_token"].(string), "no-membership")
}

// A18-4（预期红）：enable_rbac=false 时，无默认空间成员的受限会话 refresh
// 后不得 fail-open 成 10024 Admin，数据路由不得放行。
func TestP2R5A18RBACDisabledRestrictedRefreshDoesNotBecomeAdmin(t *testing.T) {
	env := newP2R5A18Env(t, true, false)
	user := env.seedUser(t, "p2-r5-a18-rbac-off", "p2-r5-a18-rbac-off@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, "p2-r5-a18-rbac-off-invite")

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：pending 邀请下登录必须是受限会话")
	require.NoError(t, env.db.Unscoped().
		Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
		Delete(&types.TenantInvitation{}).Error)
	row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.Nil(t, row, "前置：默认空间不得有成员行")

	rotated := env.refresh(t, login.RefreshToken)
	access := rotated["access_token"].(string)

	require.Equal(t, uint64(0), p2R4TokenTenant(t, access),
		"RBAC=false：refresh 不得把受限会话洗成默认空间 10024 身份")

	data := p2R5A18Me(t, env, access)
	require.Nil(t, data["tenant"],
		"RBAC=false：/auth/me 不得回显默认空间 tenant（当前=%v）", data["tenant"])
	require.Equal(t, true, data["tenant_required"])

	code, tenantID := p2R5A18ProbeTenant(t, env, access)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
		"RBAC=false：数据路由不得 fail-open 成 10024 Admin（当前 status=%d tenant=%d）",
		code, tenantID)
}

// A18-5（守卫）：默认空间 active 成员 refresh 后仍为 10024，数据正常。
func TestP2R5A18ActiveMemberRefreshKeepsDefaultSpace(t *testing.T) {
	env := newP2R5A18Env(t, true, true)
	user := env.seedUser(t, "p2-r5-a18-active", "p2-r5-a18-active@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
		"前置：默认空间 active 成员登录签发 10024")

	rotated := env.refresh(t, login.RefreshToken)
	access := rotated["access_token"].(string)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, access),
		"active 成员 refresh 后必须保持 10024")

	data := p2R5A18Me(t, env, access)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "active 成员 /auth/me 必须带 tenant")
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"])

	code, tenantID := p2R5A18ProbeTenant(t, env, access)
	require.Equal(t, http.StatusOK, code, "active 成员数据路由必须放行")
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

// A18-6（守卫）：enabled=false 时 refresh 保持旧 home/偏好语义。
func TestP2R5A18DisabledShellRefreshKeepsHomeSemantics(t *testing.T) {
	t.Run("home-fallback", func(t *testing.T) {
		env := newP2R5A18Env(t, false, true)
		user := env.seedUser(t, "p2-r5-a18-off-home", "p2-r5-a18-off-home@example.com", p2R4OldTenant)
		env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, "p2-r5-a18-off-invite")

		login := env.login(t, user.Email)
		require.Equal(t, p2R4OldTenant, p2R4TokenTenant(t, login.Token),
			"enabled=false：登录保持 home 20000 旧语义")

		rotated := env.refresh(t, login.RefreshToken)
		access := rotated["access_token"].(string)
		require.Equal(t, p2R4OldTenant, p2R4TokenTenant(t, access),
			"enabled=false：refresh 必须保持 home 20000 旧语义")

		data := p2R5A18Me(t, env, access)
		tenant, ok := data["tenant"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, float64(p2R4OldTenant), tenant["id"])

		code, tenantID := p2R5A18ProbeTenant(t, env, access)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, p2R4OldTenant, tenantID)
	})

	t.Run("last-active-preference", func(t *testing.T) {
		env := newP2R5A18Env(t, false, true)
		pref := p2R4DefaultTenant
		user := env.seedUserWithLastActive(t,
			"p2-r5-a18-off-pref", "p2-r5-a18-off-pref@example.com", p2R4OldTenant, &pref)
		env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
			"enabled=false：登录必须尊重 last_active_tenant_id=10024")

		rotated := env.refresh(t, login.RefreshToken)
		require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, rotated["access_token"].(string)),
			"enabled=false：refresh 必须保持偏好空间 10024")
	})
}

// A18-7（预期红 / 守卫）：接受默认空间邀请前 refresh 仍受限；接受后同一
// refresh token 链路再 refresh 才拿到 10024（与 A17 的中间件语义一致）。
func TestP2R5A18AcceptThenRefreshGainsDefaultSpace(t *testing.T) {
	env := newP2R5A18Env(t, true, true)
	user := env.seedUser(t, "p2-r5-a18-accept", "p2-r5-a18-accept@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	inv := env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, "p2-r5-a18-accept-token")

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：pending 邀请下登录必须是受限会话")

	// 接受前 refresh：必须保持受限（A18-3 同口径）。
	before := env.refresh(t, login.RefreshToken)
	p2R5A18AssertRestricted(t, env, before["access_token"].(string), "before-accept")

	// 用登录时的受限 access token 接受邀请（/me/invitations 是身份级路由）。
	w := p2R4PostJSON(t, env.engine, "/api/v1/me/invitations/accept-by-token",
		login.Token, map[string]string{"token": inv.Token})
	require.Equal(t, http.StatusOK, w.Code,
		"接受默认空间邀请必须成功；status=%d body=%s", w.Code, w.Body.String())
	row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row, "接受后必须写入默认空间成员行")
	require.Equal(t, types.TenantMemberStatusActive, row.Status)

	// 接受后 refresh：现在才允许进入 10024。
	after := env.refresh(t, before["refresh_token"].(string))
	access := after["access_token"].(string)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, access),
		"接受邀请后 refresh 必须解析到默认空间 10024")

	data := p2R5A18Me(t, env, access)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "接受后 /auth/me 必须带 tenant")
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"])

	code, tenantID := p2R5A18ProbeTenant(t, env, access)
	require.Equal(t, http.StatusOK, code, "接受后数据路由必须放行")
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

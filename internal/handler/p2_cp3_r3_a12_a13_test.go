package handler

// P2 CP3 R3 红阶段（A12 受限会话 /auth/me、A13 身份级路由按开关收口）。
//
// A12（R2 逻辑轴 medium）：middleware 放行 invited 受限会话后，GET /auth/me
// 在 TenantIDFromContext==0 时回退 user.TenantID=10024 并返回 home tenant，
// tenant_required=false；前端据此 setTenant 后立即跳平台页，引导页邀请入口
// 不可达。期望：受限会话返回 tenant=null、tenant_required=true、memberships 空；
// active 成员仍返回 tenant+role；数据路由仍 403/409。
//
// A13（06-review-spec-P2-R2.json OQ1）：身份级放行未按 single_tenant 开关收口。
// enabled=false 时，目标空间成员行非 active（invited）的 JWT 用户对 /auth/me、
// /me/invitations* 仍拿到 tenantless 200；期望恢复旧 403（数据路由不变）。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 service + SQLite 仓储；
// 租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。实现未修时红。
// 开关同时通过 cfg.SingleTenant 与可选的 WithSingleTenantService setter 注入，
// 兼容「middleware 读 cfg」或「handler 读注入接口」两种修法，不绑定实现细节。

import (
	"context"
	"net/http"
	"net/http/httptest"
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
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	p2R3Tenant   = uint64(10024)
	p2R3Password = "P2R3Pass123!"
)

type p2R3Env struct {
	db          *gorm.DB
	engine      *gin.Engine
	authHandler *AuthHandler
	users       interfaces.UserRepository
	members     interfaces.TenantMemberRepository
	userSvc     interfaces.UserService
}

func newP2R3Env(t *testing.T, enabled bool) *p2R3Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r3.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.User{}, &types.TenantMember{}, &types.TenantInvitation{}, &types.AuthToken{}))

	users := repository.NewUserRepository(db)
	members := repository.NewTenantMemberRepository(db)
	invitations := repository.NewTenantInvitationRepository(db)
	tokens := repository.NewAuthTokenRepository(db)

	shell := r2ScopeShell{enabled: enabled}
	memberSvc := service.NewTenantMemberService(members, nil, users, tokens)
	inviteSvc := service.NewTenantInvitationService(invitations, memberSvc, nil)
	r2WireSingleTenant(inviteSvc, shell)

	rbacOn := true
	enabledValue := enabled
	cfg := &config.Config{
		Auth:   &config.AuthConfig{},
		Tenant: &config.TenantConfig{EnableRBAC: &rbacOn},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &enabledValue,
			DefaultTenantID:  p2R3Tenant,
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
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.GET("/me/invitations", invHandler.ListMyInvitations)
	// 数据路由占位：middleware 若放行就会 200；只用于证明未被顺带放开。
	allowAll := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"success": true}) }
	v1.GET("/knowledge-bases", allowAll)
	v1.GET("/agents", allowAll)

	return &p2R3Env{
		db: db, engine: engine, authHandler: authHandler,
		users: users, members: members, userSvc: userSvc,
	}
}

func (e *p2R3Env) seedUser(
	t *testing.T, id, email string, homeTenant uint64,
) *types.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(p2R3Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: string(hash),
		TenantID: homeTenant, IsActive: true,
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

func (e *p2R3Env) seedMember(
	t *testing.T, userID string, tenantID uint64,
	role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.members.Create(context.Background(), &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}))
}

func (e *p2R3Env) seedInvitation(
	t *testing.T, userID string, tenantID uint64, role types.TenantRole,
) *types.TenantInvitation {
	t.Helper()
	inv := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: userID, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, repository.NewTenantInvitationRepository(e.db).Create(context.Background(), inv))
	return inv
}

func (e *p2R3Env) setMemberStatus(
	t *testing.T, userID string, tenantID uint64, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.db.Model(&types.TenantMember{}).
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Update("status", status).Error)
}

func (e *p2R3Env) login(t *testing.T, email string) *types.LoginResponse {
	t.Helper()
	resp, err := e.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: email, Password: p2R3Password,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	return resp
}

func p2R3TokenTenant(t *testing.T, token string) uint64 {
	t.Helper()
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(token, claims)
	require.NoError(t, err)
	tenant, ok := claims["tenant_id"].(float64)
	require.True(t, ok, "access token 应带 tenant_id")
	return uint64(tenant)
}

func p2R3Data(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	payload := p2R2HTTPJSON(t, w)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, "response missing data: %s", w.Body.String())
	return data
}

func p2R3Get(t *testing.T, env *p2R3Env, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	return p2R2HTTPDo(t, env.engine, http.MethodGet, path, token)
}

// A12-1：invited 受限会话的 /auth/me 不得回退 home tenant。
func TestP2R3A12RestrictedAuthMeDoesNotFallbackToHomeTenant(t *testing.T) {
	env := newP2R3Env(t, true)
	user := env.seedUser(t, "p2-r3-a12", "p2-r3-a12@example.com", p2R3Tenant)
	env.seedMember(t, user.ID, p2R3Tenant, types.TenantRoleAdmin, types.TenantMemberStatusInvited)
	env.seedInvitation(t, user.ID, p2R3Tenant, types.TenantRoleAdmin)

	login := env.login(t, user.Email)
	require.True(t, login.Success, "invited 行不阻断登录本身")
	require.Nil(t, login.ActiveTenant, "受限会话不得返回 home tenant")
	require.Empty(t, login.Memberships, "未接受邀请不得出现在 memberships")
	require.Equal(t, uint64(0), p2R3TokenTenant(t, login.Token),
		"受限会话 token 的 tenant_id 必须为 0")

	me := p2R3Get(t, env, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "受限会话必须能读 /auth/me；body=%s", me.Body.String())
	data := p2R3Data(t, me)
	require.Nil(t, data["tenant"],
		"受限会话 /auth/me 不得回退 home tenant（当前返回 tenant=%v）", data["tenant"])
	require.Equal(t, true, data["tenant_required"],
		"受限会话必须标记 tenant_required=true（当前=false）")
	memberships, ok := data["memberships"].([]any)
	require.True(t, ok, "memberships 必须是数组: %v", data["memberships"])
	require.Empty(t, memberships, "受限会话 memberships 必须为空")
}

// A12-2 / A12-4：active 成员正常、数据路由仍拒绝。
func TestP2R3A12GuardsActiveMemberAndDataRoutes(t *testing.T) {
	t.Run("active 成员 /auth/me 仍带 tenant+role", func(t *testing.T) {
		env := newP2R3Env(t, true)
		user := env.seedUser(t, "p2-r3-active", "p2-r3-active@example.com", p2R3Tenant)
		env.seedMember(t, user.ID, p2R3Tenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		require.True(t, login.Success)
		require.NotNil(t, login.ActiveTenant)

		me := p2R3Get(t, env, "/api/v1/auth/me", login.Token)
		require.Equal(t, http.StatusOK, me.Code)
		data := p2R3Data(t, me)
		tenant, ok := data["tenant"].(map[string]any)
		require.True(t, ok, "active 成员必须返回 tenant: %v", data["tenant"])
		require.Equal(t, float64(p2R3Tenant), tenant["id"])
		require.Equal(t, false, data["tenant_required"])
		memberships, _ := data["memberships"].([]any)
		require.NotEmpty(t, memberships, "active 成员必须返回 memberships")
	})

	t.Run("受限 token 数据路由仍 403/409", func(t *testing.T) {
		env := newP2R3Env(t, true)
		user := env.seedUser(t, "p2-r3-limited", "p2-r3-limited@example.com", p2R3Tenant)
		env.seedMember(t, user.ID, p2R3Tenant, types.TenantRoleAdmin, types.TenantMemberStatusInvited)
		env.seedInvitation(t, user.ID, p2R3Tenant, types.TenantRoleAdmin)
		login := env.login(t, user.Email)

		for _, path := range []string{"/api/v1/knowledge-bases", "/api/v1/agents"} {
			w := p2R3Get(t, env, path, login.Token)
			require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, w.Code,
				"受限会话访问数据路由 %s 必须拒绝，实际 %d body=%s", path, w.Code, w.Body.String())
		}
	})
}

// A12-3：tenantless 用户的 /auth/me 同样不得凭空产出 tenant。
func TestP2R3A12TenantlessAuthMeReturnsNoTenant(t *testing.T) {
	env := newP2R3Env(t, true)
	user := &types.User{ID: "p2-r3-tenantless", TenantID: 0, IsActive: true}
	ctx := context.WithValue(context.Background(), types.UserContextKey, user)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	env.authHandler.GetCurrentUser(c)

	require.Equal(t, http.StatusOK, rec.Code)
	data := p2R3Data(t, rec)
	require.Nil(t, data["tenant"])
	require.Equal(t, true, data["tenant_required"])
}

// A12-5（守卫）：关闭单租户外壳时保留旧的 users.tenant_id 回退，
// 防止 A12 修复把多空间模式的既有 /auth/me 语义一并改掉。
func TestP2R3A12DisabledShellKeepsHomeTenantFallback(t *testing.T) {
	env := newP2R3Env(t, false)
	user := &types.User{ID: "p2-r3-a12-disabled", TenantID: p2R3Tenant, IsActive: true}
	ctx := context.WithValue(context.Background(), types.UserContextKey, user)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	env.authHandler.GetCurrentUser(c)

	require.Equal(t, http.StatusOK, rec.Code)
	data := p2R3Data(t, rec)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "关闭单租户时必须保留 home tenant 回退: %v", data["tenant"])
	require.Equal(t, float64(p2R3Tenant), tenant["id"])
	require.Equal(t, false, data["tenant_required"])
}

// A13-1/2/4：enabled=false 时身份级放行必须回到旧 403（active 成员不受影响）。
func TestP2R3A13IdentityRoutesRestoreForbiddenWhenDisabled(t *testing.T) {
	env := newP2R3Env(t, false)
	user := env.seedUser(t, "p2-r3-a13-off", "p2-r3-a13-off@example.com", p2R3Tenant)
	// 先以 active 成员登录拿到 tenant_id=10024 的 JWT，再把成员行改成 invited：
	// 等价于「登录后成员关系被改为未接受/被撤销」的既有 JWT 会话。
	env.seedMember(t, user.ID, p2R3Tenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
	login := env.login(t, user.Email)
	require.True(t, login.Success)
	require.Equal(t, p2R3Tenant, p2R3TokenTenant(t, login.Token))
	env.setMemberStatus(t, user.ID, p2R3Tenant, types.TenantMemberStatusInvited)

	for _, path := range []string{"/api/v1/auth/me", "/api/v1/me/invitations"} {
		path := path
		t.Run(path, func(t *testing.T) {
			w := p2R3Get(t, env, path, login.Token)
			require.Equal(t, http.StatusForbidden, w.Code,
				"enabled=false 时非 active 成员访问 %s 必须恢复旧 403（当前 %d）", path, w.Code)
		})
	}

	// 守卫：enabled=false 的 active 成员仍拿完整会话。
	env2 := newP2R3Env(t, false)
	active := env2.seedUser(t, "p2-r3-a13-active", "p2-r3-a13-active@example.com", p2R3Tenant)
	env2.seedMember(t, active.ID, p2R3Tenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	loginActive := env2.login(t, active.Email)
	me := p2R3Get(t, env2, "/api/v1/auth/me", loginActive.Token)
	require.Equal(t, http.StatusOK, me.Code)
	data := p2R3Data(t, me)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "enabled=false 的 active 成员仍应返回 tenant")
	require.Equal(t, float64(p2R3Tenant), tenant["id"])
}

// A13-3：enabled=true 时 invited 受限会话的身份级路由保持 200。
func TestP2R3A13IdentityRoutesAllowedWhenEnabled(t *testing.T) {
	env := newP2R3Env(t, true)
	user := env.seedUser(t, "p2-r3-a13-on", "p2-r3-a13-on@example.com", p2R3Tenant)
	env.seedMember(t, user.ID, p2R3Tenant, types.TenantRoleAdmin, types.TenantMemberStatusInvited)
	env.seedInvitation(t, user.ID, p2R3Tenant, types.TenantRoleAdmin)
	login := env.login(t, user.Email)

	for _, path := range []string{"/api/v1/auth/me", "/api/v1/me/invitations"} {
		w := p2R3Get(t, env, path, login.Token)
		require.Equal(t, http.StatusOK, w.Code,
			"enabled=true 时 invited 受限会话必须放行 %s（当前 %d）", path, w.Code)
	}
}

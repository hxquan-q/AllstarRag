package handler

// P2 CP3 R4 追加 A17 红阶段（Codex P2R3-GATE）。
//
// 问题：遗留用户（users.tenant_id=旧空间 20000、20000 active、10024 只有
// pending 邀请）登录拿到 tenant_id=0 的受限 JWT；接受 10024 邀请后同一 JWT
// 不重签，middleware 仍按 user.TenantID=20000 回落，后续请求继续落在旧空间。
//
// 期望（STATE 2026-12-02T10:00 / A17）：
//   - enabled 且 JWT tenant=0 时不回落 home，改查默认空间 active 成员；
//     有 → 解析默认空间，无 → 保持 tenantless；
//   - disabled 保留旧回退（tenant=0 → users.tenant_id）；
//   - JWT tenant=10024 的 active 请求、数据 ACL、平台管理员语义不变。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 service + SQLite 仓储；
// 租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。
// 「接受完成」用直接写入 10024 active 成员行表示（等价于接受后的库状态），
// 从而把 A17 的中间件回落缺陷与 A15 的 token 接受路径解耦；不依赖 A15 实现。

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
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const p2R4A17Password = "P2R4A17Pass123!"

// p2R4A17Env 是 A17 专用的最小 HTTP 环境：真实鉴权链 + 一个数据路由探针。
type p2R4A17Env struct {
	db          *gorm.DB
	engine      *gin.Engine
	cfg         *config.Config
	tenantSvc   interfaces.TenantService
	users       interfaces.UserRepository
	members     interfaces.TenantMemberRepository
	invitations interfaces.TenantInvitationRepository
	memberSvc   interfaces.TenantMemberService
	userSvc     interfaces.UserService
}

// p2R4A17Probe 是被 middleware.Auth 保护的数据路由（不在 isTenantOptionalAPI
// 列表里）：中间件放行时回显解析到的租户，拒绝时由中间件写 403/409。
func p2R4A17Probe(c *gin.Context) {
	tenantID, _ := types.TenantIDFromContext(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"success": true, "tenant_id": tenantID})
}

func newP2R4A17Env(t *testing.T, enabled bool) *p2R4A17Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r4-a17.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.User{}, &types.Tenant{}, &types.TenantMember{},
		&types.TenantInvitation{}, &types.AuthToken{}))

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

	v1 := engine.Group("/api/v1")
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.GET("/_tenant-probe", p2R4A17Probe)

	return &p2R4A17Env{
		db: db, engine: engine, cfg: cfg, tenantSvc: tenantSvc,
		users: users, members: members, invitations: invitations,
		memberSvc: memberSvc, userSvc: userSvc,
	}
}

func (e *p2R4A17Env) seedUser(
	t *testing.T, id, email string, homeTenant uint64, systemAdmin bool,
) *types.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(p2R4A17Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: string(hash),
		TenantID: homeTenant, IsActive: true, IsSystemAdmin: systemAdmin,
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

func (e *p2R4A17Env) seedMember(
	t *testing.T, userID string, tenantID uint64,
	role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.members.Create(context.Background(), &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}))
}

// seedPendingDefaultInvitation 给用户挂一条默认空间 pending 邀请；登录侧
// 据此签发 tenant_id=0 的受限 JWT（A6/A11），是 A17 现场的前置状态。
func (e *p2R4A17Env) seedPendingDefaultInvitation(
	t *testing.T, userID string, role types.TenantRole,
) {
	t.Helper()
	require.NoError(t, e.invitations.Create(context.Background(), &types.TenantInvitation{
		TenantID: p2R4DefaultTenant, InviteeUserID: userID, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}))
}

func (e *p2R4A17Env) login(t *testing.T, email string) *types.LoginResponse {
	t.Helper()
	resp, err := e.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: email, Password: p2R4A17Password,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Success, "登录必须成功")
	return resp
}

// newP2R4A17LegacyRestrictedUser 复现遗留用户：旧空间 20000 active、默认空间
// 只有 pending 邀请，登录得到 tenant_id=0 的受限 JWT。
func newP2R4A17LegacyRestrictedUser(
	t *testing.T, enabled bool,
) (*p2R4A17Env, *types.User, *types.LoginResponse) {
	t.Helper()
	env := newP2R4A17Env(t, enabled)
	user := env.seedUser(t, "p2-r4-a17-legacy", "p2-r4-a17-legacy@example.com", p2R4OldTenant, false)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedPendingDefaultInvitation(t, user.ID, types.TenantRoleAdmin)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"默认空间 pending 邀请下登录必须是受限会话（tenant_id=0）")
	return env, user, login
}

// p2R4A17AcceptDefaultSpace 把「接受完成」落成库状态：默认空间 active 成员行。
// 不清除旧空间关系（D15/D23：接受后旧关系保留，P4 统一收敛）。
func p2R4A17AcceptDefaultSpace(
	t *testing.T, env *p2R4A17Env, userID string, role types.TenantRole,
) {
	t.Helper()
	env.seedMember(t, userID, p2R4DefaultTenant, role, types.TenantMemberStatusActive)
}

func p2R4A17ProbeTenant(t *testing.T, env *p2R4A17Env, token string) (int, uint64) {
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

// A17-1（预期红）：接受默认空间邀请后，同一受限 JWT 的 /auth/me 必须解析到
// 默认空间 10024，后续数据请求也按 10024 解析，不得落回旧空间 20000。
// 当前 middleware 回落 user.TenantID=20000 → 红。
func TestP2R4A17AfterAcceptSameJWTResolvesDefaultSpace(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	p2R4A17AcceptDefaultSpace(t, env, user.ID, types.TenantRoleAdmin)

	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "body=%s", me.Body.String())
	data := p2R4Data(t, me)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok,
		"接受后同一 JWT 的 /auth/me 必须解析到默认空间（当前 tenant=%v）", data["tenant"])
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"],
		"接受后同一 JWT 不得继续落旧空间 %d", p2R4OldTenant)
	require.Equal(t, false, data["tenant_required"])

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Equal(t, http.StatusOK, code,
		"接受后数据请求必须放行（当前 status=%d）", code)
	require.Equal(t, p2R4DefaultTenant, tenantID,
		"接受后数据请求必须按默认空间解析，不得落旧空间 %d", p2R4OldTenant)
}

// A17-2（预期红）：接受前同一受限 JWT 必须保持 tenantless（/auth/me 无
// tenant、数据路由 403/409），不得因 home=旧空间而落回 20000。
func TestP2R4A17BeforeAcceptStaysTenantless(t *testing.T) {
	env, _, login := newP2R4A17LegacyRestrictedUser(t, true)

	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "受限会话必须能读 /auth/me；body=%s", me.Body.String())
	data := p2R4Data(t, me)
	require.Nil(t, data["tenant"],
		"接受前 /auth/me 不得回落旧空间 tenant（当前=%v）", data["tenant"])
	require.Equal(t, true, data["tenant_required"])

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
		"接受前数据路由必须拒绝（当前 status=%d，旧空间 tenant=%d）", code, tenantID)
}

// A17-3（预期红）：默认空间 active 成员持 tenant=0 JWT 时必须解析 10024，
// 而不是 home/旧空间。当前回落 user.TenantID=20000 → 红。
func TestP2R4A17ActiveDefaultMemberWithZeroTenantJWT(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	p2R4A17AcceptDefaultSpace(t, env, user.ID, types.TenantRoleViewer)

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Equal(t, http.StatusOK, code,
		"默认空间 active 成员必须可访问数据路由（当前 status=%d）", code)
	require.Equal(t, p2R4DefaultTenant, tenantID,
		"tenant=0 JWT + 默认空间 active 成员必须解析 10024，不得落 home=%d", p2R4OldTenant)
}

// A17-4（守卫）：enabled=false 时保留旧回退——tenant=0 JWT 仍回落
// users.tenant_id（旧 home 20000）。用同一受限 token + 关闭外壳的中间件实例
// 验证中间件语义，不改登录侧（关闭外壳时生产登录本就不会签 tenant=0）。
func TestP2R4A17DisabledShellKeepsHomeTenantFallback(t *testing.T) {
	env, _, login := newP2R4A17LegacyRestrictedUser(t, true)

	disabled := false
	rbacOn := true
	disabledCfg := &config.Config{
		Auth:   &config.AuthConfig{},
		Tenant: &config.TenantConfig{EnableRBAC: &rbacOn},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &disabled,
			DefaultTenantID:  p2R4DefaultTenant,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		},
	}
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(env.tenantSvc, env.userSvc, env.memberSvc, nil, disabledCfg))
	engine.GET("/api/v1/_tenant-probe", p2R4A17Probe)

	w := p2R2HTTPDo(t, engine, http.MethodGet, "/api/v1/_tenant-probe", login.Token)
	require.Equal(t, http.StatusOK, w.Code,
		"enabled=false 时 tenant=0 必须保留旧回退；当前 status=%d body=%s",
		w.Code, w.Body.String())
	payload := p2R2HTTPJSON(t, w)
	tenantID, ok := payload["tenant_id"].(float64)
	require.True(t, ok)
	require.Equal(t, float64(p2R4OldTenant), tenantID,
		"enabled=false 时必须回落 users.tenant_id=%d", p2R4OldTenant)
}

// A17-5（预期红）：旧空间 active、默认空间无成员行且无邀请时，tenant=0 JWT
// 必须保持 tenantless，不得落旧空间。当前回落 user.TenantID=20000 → 红。
func TestP2R4A17NoDefaultMembershipStaysTenantless(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)

	// 登录时仅有 pending 邀请、没有成员行；这里撤掉邀请，复现「无 10024 成员
	// 且无邀请」但 JWT 仍是 tenant=0 的现场（例如邀请在登录后被撤回）。
	require.NoError(t, env.db.Unscoped().
		Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
		Delete(&types.TenantInvitation{}).Error)
	row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.Nil(t, row, "前置：默认空间不得有成员行")

	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "body=%s", me.Body.String())
	data := p2R4Data(t, me)
	require.Nil(t, data["tenant"],
		"无默认空间 active 成员时 /auth/me 不得回落旧空间（当前=%v）", data["tenant"])
	require.Equal(t, true, data["tenant_required"])

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
		"无默认空间 active 成员时数据路由必须拒绝（当前 status=%d，旧空间 tenant=%d）", code, tenantID)
}

// A17-5b（预期红）：默认空间只有非 active 成员行（invited/suspended）时，
// tenant=0 JWT 同样必须保持 tenantless——A17 只认 active 成员，不得把
// 历史 invited 行（迁移 000054）或 suspended 行当作可用空间，更不得回落旧空间。
func TestP2R4A17NonActiveDefaultMembershipStaysTenantless(t *testing.T) {
	for _, status := range []types.TenantMemberStatus{
		types.TenantMemberStatusInvited,
		types.TenantMemberStatusSuspended,
	} {
		status := status
		t.Run(string(status), func(t *testing.T) {
			env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
			env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, status)

			code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
			require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
				"默认空间成员状态=%s 时数据路由必须拒绝（当前 status=%d，旧空间 tenant=%d）",
				status, code, tenantID)
		})
	}
}

// A17-6a（守卫）：JWT tenant=10024 的 active 请求行为不变。
func TestP2R4A17ActiveDefaultTenantJWTUnchanged(t *testing.T) {
	env := newP2R4A17Env(t, true)
	user := env.seedUser(t, "p2-r4-a17-active", "p2-r4-a17-active@example.com", p2R4OldTenant, false)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
		"active 默认空间成员登录必须签发 tenant=10024 的 JWT")

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, p2R4DefaultTenant, tenantID, "JWT tenant=10024 的 active 请求不得被改变")

	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code)
	data := p2R4Data(t, me)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"])
	require.Equal(t, false, data["tenant_required"])
}

// A17-6b（守卫）：平台管理员/系统管理员语义不变——系统管理员仍可经
// X-Tenant-ID 访问任意空间（header 通道优先于 A17 的 tenant=0 回落）。
func TestP2R4A17SystemAdminHeaderAccessUnchanged(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	// 让受限用户成为系统管理员，验证 A17 修复不改变平台级 header 通道。
	require.NoError(t, env.db.Model(&types.User{}).Where("id = ?", user.ID).
		Update("is_system_admin", true).Error)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/_tenant-probe", nil)
	req.Header.Set("Authorization", "Bearer "+login.Token)
	req.Header.Set("X-Tenant-ID", itoa(p2R4OtherTenant))
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code,
		"系统管理员按 X-Tenant-ID 访问其他空间必须保持放行；body=%s", w.Body.String())
	payload := p2R2HTTPJSON(t, w)
	tenantID, ok := payload["tenant_id"].(float64)
	require.True(t, ok)
	require.Equal(t, float64(p2R4OtherTenant), tenantID,
		"系统管理员 X-Tenant-ID 通道必须解析到目标空间")
}

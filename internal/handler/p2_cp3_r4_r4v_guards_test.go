package handler

// P2 CP3 R4 复验新增守卫/端到端用例（2026-12-02）。
//
// 覆盖队长派单的 4 项：
//   A. X-Tenant-ID 头优先级：tenant=0 JWT + 畸形头 400、无权头 403、
//      系统管理员有效头按头解析（优先于 A17 默认空间）。
//   B. accept-by-token 端到端：遗留账号接受默认空间邀请后，同一 JWT 的
//      /auth/me 与数据路由解析到默认空间，旧空间关系保留。
//   C. /auth/validate 受限会话不回显旧 home 未过滤绑定；enabled=false
//      仍执行 D41 过滤（对照）。
//   D. 默认空间仅软删成员行时 A17 不解析、不复活。
//
// 形态：复用 R4 红阶段的真实链路夹具（middleware + handler + service +
// SQLite 仓储）；只新增测试，不改实现。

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

// p2R4VGetWithHeader 发送带 X-Tenant-ID 的 GET 请求。
func p2R4VGetWithHeader(
	t *testing.T, engine *gin.Engine, path, token, tenantHeader string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Tenant-ID", tenantHeader)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// p2R4VProbeTenant 用 e2e 环境注册的数据探针回显解析到的租户。
func p2R4VProbeTenant(t *testing.T, engine *gin.Engine, token string) (int, uint64) {
	t.Helper()
	w := p2R2HTTPDo(t, engine, http.MethodGet, "/api/v1/_r4v-probe", token)
	if w.Code != http.StatusOK {
		return w.Code, 0
	}
	payload := p2R2HTTPJSON(t, w)
	tenantID, ok := payload["tenant_id"].(float64)
	require.True(t, ok, "probe 响应缺 tenant_id: %s", w.Body.String())
	return w.Code, uint64(tenantID)
}

// R4V-A1：tenant=0 JWT 携带畸形 X-Tenant-ID 时必须 400。即使该用户已是
// 默认空间 active 成员（无头时 A17 可解析 10024），头解析/校验也先于
// A17 生效，不得静默忽略坏头。
func TestP2R4VHeaderMalformedRejectedBeforeA17(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	p2R4A17AcceptDefaultSpace(t, env, user.ID, types.TenantRoleAdmin)

	w := p2R4VGetWithHeader(t, env.engine, "/api/v1/_tenant-probe", login.Token, "not-a-number")
	require.Equal(t, http.StatusBadRequest, w.Code,
		"tenant=0 JWT + 畸形 X-Tenant-ID 必须 400；当前 status=%d body=%s",
		w.Code, w.Body.String())
}

// R4V-A2：tenant=0 JWT 携带无权访问的 X-Tenant-ID 时必须 403。目标空间
// 存在且合法，但用户不是成员、非系统管理员，头通道不得越权放行。
func TestP2R4VHeaderUnauthorizedRejectedBeforeA17(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	p2R4A17AcceptDefaultSpace(t, env, user.ID, types.TenantRoleViewer)

	w := p2R4VGetWithHeader(
		t, env.engine, "/api/v1/_tenant-probe", login.Token, itoa(p2R4OtherTenant))
	require.Equal(t, http.StatusForbidden, w.Code,
		"tenant=0 JWT + 无权 X-Tenant-ID 必须 403；当前 status=%d body=%s",
		w.Code, w.Body.String())
}

// R4V-A3：系统管理员持 tenant=0 JWT 时，有效 X-Tenant-ID 必须优先于 A17
// 的默认空间解析——同一 token 无头时解析 10024，有头时解析 30000。
func TestP2R4VHeaderWinsOverA17DefaultSpace(t *testing.T) {
	env, user, login := newP2R4A17LegacyRestrictedUser(t, true)
	p2R4A17AcceptDefaultSpace(t, env, user.ID, types.TenantRoleViewer)
	require.NoError(t, env.db.Model(&types.User{}).Where("id = ?", user.ID).
		Update("is_system_admin", true).Error)

	// 对照：无头时 A17 解析到默认空间 10024。
	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, p2R4DefaultTenant, tenantID,
		"无头时 A17 必须解析默认空间 10024")

	// 有头：系统管理员跨空间头通道优先。
	w := p2R4VGetWithHeader(
		t, env.engine, "/api/v1/_tenant-probe", login.Token, itoa(p2R4OtherTenant))
	require.Equal(t, http.StatusOK, w.Code,
		"系统管理员有效 X-Tenant-ID 必须放行；body=%s", w.Body.String())
	payload := p2R2HTTPJSON(t, w)
	got, ok := payload["tenant_id"].(float64)
	require.True(t, ok, "probe 响应缺 tenant_id: %s", w.Body.String())
	require.Equal(t, float64(p2R4OtherTenant), got,
		"有效头必须优先于 A17 默认空间（期望 %d，实际 %v）", p2R4OtherTenant, payload["tenant_id"])
}

// R4V-B1：accept-by-token 端到端。遗留账号（旧空间 20000 active、10024 无
// 成员行）先以受限会话登录；用默认空间 token 接受后不重签，同一 JWT 的
// /auth/me 与数据路由都必须解析到 10024，且旧空间关系保留。
func TestP2R4VAcceptByTokenThenSameJWTResolvesDefaultSpace(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	env.engine.GET("/api/v1/_r4v-probe", p2R4A17Probe)

	user := env.seedUser(t, "p2-r4v-e2e", "p2-r4v-e2e@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(time.Hour))

	login := env.login(t, user.Email)
	require.True(t, login.Success, "登录必须成功")
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"默认空间 pending 邀请下登录必须是受限会话（tenant_id=0）")

	// 接受前：受限会话保持 tenantless（A17 不落旧空间）。
	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "body=%s", me.Body.String())
	preData := p2R4Data(t, me)
	require.Nil(t, preData["tenant"], "接受前 /auth/me 不得回落旧空间")
	require.Equal(t, true, preData["tenant_required"])
	preCode, preTenant := p2R4VProbeTenant(t, env.engine, login.Token)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, preCode,
		"接受前数据路由必须拒绝（当前 status=%d tenant=%d）", preCode, preTenant)

	// 接受默认空间邀请 token。
	accept := p2R4PostJSON(t, env.engine, "/api/v1/me/invitations/accept-by-token",
		login.Token, map[string]string{"token": p2R4ShareToken})
	require.Equal(t, http.StatusOK, accept.Code,
		"默认空间 token 接受必须成功；当前 status=%d body=%s", accept.Code, accept.Body.String())
	row, err := env.members.Get(ctx, user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row, "接受后默认空间成员行必须写入")
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.Equal(t, types.TenantRoleAdmin, row.Role, "角色必须按邀请写入")

	// 同一 JWT（未重签）落默认空间。
	meAfter := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, meAfter.Code, "body=%s", meAfter.Body.String())
	data := p2R4Data(t, meAfter)
	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "接受后同一 JWT 的 /auth/me 必须解析到默认空间：%v", data["tenant"])
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"])
	require.Equal(t, false, data["tenant_required"])
	require.Equal(t, true, data["single_tenant"])

	afterCode, afterTenant := p2R4VProbeTenant(t, env.engine, login.Token)
	require.Equal(t, http.StatusOK, afterCode,
		"接受后同一 JWT 的数据请求必须放行（当前 status=%d）", afterCode)
	require.Equal(t, p2R4DefaultTenant, afterTenant,
		"接受后数据请求必须解析默认空间 10024")

	oldRow, err := env.members.Get(ctx, user.ID, p2R4OldTenant)
	require.NoError(t, err)
	require.NotNil(t, oldRow, "旧空间成员关系必须保留（D15/D23）")
	require.Equal(t, types.TenantMemberStatusActive, oldRow.Status)
}

// p2R4VValidateEnv 是 /auth/validate 专用最小环境：真实鉴权中间件 + 真实
// 用户/邀请服务 + SQLite 仓储，用于复现「受限会话（tenant=0）validate」。
type p2R4VValidateEnv struct {
	engine  *gin.Engine
	userSvc interfaces.UserService
}

func newP2R4VValidateEnv(t *testing.T) (*p2R4VValidateEnv, *types.User) {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r4v-validate.db")+"?_busy_timeout=5000"),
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

	shell := r2ScopeShell{enabled: true}
	memberSvc := service.NewTenantMemberService(members, nil, users, tokens)
	inviteSvc := service.NewTenantInvitationService(invitations, memberSvc, nil)
	r2WireSingleTenant(inviteSvc, shell)

	rbacOn := true
	enabled := true
	cfg := &config.Config{
		Auth:   &config.AuthConfig{},
		Tenant: &config.TenantConfig{EnableRBAC: &rbacOn},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &enabled,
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

	hash, err := bcrypt.GenerateFromPassword([]byte(p2R4Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: "p2-r4v-validate", Username: "p2-r4v-validate",
		Email: "p2-r4v-validate@example.com", PasswordHash: string(hash),
		TenantID: p2R4OldTenant, IsActive: true,
		Preferences: types.UserPreferences{BoundAgentIDsByTenant: map[string][]string{
			"20000": {"quick-answer", types.BuiltinWikiFixerID, "agent-r4v-secret"},
			"30000": {"cross-space-agent"},
		}},
	}
	require.NoError(t, users.CreateUser(context.Background(), user))
	require.NoError(t, members.Create(context.Background(), &types.TenantMember{
		UserID: user.ID, TenantID: p2R4OldTenant, Role: types.TenantRoleViewer,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}))
	require.NoError(t, invitations.Create(context.Background(), &types.TenantInvitation{
		TenantID: p2R4DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}))

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(tenantSvc, userSvc, memberSvc, nil, cfg))
	authHandler := NewAuthHandler(cfg, userSvc, tenantSvc, nil, inviteSvc, nil, nil, memberSvc)
	r2WireSingleTenant(authHandler, shell)
	engine.GET("/api/v1/auth/validate", authHandler.ValidateToken)

	return &p2R4VValidateEnv{engine: engine, userSvc: userSvc}, user
}

// p2R4VBoundAgentIDs 从 /auth/validate 的 user.preferences 中收集所有
// 工作区的 bound_agent_ids。
func p2R4VBoundAgentIDs(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	payload := p2R2HTTPJSON(t, w)
	userInfo, ok := payload["user"].(map[string]any)
	require.True(t, ok, "响应缺 user: %s", w.Body.String())
	prefs, _ := userInfo["preferences"].(map[string]any)
	bound, _ := prefs["bound_agent_ids_by_tenant"].(map[string]any)
	var ids []string
	for _, v := range bound {
		list, _ := v.([]any)
		for _, raw := range list {
			if id, ok := raw.(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// R4V-C1：受限会话（显式 tenant_id=0）调用 /auth/validate 时不得回显旧
// home 的未过滤绑定。当前实现因 activeTenantID=0 跳过 D41 过滤，会原样
// 返回 20000 键下的内部/未授权 agent，属缺陷。
func TestP2R4VValidateRestrictedSessionDoesNotEchoHomeBindings(t *testing.T) {
	env, user := newP2R4VValidateEnv(t)

	login, err := env.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: p2R4Password,
	})
	require.NoError(t, err)
	require.NotNil(t, login)
	require.True(t, login.Success, "登录必须成功")
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"默认空间 pending 邀请下登录必须是受限会话（tenant_id=0）")

	w := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/validate", login.Token)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())

	ids := p2R4VBoundAgentIDs(t, w)
	require.NotContains(t, ids, types.BuiltinWikiFixerID,
		"受限会话不得回显旧 home 的内部 agent 绑定")
	require.NotContains(t, ids, "agent-r4v-secret",
		"受限会话不得回显旧 home 的未授权 agent 绑定")
}

// R4V-C2：对照——enabled=false 时 /auth/validate 对活动工作区的 D41 过滤
// 不得被单租户开关关掉。
func TestP2R4VValidateDisabledShellStillFiltersActiveWorkspace(t *testing.T) {
	user := cp3HistoricUser()
	user.TenantID = cp3FilterTenant
	h := cp3BindingHandler(t, user)
	h.WithSingleTenantService(r2ScopeShell{enabled: false})
	disabled := false
	h.configInfo.SingleTenant = &config.SingleTenantConfig{
		Enabled:          &disabled,
		DefaultTenantID:  p2R4DefaultTenant,
		PlatformTenantID: 10000,
		DefaultRole:      string(types.TenantRoleViewer),
	}

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/validate", "", nil)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

// R4V-C3：对照——enabled=false 时显式 tenant_id=0（隔离期旧 token 残留）
// 仍应按旧语义回落 home 并执行 D41 过滤，不得因 A17 的 claim 投影改动
// 而跳过过滤。生产 disabled 登录不签发 tenant=0，此条守的是回退语义。
func TestP2R4VValidateExplicitZeroClaimDisabledFallsBackToHomeFilter(t *testing.T) {
	user := cp3HistoricUser()
	user.TenantID = cp3FilterTenant
	h := cp3BindingHandler(t, user)
	h.WithSingleTenantService(r2ScopeShell{enabled: false})
	disabled := false
	h.configInfo.SingleTenant = &config.SingleTenantConfig{
		Enabled:          &disabled,
		DefaultTenantID:  p2R4DefaultTenant,
		PlatformTenantID: 10000,
		DefaultRole:      string(types.TenantRoleViewer),
	}
	h.userService = &cp3BindingUserService{user: user, activeTenant: 0}

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/validate", "", nil)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

// R4V-D1：默认空间只有软删成员行时，A17 不得解析到默认空间（保持
// tenantless），也不得把软删行复活。登录侧按含软删读取识别为受限会话。
func TestP2R4VSoftDeletedDefaultMemberStaysTenantless(t *testing.T) {
	ctx := context.Background()
	env := newP2R4A17Env(t, true)
	user := env.seedUser(t, "p2-r4v-softdel", "p2-r4v-softdel@example.com", p2R4OldTenant, false)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
	require.NoError(t, env.db.
		Where("user_id = ? AND tenant_id = ?", user.ID, p2R4DefaultTenant).
		Delete(&types.TenantMember{}).Error)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"默认空间仅软删行时必须签发受限会话（tenant_id=0）")

	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "body=%s", me.Body.String())
	data := p2R4Data(t, me)
	require.Nil(t, data["tenant"], "软删成员行不得被 A17 解析为默认空间")
	require.Equal(t, true, data["tenant_required"])

	code, tenantID := p2R4A17ProbeTenant(t, env, login.Token)
	require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, code,
		"软删成员行时数据路由必须拒绝（当前 status=%d tenant=%d）", code, tenantID)

	row, err := env.members.Get(ctx, user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.Nil(t, row, "软删成员行不得被复活为可用成员")
	var raw types.TenantMember
	require.NoError(t, env.db.Unscoped().
		Where("user_id = ? AND tenant_id = ?", user.ID, p2R4DefaultTenant).
		First(&raw).Error)
	require.True(t, raw.DeletedAt.Valid, "软删标记必须保留")
}

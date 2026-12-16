package handler

// P2 CP3 R4 红阶段（A15 accept-by-token 绕一号一空间守卫；A16 /auth/me 投影 single_tenant）。
//
// A15（用户 2026-12-02 裁决）：默认空间邀请经「邀请链接 / 分享链接」接受，
// 与收件箱 Accept 同口径——仅 single_tenant.enabled 时绕过 T04 一号一空间
// 守卫、保留旧空间成员关系、角色按邀请写入；未注入外壳（nil）、开关关闭、
// 非默认空间、过期/无效 token 仍走原语义。
//
// A16（用户 2026-12-02 选 A）：GET /auth/me 的 data 增加 single_tenant 投影，
// 前端用它判定遗留用户（旧空间 active + 默认空间 pending）是否停在邀请页；
// enabled=false 时必须返回 false。Swagger 同步断言 docs/swagger.json。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 service + SQLite 仓储；
// 租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。实现未修时红。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
	p2R4DefaultTenant = uint64(10024)
	p2R4OldTenant     = uint64(20000)
	p2R4OtherTenant   = uint64(30000)
	p2R4Password      = "P2R4Pass123!"
	p2R4ShareToken    = "p2-r4-default-space-share-token"
)

type p2R4Env struct {
	db          *gorm.DB
	engine      *gin.Engine
	users       interfaces.UserRepository
	members     interfaces.TenantMemberRepository
	invitations interfaces.TenantInvitationRepository
	memberSvc   interfaces.TenantMemberService
	inviteSvc   interfaces.TenantInvitationService
	userSvc     interfaces.UserService
}

func newP2R4Env(t *testing.T, enabled bool) *p2R4Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r4.db")+"?_busy_timeout=5000"),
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
	invHandler := NewTenantInvitationHandler(inviteSvc, userSvc, tenantSvc, memberSvc, nil, cfg)
	r2WireSingleTenant(invHandler, shell)

	v1 := engine.Group("/api/v1")
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.POST("/me/invitations/accept-by-token", invHandler.AcceptMyInvitationByToken)

	return &p2R4Env{
		db: db, engine: engine, users: users, members: members,
		invitations: invitations, memberSvc: memberSvc,
		inviteSvc: inviteSvc, userSvc: userSvc,
	}
}

func (e *p2R4Env) seedUser(
	t *testing.T, id, email string, homeTenant uint64,
) *types.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(p2R4Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: string(hash),
		TenantID: homeTenant, IsActive: true,
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

func (e *p2R4Env) seedMember(
	t *testing.T, userID string, tenantID uint64,
	role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.members.Create(context.Background(), &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}))
}

func (e *p2R4Env) seedTokenInvitation(
	t *testing.T, invitee string, tenantID uint64, role types.TenantRole,
	token string, expiresAt time.Time,
) *types.TenantInvitation {
	t.Helper()
	inv := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: invitee, Token: token, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: expiresAt,
	}
	require.NoError(t, e.invitations.Create(context.Background(), inv))
	return inv
}

func (e *p2R4Env) login(t *testing.T, email string) *types.LoginResponse {
	t.Helper()
	resp, err := e.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: email, Password: p2R4Password,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	return resp
}

func p2R4TokenTenant(t *testing.T, token string) uint64 {
	t.Helper()
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(token, claims)
	require.NoError(t, err)
	tenant, ok := claims["tenant_id"].(float64)
	require.True(t, ok, "access token 应带 tenant_id")
	return uint64(tenant)
}

func p2R4PostJSON(
	t *testing.T, engine *gin.Engine, path, token string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func p2R4Data(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	data, ok := p2R2HTTPJSON(t, w)["data"].(map[string]any)
	require.True(t, ok, "response missing data: %s", w.Body.String())
	return data
}

// A15-1（预期红）：既有账号（旧空间 active、默认空间无成员行）持默认空间
// 邀请 token 调用 accept-by-token 必须成功：10024 成员 active、角色=邀请角色、
// 旧空间关系保留。当前被 assertSingleSpaceMembership 拒绝（409）。
func TestP2R4A15AcceptByTokenDefaultSpaceBypassesSingleSpaceGuard(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a15", "p2-r4-a15@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, user.ID, p2R4DefaultTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(time.Hour))

	login := env.login(t, user.Email)
	require.True(t, login.Success)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"默认空间 pending 邀请下登录必须是受限会话（tenant_id=0）")

	w := p2R4PostJSON(t, env.engine, "/api/v1/me/invitations/accept-by-token",
		login.Token, map[string]string{"token": p2R4ShareToken})
	require.Equal(t, http.StatusOK, w.Code,
		"默认空间邀请 token 必须绕过一号一空间守卫；当前 status=%d body=%s",
		w.Code, w.Body.String())

	data := p2R4Data(t, w)
	membership, ok := data["membership"].(map[string]any)
	require.True(t, ok, "response missing membership: %s", w.Body.String())
	require.Equal(t, float64(p2R4DefaultTenant), membership["tenant_id"])
	require.Equal(t, string(types.TenantRoleAdmin), membership["role"],
		"角色必须按邀请写入")
	require.Equal(t, string(types.TenantMemberStatusActive), membership["status"])

	row, err := env.members.Get(ctx, user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row, "默认空间成员行必须写入")
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)

	oldRow, err := env.members.Get(ctx, user.ID, p2R4OldTenant)
	require.NoError(t, err)
	require.NotNil(t, oldRow, "旧空间成员关系必须保留（P4 统一收敛）")
	require.Equal(t, types.TenantMemberStatusActive, oldRow.Status)
}

// A15-2（守卫）：未注入外壳（nil）时默认空间 token 仍被一号一空间守卫拒绝。
func TestP2R4A15NilShellStillEnforcesSingleSpaceGuard(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a15-nil", "p2-r4-a15-nil@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, "", p2R4DefaultTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(time.Hour))

	unwired := service.NewTenantInvitationService(env.invitations, env.memberSvc, nil)
	_, err := unwired.AcceptByToken(ctx, p2R4ShareToken, user.ID)
	require.ErrorIs(t, err, service.ErrUserAlreadyInSpace,
		"未注入外壳时默认空间 token 必须继续被守卫拒绝（fail-safe）")

	row, err := env.members.Get(ctx, user.ID, p2R4DefaultTenant)
	require.NoError(t, err)
	require.Nil(t, row, "被守卫拒绝时不得写入默认空间成员行")
}

// A15-3（守卫）：开关关闭时恢复原语义，默认空间 token 仍被守卫拒绝。
func TestP2R4A15DisabledShellKeepsSingleSpaceGuard(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, false)
	user := env.seedUser(t, "p2-r4-a15-off", "p2-r4-a15-off@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, "", p2R4DefaultTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(time.Hour))

	_, err := env.inviteSvc.AcceptByToken(ctx, p2R4ShareToken, user.ID)
	require.ErrorIs(t, err, service.ErrUserAlreadyInSpace,
		"enabled=false 时必须恢复一号一空间旧语义")
}

// A15-4（守卫）：外壳开启时非默认空间 token 由 B3b 在预览阶段直接判失效，
// 不再进入一号一空间守卫；默认空间/无外壳守卫由 A15-2/A15-3 覆盖。
func TestP2R4A15NonDefaultTenantTokenKeepsSingleSpaceGuard(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a15-other", "p2-r4-a15-other@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, "", p2R4OtherTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(time.Hour))

	_, err := env.inviteSvc.AcceptByToken(ctx, p2R4ShareToken, user.ID)
	require.ErrorIs(t, err, service.ErrInvitationTokenInvalid,
		"外壳开启时非默认空间邀请必须按失效拒绝（B3b 先于一号一空间守卫）")

	row, getErr := env.members.Get(ctx, user.ID, p2R4OtherTenant)
	require.NoError(t, getErr)
	require.Nil(t, row, "失效拒绝不得写入非默认空间成员行")
}

// A15-5（守卫）：默认空间但 token 过期/无效时保留原错误，不因例外放行。
func TestP2R4A15DefaultSpaceExpiredOrInvalidTokenKeepsOriginalError(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a15-expired", "p2-r4-a15-expired@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, "", p2R4DefaultTenant, types.TenantRoleAdmin,
		p2R4ShareToken, time.Now().Add(-time.Minute))

	_, err := env.inviteSvc.AcceptByToken(ctx, p2R4ShareToken, user.ID)
	require.ErrorIs(t, err, service.ErrInvitationTokenInvalid,
		"默认空间过期 token 必须保持 ErrInvitationTokenInvalid")

	_, err = env.inviteSvc.AcceptByToken(ctx, "not-a-real-token", user.ID)
	require.ErrorIs(t, err, service.ErrInvitationTokenInvalid,
		"无效 token 必须保持 ErrInvitationTokenInvalid")
}

// A15-6（守卫）：默认空间但角色不可分配（历史 owner/contributor）仍拒绝。
func TestP2R4A15DefaultSpaceNonAssignableRoleStillRejected(t *testing.T) {
	ctx := context.Background()
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a15-role", "p2-r4-a15-role@example.com", p2R4OldTenant)
	env.seedMember(t, user.ID, p2R4OldTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedTokenInvitation(
		t, "", p2R4DefaultTenant, types.TenantRoleOwner,
		p2R4ShareToken, time.Now().Add(time.Hour))

	_, err := env.inviteSvc.AcceptByToken(ctx, p2R4ShareToken, user.ID)
	require.ErrorIs(t, err, service.ErrInvitationRoleNotAssignable,
		"历史 owner/contributor 链接不得因默认空间例外被激活")
}

// A16-1（预期红）：enabled=true 时 /auth/me data 必须投影 single_tenant=true，
// 既有字段与 active 成员行为不变。
func TestP2R4A16AuthMeProjectsSingleTenantEnabled(t *testing.T) {
	env := newP2R4Env(t, true)
	user := env.seedUser(t, "p2-r4-a16-on", "p2-r4-a16-on@example.com", p2R4DefaultTenant)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	w := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	data := p2R4Data(t, w)

	require.Equal(t, true, data["single_tenant"],
		"/auth/me data.single_tenant 必须为 true（当前缺失=%v）", data["single_tenant"])

	tenant, ok := data["tenant"].(map[string]any)
	require.True(t, ok, "active 成员必须仍返回 tenant: %v", data["tenant"])
	require.Equal(t, float64(p2R4DefaultTenant), tenant["id"])
	require.Equal(t, false, data["tenant_required"])
	memberships, ok := data["memberships"].([]any)
	require.True(t, ok, "memberships 必须是数组")
	require.NotEmpty(t, memberships, "active 成员必须仍返回 memberships")
	userInfo, ok := data["user"].(map[string]any)
	require.True(t, ok, "user 必须仍在 data 中")
	require.Equal(t, user.ID, userInfo["id"])
}

// A16-2（预期红）：enabled=false 时 /auth/me data.single_tenant 必须为 false。
func TestP2R4A16AuthMeProjectsSingleTenantDisabled(t *testing.T) {
	env := newP2R4Env(t, false)
	user := env.seedUser(t, "p2-r4-a16-off", "p2-r4-a16-off@example.com", p2R4DefaultTenant)
	env.seedMember(t, user.ID, p2R4DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	w := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	data := p2R4Data(t, w)

	require.Equal(t, false, data["single_tenant"],
		"enabled=false 时 data.single_tenant 必须为 false（当前缺失=%v）", data["single_tenant"])
}

// A16-3（预期红）：Swagger 的 CurrentUserData 必须包含 boolean single_tenant。
func TestP2R4A16SwaggerDocumentsSingleTenantProjection(t *testing.T) {
	raw, err := os.ReadFile("../../docs/swagger.json")
	require.NoError(t, err, "docs/swagger.json 必须存在（C9 生成物）")
	var doc struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	def, ok := doc.Definitions["internal_handler.CurrentUserData"]
	require.True(t, ok, "Swagger 缺少 internal_handler.CurrentUserData 定义")
	prop, ok := def.Properties["single_tenant"]
	require.True(t, ok, "CurrentUserData 缺少 single_tenant 字段（当前 Swagger 未同步）")
	require.Equal(t, "boolean", prop.Type, "single_tenant 必须是 boolean")
}

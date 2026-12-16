package handler

// P2 CP3 R2 复验（A11 端到端）：invited 用户在真实 HTTP 链路上完成「引导接受邀请」。
//
// 形态：home=10024、tenant_members 行 status=invited 的既有账号。
//   1. 真实 userService.Login → 单租户受限会话（ActiveTenant=nil、memberships 空、
//      JWT tenant_id=0）；
//   2. 用该受限 token 走生产 middleware.Auth（JWT 校验 → 目标空间 → 角色解析）：
//      GET /api/v1/auth/me → 200（tenantless 会话）；
//      GET /api/v1/me/invitations → 200 且包含该 10024 邀请；
//      POST /api/v1/me/invitations/:id/accept → 200；
//   3. 成员行变为 active，角色取邀请角色（admin）。
//
// 全部依赖是生产实现（middleware / handler / service / SQLite 仓储），只有租户目录
// 是只读替身（GetTenantByID / GetTenantsByIDs）；不使用 fake 绕过鉴权链。

import (
	"context"
	"encoding/json"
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
	p2R2HTTPTenant   = uint64(10024)
	p2R2HTTPPassword = "P2R2HttpPass123!"
)

type p2R2HTTPEnv struct {
	engine  *gin.Engine
	members interfaces.TenantMemberRepository
	userSvc interfaces.UserService
	userID  string
	invID   uint64
}

func newP2R2HTTPEnv(t *testing.T) *p2R2HTTPEnv {
	t.Helper()
	ctx := context.Background()

	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r2-http.db")+"?_busy_timeout=5000"),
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
	cfg := &config.Config{
		Auth:   &config.AuthConfig{},
		Tenant: &config.TenantConfig{EnableRBAC: &rbacOn},
	}
	tenantSvc := &r2ScopeTenantService{}
	userSvc := service.NewUserService(cfg, users, tokens, tenantSvc, memberSvc, nil)
	r2WireSingleTenant(userSvc, shell)
	userSvc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	}).WithInvitationRepository(invitations)

	hash, err := bcrypt.GenerateFromPassword([]byte(p2R2HTTPPassword), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: "p2-r2-http", Username: "p2-r2-http", Email: "p2-r2-http@example.com",
		PasswordHash: string(hash), TenantID: p2R2HTTPTenant, IsActive: true,
	}
	require.NoError(t, users.CreateUser(ctx, user))
	require.NoError(t, members.Create(ctx, &types.TenantMember{
		UserID: user.ID, TenantID: p2R2HTTPTenant, Role: types.TenantRoleAdmin,
		Status: types.TenantMemberStatusInvited, JoinedAt: time.Now(),
	}))
	inv := &types.TenantInvitation{
		TenantID: p2R2HTTPTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, invitations.Create(ctx, inv))

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(tenantSvc, userSvc, memberSvc, nil, cfg))

	authHandler := NewAuthHandler(cfg, userSvc, tenantSvc, nil, inviteSvc, nil, nil, memberSvc)
	authHandler.WithSingleTenantService(shell)
	invHandler := NewTenantInvitationHandler(inviteSvc, userSvc, tenantSvc, memberSvc, nil, cfg)
	invHandler.WithSingleTenantService(shell)

	v1 := engine.Group("/api/v1")
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.GET("/me/invitations", invHandler.ListMyInvitations)
	v1.POST("/me/invitations/:inv_id/accept", invHandler.AcceptMyInvitation)

	return &p2R2HTTPEnv{
		engine: engine, members: members, userSvc: userSvc, userID: user.ID, invID: inv.ID,
	}
}

func p2R2HTTPDo(
	t *testing.T, engine *gin.Engine, method, path, token string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func p2R2HTTPJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload), "body=%s", w.Body.String())
	return payload
}

// TestP2R2A11InvitedUserAcceptsInvitationOverRealHTTPChain 是队长要求的组合用例：
// middleware + handler + service 单条链路，不使用 fake 绕过鉴权。
func TestP2R2A11InvitedUserAcceptsInvitationOverRealHTTPChain(t *testing.T) {
	ctx := context.Background()
	env := newP2R2HTTPEnv(t)

	// 1. 真实登录：invited 成员行 → 受限会话（tenantless 受限 token）。
	login, err := env.userSvc.Login(ctx, &types.LoginRequest{
		Email: "p2-r2-http@example.com", Password: p2R2HTTPPassword,
	})
	require.NoError(t, err)
	require.NotNil(t, login)
	require.True(t, login.Success, "invited 行不阻断登录本身")
	require.Nil(t, login.ActiveTenant, "登录不得把 invited 行激活为默认空间会话")
	require.Empty(t, login.Memberships, "未接受邀请不得出现在 memberships")
	require.NotEmpty(t, login.Token)

	claims := jwt.MapClaims{}
	_, _, err = jwt.NewParser().ParseUnverified(login.Token, claims)
	require.NoError(t, err)
	tenantClaim, ok := claims["tenant_id"].(float64)
	require.True(t, ok, "access token 应带 tenant_id")
	require.Equal(t, float64(0), tenantClaim, "受限会话 token 的 tenant_id 必须为 0")

	// 2. 受限 token 经真实 middleware 放行身份级路由。
	me := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/auth/me", login.Token)
	require.Equal(t, http.StatusOK, me.Code, "受限会话必须能读 /auth/me；body=%s", me.Body.String())
	require.True(t, p2R2HTTPJSON(t, me)["success"].(bool))

	// 3. 收件箱返回该 10024 邀请（后端按默认空间收窄）。
	list := p2R2HTTPDo(t, env.engine, http.MethodGet, "/api/v1/me/invitations", login.Token)
	require.Equal(t, http.StatusOK, list.Code, "受限会话必须能列邀请；body=%s", list.Body.String())
	listPayload := p2R2HTTPJSON(t, list)
	data, _ := listPayload["data"].(map[string]any)
	require.NotNil(t, data, "response missing data: %+v", listPayload)
	rows, _ := data["invitations"].([]any)
	require.Len(t, rows, 1, "singleTenant 收件箱只应包含默认空间邀请")
	row, _ := rows[0].(map[string]any)
	require.Equal(t, float64(p2R2HTTPTenant), row["tenant_id"])
	require.Equal(t, float64(env.invID), row["id"])

	// 4. 真实 handler + service 接受邀请。
	accept := p2R2HTTPDo(t, env.engine, http.MethodPost,
		"/api/v1/me/invitations/"+itoa(env.invID)+"/accept", login.Token)
	require.Equal(t, http.StatusOK, accept.Code, "受限会话必须能接受邀请；body=%s", accept.Body.String())

	// 5. 成员行 active，角色取邀请角色。
	member, err := env.members.Get(ctx, env.userID, p2R2HTTPTenant)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status, "接受邀请后成员必须 active")
	require.Equal(t, types.TenantRoleAdmin, member.Role, "接受邀请后必须按邀请角色生效")
}

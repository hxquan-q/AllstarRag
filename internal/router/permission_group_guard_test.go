package router

// T05 票级测试：权限组管理端路由的注册与 RBAC 守卫。
// 只验证路由真实注册与守卫链，不触碰 service（系统管理员路径用非法 JSON
// 让 handler 返回 400，证明请求已穿过守卫抵达 handler）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const pgGuardBasePath = "/api/v1/system/admin/permission-groups"

type pgGuardSession struct {
	role        types.TenantRole
	userID      string
	systemAdmin bool
	tenantID    uint64
}

func pgGuardRBACConfig() *config.Config {
	rbacOn := true
	return &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &rbacOn}}
}

func pgGuardContext(s pgGuardSession) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		ctx = context.WithValue(ctx, types.TenantIDContextKey, s.tenantID)
		ctx = context.WithValue(ctx, types.UserIDContextKey, s.userID)
		if s.role != "" {
			ctx = context.WithValue(ctx, types.TenantRoleContextKey, s.role)
		}
		ctx = context.WithValue(ctx, types.SystemAdminContextKey, s.systemAdmin)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func pgGuardEngine(t *testing.T, s pgGuardSession) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	if s.tenantID == 0 {
		s.tenantID = 7
	}
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(pgGuardContext(s))
	RegisterPermissionGroupRoutes(
		engine.Group("/api/v1"), handler.NewPermissionGroupHandler(nil),
		&rbacGuards{cfg: pgGuardRBACConfig()},
	)
	return engine
}

func pgGuardRequest(
	t *testing.T, engine *gin.Engine, method, path, body string,
) int {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, req)
	return w.Code
}

// 10 条路由必须真实注册；路径与 T05 契约一致。
func TestPermissionGroupRoutesRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	RegisterPermissionGroupRoutes(
		engine.Group("/api/v1"), handler.NewPermissionGroupHandler(nil),
		&rbacGuards{cfg: pgGuardRBACConfig()},
	)

	registered := map[string]bool{}
	for _, route := range engine.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	want := []string{
		"GET " + pgGuardBasePath,
		"POST " + pgGuardBasePath,
		"GET " + pgGuardBasePath + "/user-grants",
		"PUT " + pgGuardBasePath + "/user-grants",
		"GET " + pgGuardBasePath + "/:id",
		"PATCH " + pgGuardBasePath + "/:id",
		"DELETE " + pgGuardBasePath + "/:id",
		"PUT " + pgGuardBasePath + "/:id/members",
		"PUT " + pgGuardBasePath + "/:id/agents",
		"PUT " + pgGuardBasePath + "/:id/knowledge-bases",
	}
	for _, route := range want {
		require.True(t, registered[route], route+" must be registered")
	}
}

// owner/admin/viewer（均非系统管理员）调用任一写接口 → 403。
func TestPermissionGroupRoutesRejectNonSystemAdmin(t *testing.T) {
	writeRoutes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, pgGuardBasePath, `{"name":"x","department_key":"d"}`},
		{http.MethodPut, pgGuardBasePath + "/user-grants", `{"user_id":"u1","grants":[]}`},
		{http.MethodPatch, pgGuardBasePath + "/g1", `{"name":"x"}`},
		{http.MethodDelete, pgGuardBasePath + "/g1", ""},
		{http.MethodPut, pgGuardBasePath + "/g1/members", `{"member_ids":[]}`},
		{http.MethodPut, pgGuardBasePath + "/g1/agents", `{"agent_ids":[]}`},
		{http.MethodPut, pgGuardBasePath + "/g1/knowledge-bases", `{"knowledge_base_ids":[]}`},
	}
	roles := []types.TenantRole{
		types.TenantRoleOwner,
		types.TenantRoleAdmin,
		types.TenantRoleViewer,
	}
	for _, role := range roles {
		role := role
		t.Run(string(role), func(t *testing.T) {
			engine := pgGuardEngine(t, pgGuardSession{
				role: role, userID: "u-" + string(role), tenantID: 7,
			})
			for _, route := range writeRoutes {
				code := pgGuardRequest(t, engine, route.method, route.path, route.body)
				require.Equal(t, http.StatusForbidden, code,
					"%s %s must be 403 for role %s", route.method, route.path, role)
			}
		})
	}
}

// 系统管理员在任意工作区角色下都穿过守卫；非法 JSON 使 handler 返回 400。
func TestPermissionGroupRoutesSystemAdminPassesGuard(t *testing.T) {
	for _, role := range []types.TenantRole{"", types.TenantRoleViewer, types.TenantRoleContributor} {
		role := role
		t.Run(string(role), func(t *testing.T) {
			engine := pgGuardEngine(t, pgGuardSession{
				role: role, userID: "sysadmin-1", systemAdmin: true, tenantID: 7,
			})
			code := pgGuardRequest(t, engine, http.MethodPost, pgGuardBasePath, "not-json")
			require.Equal(t, http.StatusBadRequest, code,
				"system admin must reach the handler regardless of workspace role")
		})
	}
}

// 未登录（无任何认证通道）→ 401。走真实 Auth 中间件。
func TestPermissionGroupRoutesUnauthenticated401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(nil, nil, nil, nil, pgGuardRBACConfig()))
	RegisterPermissionGroupRoutes(
		engine.Group("/api/v1"), handler.NewPermissionGroupHandler(nil),
		&rbacGuards{cfg: pgGuardRBACConfig()},
	)

	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, pgGuardBasePath},
		{http.MethodPatch, pgGuardBasePath + "/g1"},
		{http.MethodDelete, pgGuardBasePath + "/g1"},
		{http.MethodPut, pgGuardBasePath + "/g1/members"},
	} {
		code := pgGuardRequest(t, engine, route.method, route.path, `{}`)
		require.Equal(t, http.StatusUnauthorized, code,
			"%s %s must be 401 without auth", route.method, route.path)
	}
}

package middleware

// P2 R8c 红阶段（E3，Codex P2-2F9A）：无空间系统管理员能到/能操作系统设置。
//
// 背景：`authenticateJWTUser` 在 targetTenantID == 0 时只放行
// `isTenantOptionalAPI`，系统管理员的设置接口不在名单，直接被 409
// TENANT_REQUIRED 拦截（设计清单 R8C-DESIGN-NOTES.md §3，用户 2026-12-02
// 拍板方案 A）。
//
// 修复口径（方案 A）：仅「single_tenant 开启 + 系统管理员 + 无租户」时窄放行
//   - GET    /api/v1/system/admin/settings
//   - GET/PUT/DELETE /api/v1/system/admin/settings/{key}
//   - GET    /api/v1/system/admin/settings-summary
// 普通用户仍拒绝；不复活成员；不按整个 /system/admin/ 前缀放开。
//
// 本文件用真实 `Auth` 中间件 + dummy next handler 断言最终行为，不绑定
// 实现细节。预期红：四条设置路由当前都会 409 且不进入 next。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// p2R8CE3TokenUserService 用固定用户/claim 响应 ValidateToken，只覆盖
// Auth 的 JWT 通道需要的唯一方法。
type p2R8CE3TokenUserService struct {
	interfaces.UserService
	user        *types.User
	jwtTenantID uint64
}

func (s *p2R8CE3TokenUserService) ValidateToken(
	context.Context, string,
) (*types.User, uint64, error) {
	return s.user, s.jwtTenantID, nil
}

// p2R8CE3Config 构造单租户开关 + RBAC 配置。enabled 用指针区分显式关闭。
func p2R8CE3Config(singleTenantEnabled bool) *config.Config {
	rbac := true
	enabled := singleTenantEnabled
	return &config.Config{
		Tenant: &config.TenantConfig{EnableRBAC: &rbac},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &enabled,
			DefaultTenantID:  10024,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		},
	}
}

// p2R8CE3RunAuth 走真实 Auth 中间件；返回响应状态码与是否进入 next handler。
func p2R8CE3RunAuth(
	t *testing.T,
	user *types.User,
	jwtTenantID uint64,
	members interfaces.TenantMemberService,
	cfg *config.Config,
	method string,
	path string,
) (status int, reachedHandler bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 10024, Name: "default"}},
		&p2R8CE3TokenUserService{user: user, jwtTenantID: jwtTenantID},
		members,
		nil,
		cfg,
	))
	engine.Any("/*path", func(c *gin.Context) {
		reachedHandler = true
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer p2-r8c-e3-token")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w.Code, reachedHandler
}

// E3-1..E3-5（预期红）：无成员系统管理员 + 外壳开启 + tenantless JWT 必须能
// 进入约定的系统设置接口，由后续 handler 处理。
func TestP2R8CE3TenantlessSystemAdminCanReachSystemSettings(t *testing.T) {
	user := &types.User{ID: "p2-r8c-e3-sys", TenantID: 0, IsActive: true, IsSystemAdmin: true}
	members := newFakeMemberService()
	cfg := p2R8CE3Config(true)

	cases := []struct {
		name   string
		method string
		path   string
	}{
		{"E3-1 GET settings", http.MethodGet, "/api/v1/system/admin/settings"},
		{"E3-2 GET setting by key", http.MethodGet, "/api/v1/system/admin/settings/tenant.auto_accept_invitation"},
		{"E3-3 PUT setting by key", http.MethodPut, "/api/v1/system/admin/settings/tenant.auto_accept_invitation"},
		{
			"E3-4 DELETE setting by key", http.MethodDelete,
			"/api/v1/system/admin/settings/tenant.auto_accept_invitation",
		},
		{"E3-5 GET settings-summary", http.MethodGet, "/api/v1/system/admin/settings-summary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, reached := p2R8CE3RunAuth(t, user, 0, members, cfg, tc.method, tc.path)
			require.True(t, reached,
				"无空间系统管理员必须放行 %s %s（当前 409 TENANT_REQUIRED）", tc.method, tc.path)
			require.Equal(t, http.StatusOK, status)
		})
	}
}

// E3 守卫：无空间普通用户（非系统管理员）访问设置接口仍必须被拒绝，
// 409 或 403 均可接受；关键是不得进入 next。
func TestP2R8CE3TenantlessOrdinaryUserStillBlocked(t *testing.T) {
	user := &types.User{ID: "p2-r8c-e3-user", TenantID: 0, IsActive: true}
	members := newFakeMemberService()
	cfg := p2R8CE3Config(true)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/system/admin/settings"},
		{http.MethodPut, "/api/v1/system/admin/settings/tenant.auto_accept_invitation"},
		{http.MethodGet, "/api/v1/system/admin/settings-summary"},
	} {
		status, reached := p2R8CE3RunAuth(t, user, 0, members, cfg, tc.method, tc.path)
		require.False(t, reached,
			"普通无空间用户不得放行 %s %s", tc.method, tc.path)
		require.Contains(t, []int{http.StatusConflict, http.StatusForbidden}, status,
			"普通无空间用户访问 %s %s 只能是 409 或 403", tc.method, tc.path)
	}
}

// E3 守卫：外壳显式关闭时，无空间系统管理员仍走旧 fail-closed（409），
// 证明放行是窄的、依赖单租户开关。
func TestP2R8CE3ShellDisabledSystemAdminStillBlocked(t *testing.T) {
	user := &types.User{ID: "p2-r8c-e3-sys-off", TenantID: 0, IsActive: true, IsSystemAdmin: true}
	members := newFakeMemberService()
	cfg := p2R8CE3Config(false)

	status, reached := p2R8CE3RunAuth(
		t, user, 0, members, cfg, http.MethodGet, "/api/v1/system/admin/settings")
	require.False(t, reached, "外壳关闭时无空间系统管理员不得放行设置接口")
	require.Equal(t, http.StatusConflict, status, "外壳关闭时应保持 409 TENANT_REQUIRED")
}

// E3 守卫（窄放行）：只放开设置相关路径，其余 /system/admin/ 接口在无租户
// 系统管理员下仍被 409 拦截，不得按前缀整体放开。
func TestP2R8CE3TenantlessSystemAdminOtherAdminAPIsStayBlocked(t *testing.T) {
	user := &types.User{ID: "p2-r8c-e3-sys-narrow", TenantID: 0, IsActive: true, IsSystemAdmin: true}
	members := newFakeMemberService()
	cfg := p2R8CE3Config(true)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/system/admin/users"},
		{http.MethodGet, "/api/v1/system/admin/runtime/queues"},
		{http.MethodPost, "/api/v1/system/admin/settings"},
	} {
		status, reached := p2R8CE3RunAuth(t, user, 0, members, cfg, tc.method, tc.path)
		require.False(t, reached,
			"窄放行不得覆盖 %s %s", tc.method, tc.path)
		require.Equal(t, http.StatusConflict, status,
			"%s %s 应保持 409 TENANT_REQUIRED", tc.method, tc.path)
	}
}

// E3 守卫：系统管理员在默认空间有 active 成员关系时行为不变——照常解析出
// 空间会话并放行，不因窄放行分支引入回退。
func TestP2R8CE3SystemAdminWithActiveMembershipUnchanged(t *testing.T) {
	user := &types.User{ID: "p2-r8c-e3-sys-member", TenantID: 0, IsActive: true, IsSystemAdmin: true}
	members := newFakeMemberService()
	members.seedActive(user.ID, 10024, types.TenantRoleViewer)
	cfg := p2R8CE3Config(true)

	status, reached := p2R8CE3RunAuth(
		t, user, 0, members, cfg, http.MethodGet, "/api/v1/system/admin/settings")
	require.True(t, reached, "有 active 成员关系的系统管理员应保持原有空间会话放行")
	require.Equal(t, http.StatusOK, status)
}

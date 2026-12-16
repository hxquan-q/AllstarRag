package middleware

// P2 CP3 R2 红阶段（A11）：「引导接受邀请」的身份级 HTTP 链路。
//
// 背景（R1 业务轴 high）：invited 用户登录后拿到 tenant_id=0 的受限 token；
// middleware 在 resolveTargetTenant 里把 claim=0 回落成 user.TenantID=10024，
// 于是 isTenantOptionalAPI 的 target==0 分支永远进不去，1.5 非 active 行
// fail-closed 直接把 /auth/me、/me/invitations* 全部 403，接受邀请成死局。
//
// 修复口径（R1 建议）：在解析出 target 之后、角色判定之前，对
// isTenantOptionalAPI 命中的路径直接挂 tenantless 会话，不要求 tenant role；
// 数据路由仍按 1.5 fail-closed 拒绝。本文件只断言最终行为，不绑定实现细节。
//
// 红灯原因：这些用例当前都会走到 1.5 fail-closed（ok=false / 403），
// 或把受限 optional 路由误当成普通路由处理；不是编译/夹具错误。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// p2R2InvitedUser 是 A11 的夹具形态：home=10024，但该空间只有 invited 行，
// 登录按 A9 签发 tenant_id=0 的受限 token。
func p2R2InvitedMemberService() *fakeMemberService {
	svc := newFakeMemberService()
	p2SeedMember(svc, "p2-a11", 10024, types.TenantRoleAdmin, types.TenantMemberStatusInvited)
	return svc
}

// p2R2Authenticate 用真实 authenticateJWTUser 走一遍 JWT 会话解析。
// jwtTenantID=0 即受限 token 的 claim。
func p2R2Authenticate(
	t *testing.T,
	user *types.User,
	members *fakeMemberService,
	method string,
	path string,
) (ok bool, status int, ctx context.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, nil)
	tenants := &fakeTenantService{tenant: &types.Tenant{ID: 10024, Name: "default"}}
	ok = authenticateJWTUser(c, tenants, members, cfgWithRBAC(true), user, 0)
	return ok, rec.Code, c.Request.Context()
}

// A11-1a：受限 invited 会话必须能读自己的身份（/auth/me 200）。
func TestP2R2A11RestrictedSessionCanReadAuthMe(t *testing.T) {
	user := &types.User{ID: "p2-a11", TenantID: 10024, IsActive: true}
	ok, status, ctx := p2R2Authenticate(t, user, p2R2InvitedMemberService(), http.MethodGet, "/api/v1/auth/me")
	require.True(t, ok, "invited 受限会话必须放行 /auth/me（当前 403）")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "p2-a11", mustUserID(ctx, t), "tenantless 会话仍要带 user 身份")
	_, hasTenant := types.TenantIDFromContext(ctx)
	require.False(t, hasTenant, "受限会话不得伪装成 10024 的有效空间")
}

// A11-1b：受限 invited 会话必须能列自己的邀请（/me/invitations 200）。
func TestP2R2A11RestrictedSessionCanListInvitations(t *testing.T) {
	user := &types.User{ID: "p2-a11", TenantID: 10024, IsActive: true}
	ok, status, ctx := p2R2Authenticate(
		t, user, p2R2InvitedMemberService(), http.MethodGet, "/api/v1/me/invitations")
	require.True(t, ok, "invited 受限会话必须放行 /me/invitations（当前 403）")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "p2-a11", mustUserID(ctx, t))
}

// A11-1c：受限 invited 会话必须能接受自己的邀请（accept 路由 200 的入口）。
func TestP2R2A11RestrictedSessionCanAcceptInvitation(t *testing.T) {
	user := &types.User{ID: "p2-a11", TenantID: 10024, IsActive: true}
	for _, path := range []string{
		"/api/v1/me/invitations/12/accept",
		"/api/v1/me/invitations/accept-by-token",
	} {
		ok, status, ctx := p2R2Authenticate(
			t, user, p2R2InvitedMemberService(), http.MethodPost, path)
		require.True(t, ok, "invited 受限会话必须放行 %s（当前 403）", path)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, "p2-a11", mustUserID(ctx, t))
	}
}

// A11-2 守卫：受限 token 访问数据路由仍必须被拒绝（403 / TENANT_REQUIRED），
// 不能因为放开 identity 路由而顺带放开业务数据。
func TestP2R2A11RestrictedSessionStillRejectedOnDataRoutes(t *testing.T) {
	user := &types.User{ID: "p2-a11", TenantID: 10024, IsActive: true}
	for _, path := range []string{
		"/api/v1/knowledge-bases",
		"/api/v1/agents",
	} {
		ok, status, _ := p2R2Authenticate(
			t, user, p2R2InvitedMemberService(), http.MethodGet, path)
		require.False(t, ok, "受限会话不得放行数据路由 %s", path)
		require.Contains(t, []int{http.StatusForbidden, http.StatusConflict}, status,
			"受限会话访问 %s 必须是 403 或 TENANT_REQUIRED(409)", path)
	}
}

// A11-2 守卫：tenantless（home=0）会话访问数据路由仍是 TENANT_REQUIRED，
// identity 路由仍然放行；确保修复没有破坏既有 tenantless 语义。
func TestP2R2A11TenantlessSessionKeepsExistingSplit(t *testing.T) {
	user := &types.User{ID: "p2-no-home", TenantID: 0, IsActive: true}
	svc := newFakeMemberService()

	ok, status, _ := p2R2Authenticate(t, user, svc, http.MethodGet, "/api/v1/knowledge-bases")
	require.False(t, ok)
	require.Equal(t, http.StatusConflict, status, "tenantless 数据路由应返回 TENANT_REQUIRED")
	// 带 code 字段更准确地证明是 tenant-required，而非普通 403。
	require.NotEqual(t, http.StatusForbidden, status)

	ok, status, ctx := p2R2Authenticate(t, user, svc, http.MethodGet, "/api/v1/auth/me")
	require.True(t, ok, "tenantless 会话的 /auth/me 必须放行")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "p2-no-home", mustUserID(ctx, t))
}

// A11-2 守卫：已有 active 成员行的普通用户，identity 路由仍应拿到完整
// 空间会话（tenant + role），不能被「放开 identity 路由」误降级成
// tenantless（否则 /auth/me 会丢 active tenant，前端落地空间回归）。
func TestP2R2A11ActiveMemberKeepsFullSessionOnIdentityRoute(t *testing.T) {
	user := &types.User{ID: "p2-active", TenantID: 10024, IsActive: true}
	svc := newFakeMemberService()
	svc.seedActive("p2-active", 10024, types.TenantRoleViewer)

	ok, status, ctx := p2R2Authenticate(t, user, svc, http.MethodGet, "/api/v1/auth/me")
	require.True(t, ok)
	require.Equal(t, http.StatusOK, status)
	tenantID, hasTenant := types.TenantIDFromContext(ctx)
	require.True(t, hasTenant, "active 成员的 /auth/me 必须保留有效空间")
	require.Equal(t, uint64(10024), tenantID)
	require.Equal(t, types.TenantRoleViewer, types.TenantRoleFromContext(ctx))

	ok, status, _ = p2R2Authenticate(t, user, svc, http.MethodGet, "/api/v1/knowledge-bases")
	require.True(t, ok, "active 成员的数据路由必须放行")
	require.Equal(t, http.StatusOK, status)
}

func mustUserID(ctx context.Context, t *testing.T) string {
	t.Helper()
	uid, ok := types.UserIDFromContext(ctx)
	require.True(t, ok, "会话必须带 user id")
	return uid
}

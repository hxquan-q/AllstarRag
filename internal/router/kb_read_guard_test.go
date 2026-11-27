package router

// REVIEW-FIX M5：下载路由补的同租户 KB 读校验。
// 写守卫对同租户非管理员会给 Editor，下载原文件仍是读操作，必须按 ACL 复核；
// 跨租户共享已由前置 ResolveKB 授权，这里只处理同租户，避免误杀合法共享。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type kbReadGuardStubACL struct {
	effective types.EffectiveAccess
	err       error
}

func (s kbReadGuardStubACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	return s.effective, s.err
}

func runKBReadGuard(
	t *testing.T,
	caller types.Caller,
	kb *types.KnowledgeBase,
	acl access.KBReadACL,
) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), caller)
		if acl != nil {
			ctx = access.WithKBReadACL(ctx, acl)
		}
		c.Request = c.Request.WithContext(ctx)
		if kb != nil {
			c.Set(middleware.KBAccessContextKey, &middleware.KBAccess{
				KnowledgeBase:     kb,
				Caller:            caller,
				EffectiveTenantID: kb.TenantID,
				Permission:        types.OrgRoleViewer,
			})
		}
		c.Next()
	})
	engine.GET("/download", RequireSameTenantKBRead(), func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/download", nil)
	engine.ServeHTTP(w, req)
	return w.Code
}

// TestRequireSameTenantKBReadRejectsUnauthorizedViewer 覆盖 M5：
// 同租户未授权的 viewer/contributor 下载一律 403（不能靠写守卫的 Editor 旁路）。
func TestRequireSameTenantKBReadRejectsUnauthorizedViewer(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 10024}
	denyAll := kbReadGuardStubACL{effective: types.EffectiveAccess{}}

	for _, role := range []types.TenantRole{types.TenantRoleViewer, types.TenantRoleContributor} {
		code := runKBReadGuard(t, types.Caller{
			TenantID: 10024,
			UserID:   string(role) + "-1",
			Role:     role,
		}, kb, denyAll)
		require.Equal(t, http.StatusForbidden, code, "role=%s 未授权下载必须 403", role)
	}
}

// TestRequireSameTenantKBReadAllowsAuthorizedViewer 是对照组：
// 有效集合内包含该 KB 时放行。
func TestRequireSameTenantKBReadAllowsAuthorizedViewer(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 10024}
	allow := kbReadGuardStubACL{effective: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-1": {}},
	}}

	code := runKBReadGuard(t, types.Caller{
		TenantID: 10024,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	}, kb, allow)
	require.Equal(t, http.StatusOK, code)
}

// TestRequireSameTenantKBReadResolverErrorIs503 覆盖 AC-29：
// 解析器故障必须 503 拒绝（与同链 KB 守卫状态码统一，F7），不能降级放行。
func TestRequireSameTenantKBReadResolverErrorIs503(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 10024}
	broken := kbReadGuardStubACL{err: errors.New("permission store down")}

	code := runKBReadGuard(t, types.Caller{
		TenantID: 10024,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	}, kb, broken)
	require.Equal(t, http.StatusServiceUnavailable, code)
}

// TestRequireSameTenantKBReadSkipsCrossTenantShare 覆盖 M5 的防误杀：
// 前置守卫已解析出跨租户共享 KB，这里不再按同租户 ACL 拒绝。
func TestRequireSameTenantKBReadSkipsCrossTenantShare(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-shared", TenantID: 8}

	code := runKBReadGuard(t, types.Caller{
		TenantID: 10024,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	}, kb, nil)
	require.Equal(t, http.StatusOK, code, "跨租户显式共享不得被同租户读校验误杀")
}

// TestRequireSameTenantKBReadMissingGrantIs500 覆盖接线缺失：
// 没有 KBAccess grant 时不能猜测 KB，必须 fail-closed。
func TestRequireSameTenantKBReadMissingGrantIs500(t *testing.T) {
	code := runKBReadGuard(t, types.Caller{
		TenantID: 10024,
		UserID:   "viewer-1",
		Role:     types.TenantRoleViewer,
	}, nil, nil)
	require.Equal(t, http.StatusInternalServerError, code)
}

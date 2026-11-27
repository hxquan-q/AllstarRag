package router

// CP3 修复红阶段 F7（D51）：下载读校验在 ACL 解析器缺失/故障时返回 503，
// 与同链既有 KB 守卫统一；明确拒绝仍返回 403。
// 基线：解析器缺失/故障走 AppError 500。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type cp3F7ACL struct {
	allowedKB string
	err       error
}

func (a cp3F7ACL) EffectiveAccess(
	_ context.Context, _ types.Caller,
) (types.EffectiveAccess, error) {
	if a.err != nil {
		return types.EffectiveAccess{}, a.err
	}
	return types.EffectiveAccess{KBIDs: map[string]struct{}{a.allowedKB: {}}}, nil
}

func cp3F7DownloadEngine(acl access.KBReadACL, kbID string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	caller := types.Caller{TenantID: 10024, UserID: "u-1", Role: types.TenantRoleContributor}
	kb := &types.KnowledgeBase{ID: kbID, TenantID: 10024}

	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), caller)
		c.Request = c.Request.WithContext(ctx)
		c.Set(middleware.KBAccessContextKey, &middleware.KBAccess{
			KnowledgeBase:     kb,
			Caller:            caller,
			EffectiveTenantID: kb.TenantID,
			Permission:        types.OrgRoleViewer,
		})
		c.Next()
	})
	engine.Use(middleware.KBReadACL(acl))
	engine.GET("/download", RequireSameTenantKBRead(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return engine
}

func cp3F7Status(engine *gin.Engine) int {
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/download", nil))
	return w.Code
}

func TestCP3F7DownloadResolverFailuresMapTo503(t *testing.T) {
	t.Run("missing_resolver", func(t *testing.T) {
		require.Equal(t, http.StatusServiceUnavailable,
			cp3F7Status(cp3F7DownloadEngine(nil, "kb-1")))
	})
	t.Run("resolver_error", func(t *testing.T) {
		acl := cp3F7ACL{err: context.DeadlineExceeded}
		require.Equal(t, http.StatusServiceUnavailable,
			cp3F7Status(cp3F7DownloadEngine(acl, "kb-1")))
	})
}

func TestCP3F7DownloadDeniedStill403(t *testing.T) {
	acl := cp3F7ACL{allowedKB: "kb-other"}
	require.Equal(t, http.StatusForbidden,
		cp3F7Status(cp3F7DownloadEngine(acl, "kb-1")))
}

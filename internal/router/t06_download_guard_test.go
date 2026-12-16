package router

// T06：下载原文件的越权直调矩阵。直接使用生产中间件链
// （rbacGuards.Contributor -> RequireSameTenantKBRead），只替换 ACL 解析器，
// 覆盖 REVIEW 指定补验的两项：
//   - contributor × 未授权 KB × download -> 403
//   - RBAC 关闭 × viewer × download      -> 仍由 ACL 拒绝（不得靠 RBAC 守卫）
// 另加 admin/owner/系统管理员放行与解析器缺失时 fail-closed（连管理员也 500）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const t06DownloadTenant = uint64(10024)

// t06RoleACL 与生产 PermissionGroupService.EffectiveAccess 的判定顺序一致：
// 系统管理员 / admin / owner 全部放行，其余按显式集合。
type t06RoleACL struct {
	allowedKB string
}

func (a t06RoleACL) EffectiveAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	if types.IsSystemAdminFromContext(ctx) || caller.Role.HasPermission(types.TenantRoleAdmin) {
		return types.EffectiveAccess{AllowAll: true}, nil
	}
	return types.EffectiveAccess{KBIDs: map[string]struct{}{a.allowedKB: {}}}, nil
}

func t06DownloadEngine(
	t *testing.T, role types.TenantRole, systemAdmin, rbacEnabled bool, acl access.KBReadACL,
) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	enabled := rbacEnabled
	guards := &rbacGuards{cfg: &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enabled}}}
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: t06DownloadTenant}
	caller := types.Caller{TenantID: t06DownloadTenant, UserID: "u-1", Role: role}

	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), caller)
		if systemAdmin {
			ctx = context.WithValue(ctx, types.SystemAdminContextKey, true)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Set(middleware.KBAccessContextKey, &middleware.KBAccess{
			KnowledgeBase:     kb,
			Caller:            caller,
			EffectiveTenantID: kb.TenantID,
			Permission:        types.OrgRoleViewer,
		})
		c.Next()
	})
	// 与生产一致：认证之后挂解析器。
	engine.Use(middleware.KBReadACL(acl))
	engine.GET("/download", guards.Contributor(), RequireSameTenantKBRead(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return engine
}

func t06DownloadStatus(t *testing.T, engine *gin.Engine) int {
	t.Helper()
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/download", nil))
	return w.Code
}

func TestT06DownloadDirectCallMatrix(t *testing.T) {
	allow := t06RoleACL{allowedKB: "kb-1"}
	deny := t06RoleACL{allowedKB: "kb-other"}

	cases := []struct {
		name        string
		role        types.TenantRole
		systemAdmin bool
		rbacEnabled bool
		acl         access.KBReadACL
		want        int
	}{
		// RBAC 开启：viewer 被角色守卫拦下。
		{"viewer-rbac-on", types.TenantRoleViewer, false, true, deny, http.StatusForbidden},
		// RBAC 关闭：守卫放行，未授权 viewer 仍必须被 ACL 拒绝。
		{"viewer-rbac-off-unauthorized", types.TenantRoleViewer, false, false, deny, http.StatusForbidden},
		{"viewer-rbac-off-authorized", types.TenantRoleViewer, false, false, allow, http.StatusOK},
		// contributor 通过角色守卫，但未授权 KB 必须被读 ACL 拒绝。
		{"contributor-unauthorized", types.TenantRoleContributor, false, true, deny, http.StatusForbidden},
		{"contributor-authorized", types.TenantRoleContributor, false, true, allow, http.StatusOK},
		// admin / owner / 系统管理员可读全部。
		{"admin", types.TenantRoleAdmin, false, true, deny, http.StatusOK},
		{"owner", types.TenantRoleOwner, false, true, deny, http.StatusOK},
		{"sysadmin", types.TenantRoleAdmin, true, true, deny, http.StatusOK},
		{"sysadmin-rbac-off", types.TenantRoleAdmin, true, false, deny, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := t06DownloadEngine(t, tc.role, tc.systemAdmin, tc.rbacEnabled, tc.acl)
			require.Equal(t, tc.want, t06DownloadStatus(t, engine))
		})
	}
}

// TestT06DownloadFailsClosedWithoutResolver 覆盖 AC-29：
// 解析器缺失时下载必须 503（F7 与同链 KB 守卫统一），连 admin/系统管理员也不例外。
func TestT06DownloadFailsClosedWithoutResolver(t *testing.T) {
	for _, tc := range []struct {
		name        string
		role        types.TenantRole
		systemAdmin bool
	}{
		{"admin", types.TenantRoleAdmin, false},
		{"sysadmin", types.TenantRoleAdmin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := t06DownloadEngine(t, tc.role, tc.systemAdmin, true, nil)
			require.Equal(t, http.StatusServiceUnavailable, t06DownloadStatus(t, engine))
		})
	}
}

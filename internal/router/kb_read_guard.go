package router

import (
	"github.com/Tencent/WeKnora/internal/application/access"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// RequireSameTenantKBRead 在写/下载守卫之后补一次同租户 KB 读判定。
// 下载原文件本身是读操作；写守卫对同租户非管理员直接授予 Editor，
// 会绕过知识库 ACL（contributor 或关闭 RBAC 的部署形成旁路）。
//
// 跨租户共享（显式 KB share / 共享 agent）已由 ResolveKB 授权，
// 这里不重复判定，避免误杀合法共享。解析器缺失或故障返回 503
// （与同链 KB 守卫一致），明确拒绝返回 403，绝不放行（AC-29）。
func RequireSameTenantKBRead() gin.HandlerFunc {
	return func(c *gin.Context) {
		grant, ok := middleware.KBAccessFromContext(c)
		// grant.KnowledgeBase == nil 属必要防御：守卫会把 KB 指针立即解引用，
		// 接线异常时统一转 500，避免 panic 打穿整个下载路由。
		if !ok || grant.KnowledgeBase == nil {
			_ = c.Error(apperrors.NewInternalServerError("kb access grant unavailable"))
			c.Abort()
			return
		}
		caller := types.CallerFromContext(c.Request.Context())
		kb := grant.KnowledgeBase
		if caller.TenantID != kb.TenantID {
			c.Next()
			return
		}
		allowed, err := access.CheckKBRead(c.Request.Context(), kb.ID, kb.TenantID)
		if err != nil {
			_ = c.Error(apperrors.NewServiceUnavailableError(
				"failed to verify knowledge base read access"))
			c.Abort()
			return
		}
		if !allowed {
			_ = c.Error(apperrors.NewForbiddenError("Permission denied to read this knowledge base"))
			c.Abort()
			return
		}
		c.Next()
	}
}

package router

import (
	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/handler"
)

// RegisterPermissionGroupRoutes 注册权限组管理端接口（T05）。
//
// 全部挂在 /api/v1/system/admin/permission-groups，组级 SystemAdmin 守卫；
// handler 内还会再校验一次系统管理员身份。租户来自当前请求上下文
// （JWT / X-Tenant-ID），group 归属校验在服务层完成。
func RegisterPermissionGroupRoutes(
	r *gin.RouterGroup,
	h *handler.PermissionGroupHandler,
	g *rbacGuards,
) {
	adminRoutes := r.Group("/system/admin/permission-groups", g.SystemAdmin())
	{
		adminRoutes.GET("", h.ListGroups)
		adminRoutes.POST("", h.CreateGroup)
		adminRoutes.GET("/user-grants", h.GetUserGrants)
		adminRoutes.PUT("/user-grants", h.ReplaceUserGrants)
		adminRoutes.GET("/:id", h.GetGroup)
		adminRoutes.PATCH("/:id", h.RenameGroup)
		adminRoutes.DELETE("/:id", h.DeleteGroup)
		adminRoutes.PUT("/:id/members", h.ReplaceMembers)
		adminRoutes.PUT("/:id/agents", h.ReplaceAgents)
		adminRoutes.PUT("/:id/knowledge-bases", h.ReplaceKnowledgeBases)
	}
}

package handler

import (
	"net/http"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// requireSystemAdmin 在 handler 内再校验一次系统管理员身份。
// 路由守卫是第一道门；handler 二次校验避免只依赖单层中间件。
func requireSystemAdmin(c *gin.Context) bool {
	if types.IsSystemAdminFromContext(c.Request.Context()) {
		return true
	}
	c.JSON(http.StatusForbidden, gin.H{"error": "需要系统管理员权限"})
	return false
}

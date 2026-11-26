package middleware

import (
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/gin-gonic/gin"
)

// KBReadACL 把知识库读权限解析器挂到每个 HTTP 请求的 context。
// 必须在认证中间件之后注册，才能让同一请求的列表/详情/检索共享
// 一次解析结果（02-plan §4 请求内记忆化）。
// acl 为 nil 时不注入，读路径会 fail-closed，绝不默认放行。
func KBReadACL(acl access.KBReadACL) gin.HandlerFunc {
	return func(c *gin.Context) {
		if acl != nil {
			c.Request = c.Request.WithContext(
				access.WithKBReadACL(c.Request.Context(), acl),
			)
		}
		c.Next()
	}
}

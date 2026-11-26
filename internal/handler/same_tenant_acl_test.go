package handler

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// sameTenantAllowHandlerACL 只放行同租户读，等价于生产里 T03 的
// middleware.KBReadACL 给同租户隐式 Viewer 放行的那条路径。
//
// ResolveKB 在 kb.TenantID != caller.TenantID 时先走 share 分支、不读该解析器；
// CheckAgentRead 在 caller.TenantID != ownerTenantID 时先于解析器返回 false；
// 因此它物理上无法放行跨租户读取。仅供与本票 ACL 语义无关的既有 handler
// 用例补上「请求携带解析器」这一生产前置，不改变这些用例原有的
// 同租户放行 / 跨租户拒绝 / share / grant 断言。
type sameTenantAllowHandlerACL struct{}

func (sameTenantAllowHandlerACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{AllowAll: true}, nil
}

// withSameTenantAllowACL 把测试解析器挂到 gin 请求的 context，等价于生产
// middleware.KBReadACL 的行为；测试 router 只 Set gin key 时补这一步即可。
func withSameTenantAllowACL(c *gin.Context) {
	c.Request = c.Request.WithContext(
		access.WithKBReadACL(c.Request.Context(), sameTenantAllowHandlerACL{}))
}

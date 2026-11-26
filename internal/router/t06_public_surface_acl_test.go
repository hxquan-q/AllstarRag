package router

// T06：公共面（embed / MCP）ACL 接线的源码守卫。
// 这两个面注册在全局 Auth/KBReadACL 之前，gin 不会回溯挂载后注册的中间件，
// 必须各自在鉴权之后显式挂 KBReadACL。动态用例：
//   - MCP：TestT06MCPKnowledgeToolAppliesACL
//   - embed：handler 为具体类型且依赖较重，这里用源码顺序断言防回归。

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestT06PublicSurfaceMountsACLAfterAuth(t *testing.T) {
	embedSrc, err := os.ReadFile("routes_agent.go")
	require.NoError(t, err)
	embed := string(embedSrc)
	authIdx := strings.Index(embed, "middleware.EmbedAuth(")
	aclIdx := strings.Index(embed, "middleware.KBReadACL(acl)")
	require.GreaterOrEqual(t, authIdx, 0, "embed 路由必须仍使用 EmbedAuth")
	require.GreaterOrEqual(t, aclIdx, 0, "embed 路由必须显式挂 KBReadACL")
	require.Greater(t, aclIdx, authIdx, "KBReadACL 必须在 EmbedAuth 之后挂载")

	mcpSrc, err := os.ReadFile("routes_mcp_endpoint.go")
	require.NoError(t, err)
	mcp := string(mcpSrc)
	require.Contains(t, mcp, "kbACL := middleware.KBReadACL(acl)")
	require.Contains(t, mcp, "auth, kbACL, h",
		"MCP 路由链必须是 鉴权 -> KBReadACL -> handler")

	routerSrc, err := os.ReadFile("router.go")
	require.NoError(t, err)
	router := string(routerSrc)
	require.Contains(t, router, "r.Use(middleware.KBReadACL(params.KBReadACL))",
		"全局 KBReadACL 必须无条件挂载（不读 single_tenant 开关）")
	require.GreaterOrEqual(t, strings.Count(router, "params.KBReadACL"), 3,
		"embed、MCP、全局三处都必须传同一 ACL 解析器")
}

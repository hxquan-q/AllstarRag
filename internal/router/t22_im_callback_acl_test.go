package router

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：IM 回调注册在全局 Auth/KBReadACL 之前（gin 不会给先注册的路由
// 回填后注册的中间件），因此必须在该注册点显式注入解析器，否则 IM 读路径
// 只能 fail-closed（AC-29/T22-4）。能力 URL（serveResourceGrants）维持 T21
// 判定：不属 KB 读路径，不得新增 ACL 绕过入口。

func t22Read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)
	return string(b)
}

// TestT22IMCallbackRegisteredBeforeGlobalACL 记录现状：IM 回调先于全局认证/ACL
// 注册，因此不能依赖全局中间件（基线守卫）。
func TestT22IMCallbackRegisteredBeforeGlobalACL(t *testing.T) {
	src := t22Read(t, "router.go")
	imIdx := strings.Index(src, "RegisterIMRoutes(")
	authIdx := strings.Index(src, "middleware.Auth(")
	aclIdx := strings.Index(src, "middleware.KBReadACL(params.KBReadACL)")
	require.GreaterOrEqual(t, imIdx, 0)
	require.GreaterOrEqual(t, authIdx, 0)
	require.GreaterOrEqual(t, aclIdx, 0)
	assert.Less(t, imIdx, authIdx, "IM 回调必须注册在全局 Auth 之前")
	assert.Less(t, imIdx, aclIdx, "IM 回调必须注册在全局 KBReadACL 之前")
}

// TestT22IMCallbackWiresKBReadACL 覆盖 T22-4/AC-29：IM 回调链路必须有
// 独立的 ACL 注入（路由/处理器/IM 服务任一位置），否则 IM 检索与文件链路
// 无法按机器主体取有效集合（预期红）。
func TestT22IMCallbackWiresKBReadACL(t *testing.T) {
	routerSrc := t22Read(t, "router.go")
	routesSrc := t22Read(t, "routes_agent.go")
	handlerSrc := t22Read(t, "../handler/im.go")
	serviceSrc := t22Read(t, "../im/service.go")

	imCall := t22CallText(routerSrc, "RegisterIMRoutes(")
	imDef := t22CallText(routesSrc, "func RegisterIMRoutes(")

	ok := strings.Contains(imCall, "KBReadACL") ||
		strings.Contains(imDef, "KBReadACL") ||
		strings.Contains(imDef, "WithKBReadACL") ||
		strings.Contains(handlerSrc, "WithKBReadACL") ||
		strings.Contains(serviceSrc, "WithKBReadACL")
	assert.True(t, ok,
		"IM 回调链路必须显式注入 KBReadACL（注册函数/IMCallback/IM service 任一位置）；"+
			"当前三处均无注入，IM 读路径只能 fail-closed")
}

// t22CallText 截取以 marker 开头的一段源码（到匹配的右括号所在行尾），
// 用于检查调用参数而不受整文件其他内容干扰。
func t22CallText(src, marker string) string {
	idx := strings.Index(src, marker)
	if idx < 0 {
		return ""
	}
	depth := 0
	for i := idx; i < len(src); i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				end := strings.IndexByte(src[i:], '\n')
				if end < 0 {
					return src[idx:]
				}
				return src[idx : i+end]
			}
		}
	}
	return src[idx:]
}

// TestT22CapabilityURLPathHasNoKBACLBypass 覆盖 T22-7：
// /r/:token 能力 URL 不接 KB ACL（T21 判定不属 KB 读路径），因此注入点必须
// 在签发前的授权链路里，且 IM/MCP 出站资源必须先 ResolveKB 再 ResolveKBFile。
func TestT22CapabilityURLPathHasNoKBACLBypass(t *testing.T) {
	routerSrc := t22Read(t, "router.go")
	call := t22CallText(routerSrc, "serveResourceGrants(")
	require.NotEmpty(t, call)
	assert.NotContains(t, call, "KBReadACL",
		"能力 URL 注册不得把 KBReadACL 当作绕过入口（T21 判定维持）")

	for _, path := range []string{"../im/resource_access.go", "../mcpserver/scope.go"} {
		src := t22Read(t, path)
		resolveKB := strings.Index(src, "access.ResolveKB(")
		require.GreaterOrEqual(t, resolveKB, 0, "%s 必须先 ResolveKB", path)
	}
	imSrc := t22Read(t, "../im/resource_access.go")
	assert.Less(t,
		strings.Index(imSrc, "access.ResolveKB("),
		strings.Index(imSrc, "access.ResolveKBFile("),
		"IM 出站资源必须先授权 KB 再取文件")
}

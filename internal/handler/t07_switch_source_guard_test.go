package handler

// P2 T07 票级验收（T07-5）：外壳开关只允许 application/service 的
// single_tenant.go 读取 config 结构；handler/router/container 只消费接口。
// 本文件为 T07 新增独立守卫，不放宽、不修改 t21_d41_source_guard_test.go。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// t07CollectSwitchReads 用 AST（忽略注释）找直接读 single_tenant 配置的代码。
func t07CollectSwitchReads(t *testing.T, dir string, skip map[string]bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	var hits []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") ||
			strings.HasSuffix(name, "_test.go") || skip[name] {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		require.NoError(t, err, "解析 %s 失败", path)
		ast.Inspect(file, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok && ident.Name == "SingleTenantConfig" {
				hits = append(hits, path+": ident SingleTenantConfig")
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SingleTenant" {
				hits = append(hits, path+": selector .SingleTenant")
			}
			return true
		})
	}
	return hits
}

func TestT07SwitchReadsOnlyInService(t *testing.T) {
	for _, dir := range []string{".", "../router", "../container"} {
		require.Empty(t, t07CollectSwitchReads(t, dir, nil),
			"%s 不得直接读 single_tenant 配置，只能通过注入的接口（T07-5）", dir)
	}
	// application/service 仅允许 single_tenant.go 这个唯一入口。
	require.Empty(t, t07CollectSwitchReads(t, "../application/service",
		map[string]bool{"single_tenant.go": true}),
		"外壳服务之外不得直接读 single_tenant 配置（T07-5）")
}

// t07CallNames 收集文件里所有 selector 风格的方法调用名。
func t07CallNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	require.NoError(t, err, "解析 %s 失败", path)

	calls := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				calls[sel.Sel.Name] = true
			}
		}
		return true
	})
	return calls
}

func TestT07HandlerConsumesSwitchThroughWrapper(t *testing.T) {
	// auth.go 只做字段与接线，不得直接判断开关。
	require.False(t, t07CallNames(t, "auth.go")["IsEnabled"],
		"auth.go 不得直接调用 IsEnabled()（T07-5）")

	// 能力投影必须经本包包装方法消费，包装方法再委托注入的服务。
	caps := t07CallNames(t, "capabilities.go")
	require.True(t, caps["singleTenantEnabled"],
		"capabilities.go 必须经 singleTenantEnabled() 包装读取开关（T07-5）")
	require.True(t, caps["IsEnabled"],
		"singleTenantEnabled 必须委托注入服务的 IsEnabled()")
}

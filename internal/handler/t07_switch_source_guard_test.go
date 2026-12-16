package handler

// P2 T07 票级验收（T07-5）：外壳开关只允许 application/service 的
// single_tenant.go 读取 config 结构；handler/router/container 只消费接口。
// 本文件为 T07 新增独立守卫，不放宽、不修改 t21_d41_source_guard_test.go。
//
// P2 守卫收窄（2026-11-29）：删除「auth.go 不得调用 IsEnabled」断言。
// T08 要在 auth.go 合法消费注入的外壳服务做注册/登录/切换拦截，该断言本就
// 比 T07-5 原意严（T07-5 禁的是直接读 config 结构，不是消费注入接口）。
// 保留：handler/router/container/service（除 single_tenant.go）不得直接读
// SingleTenantConfig / .SingleTenant 的 AST 守卫，以及能力投影经包装消费断言。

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

// t07ScanSwitchReadsSource 用 AST（忽略注释）在给定源码里找直接读
// single_tenant 配置的代码。纯函数形式便于植入违规自测。
func t07ScanSwitchReadsSource(t *testing.T, path, src string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	require.NoError(t, err, "解析 %s 失败", path)

	var hits []string
	ast.Inspect(file, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == "SingleTenantConfig" {
			hits = append(hits, path+": ident SingleTenantConfig")
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SingleTenant" {
			hits = append(hits, path+": selector .SingleTenant")
		}
		return true
	})
	return hits
}

// t07CollectSwitchReads 遍历目录里的非测试 Go 文件，收集直接读配置的命中。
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
		content, err := os.ReadFile(path)
		require.NoError(t, err, "读取 %s 失败", path)
		hits = append(hits, t07ScanSwitchReadsSource(t, path, string(content))...)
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
	// auth.go 允许消费注入的外壳接口（T08），这里不再断言它不调用 IsEnabled；
	// 「不得直接读 config 结构」由 TestT07SwitchReadsOnlyInService 覆盖。
	caps := t07CallNames(t, "capabilities.go")
	require.True(t, caps["singleTenantEnabled"],
		"capabilities.go 必须经 singleTenantEnabled() 包装读取开关（T07-5）")
	require.True(t, caps["IsEnabled"],
		"singleTenantEnabled 必须委托注入服务的 IsEnabled()")
}

// TestT07SwitchReadDetectorCatchesDirectConfig 是 AST 守卫的自测：
// 合成源码里直接选择 config 结构必须被抓到，而消费注入接口不得误报。
func TestT07SwitchReadDetectorCatchesDirectConfig(t *testing.T) {
	t.Run("直接读config被抓到", func(t *testing.T) {
		src := `package handler

import "github.com/Tencent/WeKnora/internal/config"

func build(cfg *config.Config) bool {
	return cfg.SingleTenant != nil
}
`
		require.NotEmpty(t, t07ScanSwitchReadsSource(t, "synthetic_handler.go", src),
			"直接选择 cfg.SingleTenant 必须被抓到")
	})

	t.Run("SingleTenantConfig标识符被抓到", func(t *testing.T) {
		src := `package handler

import "github.com/Tencent/WeKnora/internal/config"

func build(c config.SingleTenantConfig) bool {
	return true
}
`
		require.NotEmpty(t, t07ScanSwitchReadsSource(t, "synthetic_handler.go", src),
			"直接引用 SingleTenantConfig 必须被抓到")
	})

	t.Run("消费注入接口不误报", func(t *testing.T) {
		// T08 的合法用法：通过注入接口读开关，而不是直接读 config。
		src := `package handler

func (h *AuthHandler) Login() bool {
	return h.singleTenant.IsEnabled()
}
`
		require.Empty(t, t07ScanSwitchReadsSource(t, "synthetic_handler.go", src),
			"消费注入接口不得误报")
	})
}

package handler

// T21 红阶段：D41 —— 新增的 agent/files/embed/prompt 校验只依赖注入的
// KBReadACL，不得读取 single_tenant.enabled 外壳开关，也不得有 IsEnabled() 分支。
//
// P2 收窄（2026-11-29）：原先对 auth.go / auth_register_by_invite.go 整文件做
// 字面串扫描，逼得 T07 把类型/方法改名（singleTenantSwitch / WithTenantShell），
// 属「代码适应测试守卫」反模式；T08 又要在 auth.go 合法消费注入的外壳服务做
// 注册/登录/切换拦截。因此这两个文件改为「只检查 ACL 相关函数体」：
// 真正做当前租户 agent 绑定过滤的函数（filterActiveTenantBoundAgents、
// boundAgentFilterContext 及其同文件调用链 helper）仍禁止读开关；
// 登录/注册/切换等普通函数可以合法使用注入的外壳接口。
//
// 注意：上面两个 ACL 函数实际定义在 preferences_agent_binding.go，因此该文件
// 一并按函数体检查。其余 6 个文件本身就是 ACL / 使用路径，保持整文件严格扫描。
//
// D41 的行为面仍由以下用例兜底，本守卫只防「ACL 代码读开关」：
//   - internal/application/service/t06_acl_matrix_test.go（关开关 ACL 恒生效）
//   - internal/container/t06_acl_wiring_test.go（接线与开关解耦）
//   - internal/handler/preferences_agent_binding_acl_test.go（绑定过滤走 ACL）

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// t21StrictFiles 是「整文件严格扫描」的文件：它们本身就是 ACL / 使用路径，
// 任何位置出现外壳开关引用都视为违规，口径与收窄前完全一致（不因 P2 放宽）。
var t21StrictFiles = []string{
	"session/qa.go",
	"custom_agent.go",
	"../router/files.go",
	"../application/service/embed_channel.go",
	"../application/service/agent_service.go",
	"../application/service/custom_agent.go",
}

// t21StrictTokens 是整文件扫描禁用的字面串（与原 T21 守卫一致）。
var t21StrictTokens = []string{"single_tenant", "SingleTenant", "IsEnabled()"}

// t21ACLFuncSeeds 是必须保持「ACL 代码不读外壳开关」的函数。
// filterActiveTenantBoundAgents / boundAgentFilterContext 是 D41 点名的核心；
// 其余是同文件内被它们调用的 helper，按调用链自动纳入。
var t21ACLFuncSeeds = map[string]bool{
	"filterActiveTenantBoundAgents": true,
	"boundAgentFilterContext":       true,
	"sanitizeBoundAgentIDs":         true,
	"filterBoundAgentPreferences":   true,
	"filterBoundAgentIDs":           true,
	"boundAgentFilterDeps":          true,
	"validateBoundAgentIDs":         true,
}

// t21FuncBodyFiles 是按 ACL 函数体检查的文件。auth.go / auth_register_by_invite.go
// 目前没有 ACL 函数定义，只有对过滤函数的调用点；未来若把 ACL helper 放进这两个
// 文件，函数体检查会立即覆盖。
var t21FuncBodyFiles = []string{
	"auth.go",
	"auth_register_by_invite.go",
	"preferences_agent_binding.go",
}

// t21IsForbiddenName 判断标识符是否是外壳开关或其等价写法。
func t21IsForbiddenName(name string) bool {
	return name == "single_tenant" || name == "singleTenant" ||
		strings.Contains(name, "SingleTenant")
}

// t21ScanFuncBodies 解析源码，只扫描 seeds 及其同文件调用链 helper 的函数体，
// 返回违规描述列表（空表示通过）。
func t21ScanFuncBodies(t *testing.T, path, src string, seeds map[string]bool) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	require.NoError(t, err, "解析 %s 失败", path)

	decls := make(map[string]*ast.FuncDecl)
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			decls[fn.Name.Name] = fn
		}
	}

	// 从 seeds 出发，沿同文件函数调用闭包扩展，确保 helper 也被纳入。
	included := make(map[string]bool, len(seeds))
	queue := make([]string, 0, len(seeds))
	for name := range seeds {
		if _, ok := decls[name]; ok && !included[name] {
			included[name] = true
			queue = append(queue, name)
		}
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		ast.Inspect(decls[name].Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var callee string
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				callee = fun.Name
			case *ast.SelectorExpr:
				callee = fun.Sel.Name
			}
			if callee == "" {
				return true
			}
			if _, ok := decls[callee]; ok && !included[callee] {
				included[callee] = true
				queue = append(queue, callee)
			}
			return true
		})
	}

	var hits []string
	for name := range included {
		fn := decls[name]
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Ident:
				if t21IsForbiddenName(node.Name) {
					hits = append(hits, path+": 函数 "+name+" 内出现标识符 "+node.Name)
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "IsEnabled" || t21IsForbiddenName(node.Sel.Name) {
					hits = append(hits, path+": 函数 "+name+" 内选择 "+node.Sel.Name)
				}
			case *ast.BasicLit:
				if node.Kind == token.STRING &&
					(strings.Contains(node.Value, "single_tenant") ||
						strings.Contains(node.Value, "SingleTenant")) {
					hits = append(hits, path+": 函数 "+name+" 内出现开关字面串 "+node.Value)
				}
			}
			return true
		})
	}
	return hits
}

func TestT21ACLPathsDoNotReadSingleTenantSwitch(t *testing.T) {
	t.Run("整文件严格扫描", func(t *testing.T) {
		for _, path := range t21StrictFiles {
			content, err := os.ReadFile(path)
			require.NoError(t, err, "读取 %s 失败", path)
			for _, forbidden := range t21StrictTokens {
				require.NotContains(t, string(content), forbidden,
					"%s 不得引用外壳开关 %q（D41：ACL 恒生效）", path, forbidden)
			}
		}
	})

	t.Run("ACL函数体AST扫描", func(t *testing.T) {
		for _, path := range t21FuncBodyFiles {
			content, err := os.ReadFile(path)
			require.NoError(t, err, "读取 %s 失败", path)
			require.Empty(t, t21ScanFuncBodies(t, path, string(content), t21ACLFuncSeeds),
				"%s 的 ACL 函数体不得引用外壳开关（D41：ACL 恒生效）", path)
		}
	})

	t.Run("点名函数确被覆盖", func(t *testing.T) {
		content, err := os.ReadFile("preferences_agent_binding.go")
		require.NoError(t, err)
		src := string(content)
		// 防止有人把 ACL 函数改名/搬走导致守卫静默空转。
		require.Contains(t, src, "func (h *AuthHandler) filterActiveTenantBoundAgents(")
		require.Contains(t, src, "func boundAgentFilterContext(")
		require.Contains(t, src, "func filterBoundAgentIDs(")
	})
}

func TestT21D41GuardDetectsInjectedViolations(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"IsEnabled选择器", "return h.singleTenant.IsEnabled()"},
		{"SingleTenant选择器", "return h.cfg.SingleTenant"},
		{"SingleTenantConfig标识符", "_ = SingleTenantConfig{}"},
		{"single_tenant字面串", "_ = \"single_tenant\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := "package handler\n\n" +
				"func (h *AuthHandler) filterActiveTenantBoundAgents() bool {\n\t"
			src := header + tc.body + "\n\treturn false\n}\n"
			require.NotEmpty(t, t21ScanFuncBodies(t, "synthetic_auth.go", src, t21ACLFuncSeeds),
				"ACL 函数体植入 %s 必须被抓到", tc.name)
		})
	}

	t.Run("调用链helper", func(t *testing.T) {
		src := `package handler

func (h *AuthHandler) filterActiveTenantBoundAgents() bool {
	return h.sanitizeBoundAgentIDs()
}

func (h *AuthHandler) sanitizeBoundAgentIDs() bool {
	return h.singleTenant.IsEnabled()
}
`
		require.NotEmpty(t, t21ScanFuncBodies(t, "synthetic_auth.go", src, t21ACLFuncSeeds),
			"同文件调用链 helper 读开关必须被抓到")
	})

	t.Run("非ACL函数不误报", func(t *testing.T) {
		// T08 的合法用法：Login 读取注入的外壳开关做拦截。
		src := `package handler

func (h *AuthHandler) Login() bool {
	return h.singleTenant.IsEnabled()
}
`
		require.Empty(t, t21ScanFuncBodies(t, "synthetic_auth.go", src, t21ACLFuncSeeds),
			"非 ACL 函数合法消费外壳开关不得误报")
	})
}

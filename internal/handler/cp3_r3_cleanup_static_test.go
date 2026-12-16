package handler

// CP3 修复第 3 轮红阶段 · R3-L2 / R3-L1（独立复审 N-L2 前身 / N-L1）。
//
// L2 契约（用户 A 组全修点名必做，R2 未完成）：
//   support.go:169/193/210（service 层重复判空）、repo:15-21（过期注释）、
//   interfaces:69-78（过期注释）、share_acl_filter.go:21/25/38/54/58/71、
//   permission_group.go:394（handler 重复判空）、kb_read_guard.go:21、
//   WithAgentReadACL（只剩测试用）。
//   逐项清掉；确属必要防御的，必须在源码里用「必要防御」写明理由，
//   不能只靠笔记或「空 IN()」解释。
//
// N-L1 契约：organization.go:281-286 的 agent 携带 KB ACL 过滤嵌套 4 层，
//   全局约束 ≤3 无豁免；必须抽成小函数（如 carriedKBIDs），并保留行为。

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func cp3R3ReadSource(t *testing.T, path string) string {
	t.Helper()
	src, err := os.ReadFile(path)
	require.NoError(t, err, "读取 %s", path)
	return string(src)
}

// cp3R3RequireRemoved 断言某段代码/注释已被清理。
func cp3R3RequireRemoved(t *testing.T, path, pattern, item string) {
	t.Helper()
	text := cp3R3ReadSource(t, path)
	require.False(t, strings.Contains(text, pattern),
		"%s（%s）必须清理掉：仍有 %q", item, path, pattern)
}

// cp3R3RequireCleanOrJustified 允许保留写法，但必须在同文件用「必要防御」
// 写明保留理由；只有代码没有理由视为未完成清理。
func cp3R3RequireCleanOrJustified(t *testing.T, path, pattern, item string) {
	t.Helper()
	text := cp3R3ReadSource(t, path)
	if !strings.Contains(text, pattern) {
		return
	}
	require.True(t, strings.Contains(text, "必要防御"),
		"%s（%s）需清理 %q，或在本文件用「必要防御」写明保留理由",
		item, path, pattern)
}

// service 层重复判空必须删除：唯一空输入保护留在 repository 层，
// 不得再用「空 IN()」解释服务层重复判断（用户口径）。
func TestCP3R3L2ServiceLayerDuplicateGuardsRemoved(t *testing.T) {
	const path = "../application/service/permission_group_admin_support.go"
	for _, pattern := range []string{
		"if len(userIDs) == 0",
		"if len(customIDs) == 0",
		"if len(kbIDs) == 0",
	} {
		cp3R3RequireRemoved(t, path, pattern, "service 层重复判空")
	}
}

// 过期注释：构造器/接口注释不得再引用已完成的票号与测试装配的历史约定。
func TestCP3R3L2StaleCommentsRewritten(t *testing.T) {
	cp3R3RequireRemoved(t,
		"../application/repository/permission_group_admin.go", "T02",
		"repo 构造器过期注释")
	cp3R3RequireRemoved(t,
		"../types/interfaces/permission_group.go", "T03/T04",
		"interfaces 过期注释")
}

// share_acl_filter.go：空集早退属 service 层重复判断，必须删除；
// 逐项 nil 防御要么删除，要么用「必要防御」写理由。
func TestCP3R3L2ShareACLFilterCleanOrJustified(t *testing.T) {
	const path = "../application/service/share_acl_filter.go"
	cp3R3RequireRemoved(t, path, "len(mine) == 0", "service 层空集重复判断")
	for _, pattern := range []string{
		"item != nil && item.Agent != nil",
		"item != nil && item.KnowledgeBase != nil",
	} {
		cp3R3RequireCleanOrJustified(t, path, pattern, "列表项过度防御")
	}
}

// handler permission_group.go:394：user_id 判空已由 service validateSingleID 完成，
// handler 重复判断必须删除；但「grants 缺省 vs 显式 []」是契约必要防御，必须保留。
func TestCP3R3L2HandlerDuplicateUserIDCheckRemoved(t *testing.T) {
	const sig = "func (h *PermissionGroupHandler) ReplaceUserGrants("
	text := cp3R3ReadSource(t, "permission_group.go")
	start := strings.Index(text, sig)
	require.GreaterOrEqual(t, start, 0, "必须存在 ReplaceUserGrants handler")
	rest := text[start+len(sig):]
	end := strings.Index(rest, "\nfunc ")
	require.GreaterOrEqual(t, end, 0)
	body := rest[:end]

	require.False(t, strings.Contains(body, "strings.TrimSpace(req.UserID)"),
		"handler 重复 user_id 判空必须删除：service validateSingleID 已统一校验")
	require.True(t, strings.Contains(body, "req.Grants == nil"),
		"「缺少 grants」与「显式 [] 清空」的必要防御必须保留")
}

// kb_read_guard.go:21：KnowledgeBase 指针判断要么删除，要么写明「必要防御」理由。
func TestCP3R3L2KBReadGuardNilCheckCleanOrJustified(t *testing.T) {
	cp3R3RequireCleanOrJustified(t,
		"../router/kb_read_guard.go", "grant.KnowledgeBase == nil",
		"KB 读守卫 nil 判断")
}

// WithAgentReadACL 只剩测试在用：生产代码删除导出别名，测试改用 WithKBReadACL；
// 全仓非测试 .go 文件不得再引用。
func TestCP3R3L2TestOnlyAgentReadACLAliasRemoved(t *testing.T) {
	cp3R3RequireRemoved(t,
		"../application/access/agent_acl.go", "func WithAgentReadACL",
		"测试专用导出别名")

	root := filepath.Join("..", "..")
	skipDirs := map[string]bool{
		".git": true, "node_modules": true, "frontend": true,
		"docs": true, "vendor": true, ".claude": true,
	}
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(src), "WithAgentReadACL") {
			offenders = append(offenders, path)
		}
		return nil
	})
	require.NoError(t, err)
	require.Empty(t, offenders,
		"WithAgentReadACL 只剩测试在用，生产文件不得再引用：%v", offenders)
}

// cp3R3CallsIdent 判断函数体里是否调用了给定函数名（含方法调用）。
func cp3R3CallsIdent(body ast.Node, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == name {
				found = true
			}
		case *ast.SelectorExpr:
			if fun.Sel != nil && fun.Sel.Name == name {
				found = true
			}
		}
		return true
	})
	return found
}

// cp3R3DepthVisitor 统计目标调用所在的控制流嵌套层数：
// 每进入一个 if/for/range/switch/type-switch/select 的子节点，深度 +1。
type cp3R3DepthVisitor struct {
	depth int
	name  string
	max   *int
}

func (v *cp3R3DepthVisitor) Visit(n ast.Node) ast.Visitor {
	if n == nil {
		return nil
	}
	if call, ok := n.(*ast.CallExpr); ok {
		var name string
		if ident, ok := call.Fun.(*ast.Ident); ok {
			name = ident.Name
		}
		if name == v.name && v.depth > *v.max {
			*v.max = v.depth
		}
	}
	switch n.(type) {
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt,
		*ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return &cp3R3DepthVisitor{depth: v.depth + 1, name: v.name, max: v.max}
	}
	return v
}

// cp3R3MaxCallControlDepth 返回函数体内对 name 的调用所处的最大控制流嵌套层数。
func cp3R3MaxCallControlDepth(body ast.Node, name string) int {
	maxDepth := 0
	ast.Walk(&cp3R3DepthVisitor{name: name, max: &maxDepth}, body)
	return maxDepth
}

// N-L1：agent 携带 KB 的 ACL 过滤必须抽成小函数；buildResourceCountsByOrg
// 里对该过滤函数的调用不得再处于 4 层控制流嵌套中。
func TestCP3R3NL1CarriedKBFilterExtracted(t *testing.T) {
	entries, err := filepath.Glob("*.go")
	require.NoError(t, err)

	fset := token.NewFileSet()
	var build *ast.FuncDecl
	var helperFuncs []string
	var offender string
	for _, path := range entries {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, parseErr, "解析 %s", path)
		ast.Inspect(file, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				return true
			}
			calls := cp3R3CallsIdent(fn.Body, "filterOrgOwnKBIDs")
			if fn.Name.Name == "buildResourceCountsByOrg" {
				build = fn
				depth := cp3R3MaxCallControlDepth(fn.Body, "filterOrgOwnKBIDs")
				if depth > 3 {
					offender = fmt.Sprintf(
						"buildResourceCountsByOrg 内 filterOrgOwnKBIDs 调用仍有 %d 层控制流嵌套", depth)
				}
			} else if calls {
				helperFuncs = append(helperFuncs, path+":"+fn.Name.Name)
			}
			return true
		})
	}
	require.NotNil(t, build, "必须仍存在 buildResourceCountsByOrg")
	require.Empty(t, offender,
		"N-L1：organization.go:281-286 的携带 KB ACL 过滤必须抽成小函数，控制流嵌套 ≤3")
	require.NotEmpty(t, helperFuncs,
		"N-L1：必须把 agent 携带 KB 的 filterOrgOwnKBIDs 调用抽成 buildResourceCountsByOrg 之外的小函数")
	t.Logf("N-L1 抽出的小函数：%v", helperFuncs)
}

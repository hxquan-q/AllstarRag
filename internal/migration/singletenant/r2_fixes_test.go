package singletenant

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// N-M1：delete-tenants 存在但 failed/running 时 verify 必须 FAIL。
func TestR2NM1DeleteIncompleteFails(t *testing.T) {
	for _, status := range []string{StepStatusFailed, StepStatusRunning} {
		t.Run(status, func(t *testing.T) {
			env := newMinimalVerifyEnv(t)
			seedTenants(t, env.DB, 10000, 10024)
			require.NoError(t, env.ensureStepsTable())
			if status == StepStatusRunning {
				require.NoError(t, env.markRunning(deleteStepName))
			} else {
				require.NoError(t, env.markRunning(deleteStepName))
				require.NoError(t, env.markFailed(deleteStepName, context.Canceled))
			}
			out, err := runVerifyForTest(t, env)
			require.Error(t, err)
			require.Contains(t, out, "delete-tenants 已开始但未完成")
		})
	}
}

// N-H1：--rerun 与提交后 markCompleted 失败重跑，整组 metadata 复用，verify 0 FAIL。
func TestR2NH1MetadataGroupReuse(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))
	first, err := env.loadStep("migrate-10022")
	require.NoError(t, err)

	require.NoError(t, runT16RegistryRerun(t, env))
	second, err := env.loadStep("migrate-10022")
	require.NoError(t, err)
	for _, key := range []string{"source_knowledges", "source_chunks"} {
		require.Contains(t, second.Metadata, `"`+key+`":1`, "整组复用不得丢 %s", key)
	}
	require.Contains(t, second.Metadata, `"target_before_knowledges":0`)
	require.Equal(t, strings.Contains(first.Metadata, `"source_knowledges":1`),
		strings.Contains(second.Metadata, `"source_knowledges":1`))

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT16Migration(context.Background(), env, report))
	require.Zero(t, report.failures(), "N-H1 重跑后 T16 verify 应 0 FAIL")

	// 提交后 markCompleted 失败（running）→ --resume。
	require.NoError(t, env.markRunning("migrate-10022"))
	require.NoError(t, runT16RegistryResume(t, env))
	third, err := env.loadStep("migrate-10022")
	require.NoError(t, err)
	require.Contains(t, third.Metadata, `"kb_id_kb1":1`)
	require.Contains(t, third.Metadata, `"agent_id_ag1":1`)
	for _, key := range []string{"source_knowledges", "source_chunks", "target_before_knowledges"} {
		require.Contains(t, third.Metadata, `"`+key+`"`, "resume 后整组计划计数不得丢 %s", key)
	}
	resumed := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT16Migration(context.Background(), env, resumed))
	require.Zero(t, resumed.failures(), "N-H1 提交后失败重跑后 T16 verify 应 0 FAIL")
}

// R2 增量 Medium：首次 apply 因 confirm-storage 失败，源新增文档后重跑成功，verify 0 FAIL。
func TestR2IncrementalAfterConfirmFailure(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	env.ConfirmStorage = "wrong-host"
	_, err := RunMigrate10022(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "存储确认不一致")

	writeLocalFile(t, baseDir, "10022/kb1/newdoc.txt", "new")
	insertKnowledgePath(t, env, "kNew", 10022, "kb1", "local://10022/kb1/newdoc.txt", false)
	env.ConfirmStorage = "local"
	_, err = RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.Equal(t, uint64(10024), readTenantOf(t, env, "knowledges", "kNew"),
		"确认失败后新增的源文档应在重跑时迁入")

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT16Migration(context.Background(), env, report))
	require.Zero(t, report.failures(), "增量重跑后 T16 verify 应 0 FAIL")
}

// H-C：10000/待删空间自引用不误判；10024 引用 10000 非内置模型 FAIL。
func TestR2HCModelTenantScope(t *testing.T) {
	env, _ := newT18Env(t)
	insertKnowledgeBase(t, env, "kbOwn", 10000, "p1", "p1")
	seedModel(t, env, modelSeed{ID: "p1", TenantID: 10000, Name: "own", Type: "embedding"})
	insertKnowledgeBase(t, env, "kb01", 10001, "p01", "p01")
	seedModel(t, env, modelSeed{ID: "p01", TenantID: 10001, Name: "gone", Type: "embedding"})
	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkModelTenantConsistency(env, report))
	require.Zero(t, report.failures(), "10000/待删空间自引用不得误判")
	dangling := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkDanglingModelRefs(env, dangling))
	require.Zero(t, dangling.failures(), "10000/待删空间的模型引用不得判悬空")

	insertKnowledgeBase(t, env, "kb24", 10024, "p1", "p1")
	foreign := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkModelTenantConsistency(env, foreign))
	require.Positive(t, foreign.failures(), "10024 引用 10000 非内置模型必须 FAIL")
	foreignDangling := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkDanglingModelRefs(env, foreignDangling))
	require.Positive(t, foreignDangling.failures(), "10024 引用 10000 非内置模型必须判悬空")
}

// models 残留新口径：10007 自定义模型在 delete-tenants 之前只 WARN；
// 10001 留有可迁移模型时 T15 源残留仍 FAIL（见 TestT15VerifySourceResidual）。
func TestR2ModelResidualScope(t *testing.T) {
	env := migratedModelsEnv(t)
	seedModel(t, env, modelSeed{ID: "x7", TenantID: 10007, Name: "custom", Type: "rerank"})

	out, err := runVerify15(t, env)
	require.NoError(t, err, "10007 自定义模型在删除前不应让 verify FAIL")
	require.Contains(t, out, "[PASS] 模型源空间残留：可迁移残留 0")
	require.Contains(t, out, "[WARN] 残留 models：delete-tenants 未完成，预期残留：1")
}

// M-2：10024 同时有 active+软删行的账号不被误排除。
func TestR2M2ActivePlusDeletedNotExcluded(t *testing.T) {
	env := newT17Env(t)
	require.NoError(t, env.DB.Exec("DROP INDEX idx_tenant_members_user_tenant_unique").Error)
	require.NoError(t, env.ensureStepsTable())
	require.NoError(t, env.markRunning("merge-users"))
	require.NoError(t, env.markCompleted("merge-users", "{}"))
	seedT17User(t, env, t17UserSeed{ID: "u-mix", Email: "mix@example.com", Home: 10024})
	seedT17Member(t, env, "u-mix", 10024, "viewer", "active", false)
	seedT17Member(t, env, "u-mix", 10024, "viewer", "active", true)
	seedT17Member(t, env, "u-mix", 10001, "viewer", "active", false)

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT17Migration(env, report))
	found := false
	for _, item := range report.items {
		if item.name == "T17 旧空间 active 成员" && item.status == checkFail {
			found = true
		}
	}
	require.True(t, found, "active+软删并存不得被当作跳过账号排除")
}

// M-4：只挂 knowledge binding 的遗留资源也必须被拦。
func TestR2M4LegacyKnowledgeOnlyResource(t *testing.T) {
	env, _ := newT18Env(t)
	insertKnowledgePath(t, env, "k24", 10024, "kb24", "", false)
	insertResource(t, env, "rLegacy", 10022, "local://10022/rLegacy.bin", "x", false)
	insertResourceBinding(t, env, "rbLegacy", "rLegacy", 10022, "knowledge", "k24")
	plan := &tenantDeletePlan{AllIDs: []uint64{10022}}
	require.Error(t, gateSharedAttachmentResources(env, plan),
		"只挂 knowledge binding 的遗留资源必须 FAIL")
}

// M-5：bootstrap 缺 baseline 或 migrate-10022 metadata 任一 → FAIL。
func TestR2M5BootstrapMissingBaselineOrMetadata(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, env.ensureStepsTable())
	require.NoError(t, env.markRunning(t16BaselineStep))
	require.NoError(t, env.markCompleted(t16BaselineStep, `{"baseline_kb_kbT":1}`))
	_, err := RunBootstrapGroups(context.Background(), env)
	require.Error(t, err, "缺 migrate-10022 metadata 必须 FAIL")
	require.Contains(t, err.Error(), "baseline 缺失")
}

// M-6：提交后残留自检不为 0 必须失败，不能假 PASS。
func TestR2M6ResidualSelfCheck(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	plan := &tenant10022Plan{
		IDs: []string{"kb1"},
		Tables: map[string]tablePlan{
			"knowledges": {Source: 1, Exists: true},
		},
	}
	err := verifyPlanResidual(env, plan)
	require.Error(t, err)
	require.Contains(t, err.Error(), "迁移后 knowledges 仍有")
}

// M-3：dry-run 无参时输出孤儿/存储门禁（只读，不要求 confirm）。
func TestR2M3DryRunGateNotes(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	// 增加一个孤儿账号 home 落在待删空间。
	seedT17User(t, env, t17UserSeed{ID: "u-orphan", Email: "orphan@example.com", Home: 10022})
	env.DryRun = true
	buf := &bytes.Buffer{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)
	require.Positive(t, result.Counts[orphanFoundKey])
	require.Contains(t, buf.String(), "[orphan]")
	require.Contains(t, result.Counts, "dry_run_gate_failures")
}

// H-A：实现文件控制流嵌套 ≤3（不含 else-if 链的重复计数）。
func TestR2HANestingDepth(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	violations := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		require.NoError(t, parseErr)
		ast.Inspect(file, func(node ast.Node) bool {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				return true
			}
			deepest := 0
			ast.Walk(depthVisitor{max: &deepest}, fn.Body)
			if deepest > 3 {
				violations = append(violations, name+":"+fn.Name.Name)
			}
			return false
		})
	}
	require.Empty(t, violations, "实现文件控制流嵌套不得超过 3")
}

type depthVisitor struct {
	depth int
	max   *int
}

func (v depthVisitor) Visit(node ast.Node) ast.Visitor {
	if node == nil {
		return nil
	}
	// else-if 是同一深度的链，不是再嵌套一层；手动下钻避免重复计数。
	if ifStmt, ok := node.(*ast.IfStmt); ok {
		next := v.depth + 1
		if next > *v.max {
			*v.max = next
		}
		ast.Walk(depthVisitor{depth: next, max: v.max}, ifStmt.Body)
		if ifStmt.Else != nil {
			elseDepth := next
			if _, chained := ifStmt.Else.(*ast.IfStmt); chained {
				elseDepth = v.depth
			}
			ast.Walk(depthVisitor{depth: elseDepth, max: v.max}, ifStmt.Else)
		}
		return nil
	}
	if isControlNode(node) {
		next := v.depth + 1
		if next > *v.max {
			*v.max = next
		}
		return depthVisitor{depth: next, max: v.max}
	}
	return v
}

func isControlNode(node ast.Node) bool {
	switch node.(type) {
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt,
		*ast.TypeSwitchStmt, *ast.SelectStmt:
		return true
	default:
		return false
	}
}

package singletenant

// T26 红阶段（P5 全删 10001）：按每条知识/资源路径的 scheme 分派 local/minio，
// 整段目录/前缀边界，dry-run 按「存储类型 × 是否软删」分组与缺失统计。
//
// 契约键（dry-run StepResult.Counts）：
//   objects_local_active / objects_local_soft_deleted
//   objects_minio_active / objects_minio_soft_deleted
//   objects_empty_path
//   objects_local_active_missing / objects_local_soft_deleted_missing
//   objects_local_files / objects_local_dirs
//   objects_local_base_ok / objects_local_sample_checked
//   objects_invalid_paths
// apply 必须按实际使用的 store 校验主机：ConfirmStorage 为远端主机时允许 local 共存；
// MinIO 删除前缀带 backend path_prefix 与尾斜杠（weknora/10001/）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 1 + 3：dry-run 按存储类型 × 软删分组；空路径跳过；软删缺失跳过计数；
// active 缺失计数并提示；本地 base 解析/抽样核对；兄弟目录不计入。
func TestT26DryRunGroupsByStorageAndSoftDelete(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	markT18Prerequisites(t, env)

	t26WriteFile(t, te.localBase, "10001/kb/a.txt", "local-active")
	t26WriteFile(t, te.localBase, "10001/res/r.bin", "res-active")
	t26WriteFile(t, te.localBase, "10001/orphan-extra.bin", "unreferenced-in-prefix")
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "sibling-1")
	t26WriteFile(t, te.localBase, "100010/keep.txt", "sibling-2")

	insertKnowledgePath(t, env, "kL1", 10001, kbID, "local://10001/kb/a.txt", false)
	insertKnowledgePath(t, env, "kLdel", 10001, kbID, "local://10001/kb/gone.txt", true)
	insertKnowledgePath(t, env, "kLmiss", 10001, kbID, "local://10001/kb/missing-active.txt", false)
	insertKnowledgePath(t, env, "kM1", 10001, kbID,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/kb/m.txt", false)
	insertKnowledgePath(t, env, "kMdel", 10001, kbID,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/kb/mdel.txt", true)
	insertKnowledgePath(t, env, "kEmpty", 10001, kbID, "", false)
	t26InsertResource(t, env, "rL", 10001, "local", "local://10001/res/r.bin", "res", false)
	t26InsertResource(t, env, "rLdel", 10001, "local", "local://10001/res/gone.bin", "gone", true)
	t26InsertResource(t, env, "rM", 10001, "minio",
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/res/rm.bin", "rm", false)

	env.DryRun = true
	buf := &strings.Builder{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err, "dry-run 应输出计划而非报错")

	require.EqualValues(t, 3, result.Counts["objects_local_active"],
		"local active 记录数（kL1 + kLmiss + rL）")
	require.EqualValues(t, 2, result.Counts["objects_local_soft_deleted"],
		"local 软删记录数（kLdel + rLdel）")
	require.EqualValues(t, 2, result.Counts["objects_minio_active"],
		"minio active 记录数（local KB 内 minio:// 也计入：kM1 + rM）")
	require.EqualValues(t, 1, result.Counts["objects_minio_soft_deleted"], "minio 软删记录数（kMdel）")
	require.EqualValues(t, 1, result.Counts["objects_empty_path"], "空 file_path 跳过计数（kEmpty）")
	require.EqualValues(t, 1, result.Counts["objects_local_active_missing"],
		"active 记录对应文件缺失必须计数（kLmiss）")
	require.EqualValues(t, 2, result.Counts["objects_local_soft_deleted_missing"],
		"软删记录对应文件缺失必须计数并跳过（kLdel + rLdel）")
	require.EqualValues(t, 3, result.Counts["objects_local_files"],
		"将删本地文件数应统计 10001 目录内全部文件（a.txt + r.bin + orphan-extra.bin），不含兄弟目录")
	require.Positive(t, result.Counts["objects_local_dirs"], "dry-run 必须列出将删目录数")
	require.EqualValues(t, 1, result.Counts["objects_local_base_ok"], "local base 解析结果应为可用")
	require.Positive(t, result.Counts["objects_local_sample_checked"],
		"dry-run 必须做抽样路径存在性核对")

	out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
	require.True(t, t26ContainsAny(out, "local base", "本地存储", "local_base"),
		"dry-run 必须输出 local base 解析结果；实际输出：\n%s", out)
	require.Contains(t, out, t26LocalPathPrefix,
		"local base 解析结果应体现 path_prefix=%s", t26LocalPathPrefix)
	require.NotContains(t, out, te.root,
		"dry-run 不得打印完整本地根路径（沿用 T18 安全口径）")
	require.True(t, t26ContainsAny(out, "抽样", "sample"),
		"dry-run 必须输出抽样路径存在性核对说明")
	require.True(t, t26ContainsAny(out, "缺失", "missing"),
		"active/软删缺失必须在 dry-run 输出中显式提示")
	require.Positive(t, result.Counts["dry_run_gate_failures"],
		"active 记录缺失必须 fail-closed：dry-run gate 结果必须为 FAIL")
	require.Contains(t, out, "[dry-run gate]",
		"active 缺失必须体现为 dry-run gate 失败条目")
	require.Contains(t, out, "apply 将 FAIL",
		"active 缺失必须在 dry-run gate 中明确标记 apply 将 FAIL")
	require.True(t, t26ContainsAny(out, "active", "有效", "记录缺失"),
		"dry-run gate 失败条目必须指明 active 记录缺失；实际输出：\n%s", out)
	require.NotContains(t, out, "不支持按前缀删除")
}

// 1 补充（队长裁决）：active 记录缺失必须 fail-closed，dry-run gate 结果必须为 FAIL。
func TestT26DryRunActiveMissingFailsClosed(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	kbID := t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)
	insertKnowledgePath(t, env, "kActiveMissing", 10001, kbID,
		"local://10001/kb/missing-active.txt", false)

	env.DryRun = true
	buf := &strings.Builder{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)

	require.Positive(t, result.Counts["dry_run_gate_failures"],
		"active 记录缺失必须 fail-closed：dry-run gate 结果必须为 FAIL（不得只提示/覆盖）")
	out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
	require.Contains(t, out, "[dry-run gate]",
		"active 缺失必须体现为 dry-run gate 失败条目")
	require.Contains(t, out, "apply 将 FAIL",
		"active 缺失必须在 dry-run gate 中明确标记 apply 将 FAIL")
	require.True(t, t26ContainsAny(out, "active", "有效", "记录缺失"),
		"dry-run gate 失败条目必须指明 active 记录缺失；实际输出：\n%s", out)
	require.EqualValues(t, 1, result.Counts["objects_local_active_missing"],
		"active 缺失计数必须为 1")
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "dry-run 零写")

	// 真跑侧（T26 裁决）：apply 必须 pre-delete fail-closed，active 缺失时零删除。
	// ② OQ 前置：此断言预期当前实现为红（apply 未拦截 active 缺失），只记录不修实现。
	env.DryRun = false
	env.ConfirmStorage = te.minioHost
	t26PrepareApply(t, te, 0)
	_, applyErr := RunDeleteTenants(context.Background(), env)
	require.Error(t, applyErr,
		"active 记录缺失时 apply 必须 pre-delete fail-closed 返回 error / 门禁 FAIL")
	require.True(t, t26ContainsAny(applyErr.Error(), "active", "缺失", "missing"),
		"apply 错误必须指向 active 记录缺失；实际：%v", applyErr)

	require.EqualValues(t, 1, tenantCount(t, env, 10001),
		"apply 被拒时 tenants 行必须保留（零删除）")
	var kbCount, knowledgeCount int64
	require.NoError(t, env.DB.Table("knowledge_bases").
		Where("tenant_id = ?", 10001).Count(&kbCount).Error)
	require.Positive(t, kbCount, "apply 被拒时 10001 的 knowledge_bases 行必须仍在")
	require.NoError(t, env.DB.Table("knowledges").
		Where("tenant_id = ?", 10001).Count(&knowledgeCount).Error)
	require.Positive(t, knowledgeCount, "apply 被拒时 10001 的 knowledges 行必须仍在")
	data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "kb", "a.txt"))
	require.NoError(t, readErr, "apply 被拒时 local 文件必须仍在")
	require.Equal(t, "local-a", string(data))
	require.True(t, te.s3.has("weknora/10001/kb/m.txt"),
		"apply 被拒时 MinIO 对象不得删除")
}

// 2：local 目录边界按整段判断；越界/符号链接/绝对路径记录必须被拒，
// 兄弟目录 10001x/100010 不计入也不删除。
func TestT26LocalBoundaryAndInvalidPaths(t *testing.T) {
	root := t.TempDir()
	t.Setenv("STORAGE_TYPE", "local")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", root)
	t.Setenv("LOCAL_STORAGE_PATH_PREFIX", "")
	t.Setenv("APP_EXTERNAL_URL", "")
	t.Setenv("RETRIEVE_DRIVER", "")
	env := newTestEnv(t, newMigratedSQLite(t), false)
	seedTenants(t, env.DB, 10000, 10001, 10024)
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	insertKnowledgeBase(t, env, "kb-10024", 10024, "m1", "m1")
	insertKnowledgeBase(t, env, "kb-10001", 10001, "m1", "m1")
	markT18Prerequisites(t, env)

	t26WriteFile(t, root, "10001/ok.txt", "ok")
	t26WriteFile(t, root, "10001x/keep.txt", "sibling-x")
	t26WriteFile(t, root, "100010/keep.txt", "sibling-100010")
	outside := t.TempDir()
	t26WriteFile(t, outside, "secret.txt", "outside-secret")
	absOutside := filepath.Join(outside, "abs.txt")
	require.NoError(t, os.WriteFile(absOutside, []byte("outside-abs"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "10001", "escape")),
		"测试需要在 devbox 创建符号链接")

	insertKnowledgePath(t, env, "kOk", 10001, "kb-10001", "local://10001/ok.txt", false)
	insertKnowledgePath(t, env, "kTrav", 10001, "kb-10001",
		"local://10001/../10001x/keep.txt", false)
	insertKnowledgePath(t, env, "kAbs", 10001, "kb-10001",
		"local://"+filepath.ToSlash(absOutside), false)
	insertKnowledgePath(t, env, "kSym", 10001, "kb-10001",
		"local://10001/escape/secret.txt", false)

	env.DryRun = true
	buf := &strings.Builder{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err, "dry-run 应报告非法路径而不是直接中断")
	require.EqualValues(t, 3, result.Counts["objects_invalid_paths"],
		".. 越界、绝对路径越界、符号链接逃逸必须计入 objects_invalid_paths")
	require.LessOrEqual(t, result.Counts["objects_local_files"], int64(2),
		"10001x/100010 兄弟目录文件不得计入本地待删文件数")
	out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
	require.True(t, t26ContainsAny(out, "越界", "符号链接", "非法", "invalid", "symlink", "outside", "boundary"),
		"dry-run 必须显式提示非法/越界路径；实际输出：\n%s", out)

	env.DryRun = false
	te := &t26TestEnv{env: env, root: root, localBase: root}
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "包含越界/符号链接路径时必须拒绝 apply")
	require.True(t,
		t26ContainsAny(err.Error(), "路径", "越界", "符号链接", "非法", "invalid", "symlink", "outside", "boundary"),
		"错误必须指向路径边界问题；实际：%v", err)

	content, readErr := os.ReadFile(filepath.Join(root, "10001", "ok.txt"))
	require.NoError(t, readErr, "非法路径门禁拒绝时不得删除 10001 目录")
	require.Equal(t, "ok", string(content))
	for _, rel := range []string{"10001x/keep.txt", "100010/keep.txt"} {
		data, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, readErr, "兄弟文件 %s 必须保留", rel)
		require.NotEmpty(t, data)
	}
	data, readErr := os.ReadFile(absOutside)
	require.NoError(t, readErr, "越界绝对路径文件必须保留")
	require.Equal(t, "outside-abs", string(data))
	data, readErr = os.ReadFile(filepath.Join(outside, "secret.txt"))
	require.NoError(t, readErr, "符号链接目标文件必须保留")
	require.Equal(t, "outside-secret", string(data))
}

// t26SeedMixedFixture 造本地 KB + local:// 与 minio:// 混合记录、空路径、软删缺失，
// 以及 fake S3 上的目标前缀与兄弟前缀对象。
func t26SeedMixedFixture(t *testing.T, te *t26TestEnv) string {
	t.Helper()
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	t26WriteFile(t, te.localBase, "10001/kb/a.txt", "local-a")
	t26WriteFile(t, te.localBase, "10001/res/r.bin", "local-r")
	t26WriteFile(t, te.localBase, "10001/orphan-extra.bin", "extra")
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "sibling-1")
	t26WriteFile(t, te.localBase, "100010/keep.txt", "sibling-2")

	insertKnowledgePath(t, te.env, "kL1", 10001, kbID, "local://10001/kb/a.txt", false)
	insertKnowledgePath(t, te.env, "kLdel", 10001, kbID, "local://10001/kb/gone.txt", true)
	insertKnowledgePath(t, te.env, "kM1", 10001, kbID,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/kb/m.txt", false)
	insertKnowledgePath(t, te.env, "kMdel", 10001, kbID,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/kb/mdel.txt", true)
	insertKnowledgePath(t, te.env, "kEmpty", 10001, kbID, "", false)
	t26InsertResource(t, te.env, "rL", 10001, "local", "local://10001/res/r.bin", "r", false)
	t26InsertResource(t, te.env, "rM", 10001, "minio",
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/res/rm.bin", "rm", false)

	for _, key := range []string{
		"weknora/10001/kb/m.txt",
		"weknora/10001/res/rm.bin",
		"weknora/10001/sub/extra.txt",
		"weknora/10001",
		"weknora/10001x/keep.txt",
		"weknora/100010/keep.txt",
		"10001/legacy.txt",
		"weknora/10024/keep.txt",
	} {
		te.s3.put(key, "remote")
	}
	return kbID
}

// 1 + 2 + 3 + 5：混合 local+minio 目标按记录 scheme 分派；local 删除整段目录，
// MinIO 删除 weknora/10001/；空路径/软删缺失不报错；兄弟前缀对象保留。
func TestT26MixedDispatchLocalAndMinioApply(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	_, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err,
		"混合 local+minio 目标空间应可删除（ConfirmStorage 为实际使用的远端主机，允许 local 共存）")

	require.Zero(t, tenantCount(t, env, 10001), "目标空间应已删除")
	require.Equal(t, StepStatusCompleted, t26FindSubStepStatus(t, env, "delete-tenants:10001"))

	_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
	require.True(t, os.IsNotExist(statErr), "本地 10001 目录应整体删除")
	for _, rel := range []string{"10001x/keep.txt", "100010/keep.txt"} {
		data, readErr := os.ReadFile(filepath.Join(te.localBase, filepath.FromSlash(rel)))
		require.NoError(t, readErr, "本地兄弟文件 %s 必须保留", rel)
		require.NotEmpty(t, data)
	}

	for _, key := range te.s3.keys() {
		require.False(t, strings.HasPrefix(key, "weknora/10001/"),
			"MinIO 前缀 weknora/10001/ 下对象必须全部删除，残留 %s", key)
	}
	for _, key := range []string{
		"weknora/10001",
		"weknora/10001x/keep.txt",
		"weknora/100010/keep.txt",
		"10001/legacy.txt",
		"weknora/10024/keep.txt",
	} {
		require.True(t, te.s3.has(key),
			"非目标前缀对象 %s 不得删除（尾斜杠/整段边界）", key)
	}
}

package singletenant

// T26 复审 M3/M4/M5 红测：
// - M3：对象阶段完成后落 objects-done 标记；重跑见标记跳过对象门禁/purge，仅完成 DB 阶段
//   （storage_backends 已先删、非同一事务）。
// - M4：marker 记录首轮 local 文件数，重跑比对（出现额外文件/挂载漂移必须拒绝）；
//   apply 后复检 <base>/<id> 不存在；<base>/<id> 本身是符号链接 → 非法。
// - M5：walk/Lstat 除 NotExist 外的错误计入 issues 并让门禁 FAIL。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26LocalOnlyFixture(t *testing.T) (*t26TestEnv, string) {
	t.Helper()
	te := newT26TestEnv(t, 10001)
	t26RemoveMinioBackends(t, te.env, 10001)
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	return te, kbID
}

func TestT26M3ObjectsDoneMarkerSkipsObjectPhaseOnRerun(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	// 在最后删 tenants 行时注入 DB 失败：对象阶段已完成、storage_backends 已删。
	require.NoError(t, env.DB.Exec(
		"CREATE TRIGGER t26_abort_tenant_delete BEFORE DELETE ON tenants "+
			"WHEN OLD.id = 10001 BEGIN SELECT RAISE(ABORT, 'injected db failure'); END").Error)
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "tenants 行因注入失败保留")

	_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
	require.True(t, os.IsNotExist(statErr), "对象阶段已完成：local 目录应已删除")
	for _, key := range []string{"10001/kb/m.txt", "10001/res/rm.bin"} {
		require.False(t, te.s3.has(key), "对象阶段已完成：%s 应已删除", key)
	}
	var backendCount int64
	require.NoError(t, env.DB.Table("storage_backends").
		Where("tenant_id = ?", 10001).Count(&backendCount).Error)
	require.Zero(t, backendCount, "DB 阶段应先删 storage_backends、最后删 tenants 行")

	require.NoError(t, env.DB.Exec("DROP TRIGGER t26_abort_tenant_delete").Error)
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	_, err = RunDeleteTenants(context.Background(), env)
	require.NoError(t, err,
		"重跑见本空间本指纹 objects-done 标记时必须跳过对象门禁/purge，只继续完成 DB 阶段")
	require.Zero(t, tenantCount(t, env, 10001))
	require.Equal(t, StepStatusCompleted, t26FindSubStepStatus(t, env, "delete-tenants:10001"))
}

func TestT26M4TenantDirSymlinkIsInvalid(t *testing.T) {
	te, _ := t26LocalOnlyFixture(t)
	env := te.env
	markT18Prerequisites(t, env)
	require.NoError(t, os.MkdirAll(te.localBase, 0o755))
	outside := t.TempDir()
	t26WriteFile(t, outside, "secret.txt", "outside-secret")
	symlinkPath := filepath.Join(te.localBase, "10001")
	require.NoError(t, os.Symlink(outside, symlinkPath), "测试需要创建符号链接")

	env.ConfirmStorage = "local"
	result, out := t26DryRun(t, te)
	require.Positive(t, result.Counts["objects_invalid_paths"],
		"<base>/<id> 本身是符号链接必须计为非法路径")
	require.Positive(t, result.Counts["dry_run_gate_failures"],
		"<base>/<id> 符号链接必须让 dry-run gate FAIL")
	require.True(t, t26ContainsAny(out, "符号链接", "symlink", "非法", "invalid", "10001"),
		"输出必须指出 tenant 目录符号链接/非法；实际输出：\n%s", out)

	env.DryRun = false
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "<base>/<id> 为符号链接时 apply 必须拒绝")
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝时零删除")
	data, readErr := os.ReadFile(filepath.Join(outside, "secret.txt"))
	require.NoError(t, readErr, "符号链接目标文件不得被删除")
	require.Equal(t, "outside-secret", string(data))
}

func TestT26M4MarkerLocalFileCountRecheckOnRerun(t *testing.T) {
	te, kbID := t26LocalOnlyFixture(t)
	env := te.env
	markT18Prerequisites(t, env)
	t26WriteFile(t, te.localBase, "10001/kb1/a.txt", "a")
	t26WriteFile(t, te.localBase, "10001/kb2/b.txt", "b")
	insertKnowledgePath(t, env, "kA", 10001, kbID, "local://10001/kb1/a.txt", false)
	insertKnowledgePath(t, env, "kB", 10001, kbID, "local://10001/kb2/b.txt", false)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	locked := filepath.Join(te.localBase, "10001", "kb1")
	require.NoError(t, os.Chmod(locked, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10001 删除失败")
	_, statErr := os.Stat(filepath.Join(te.localBase, "10001", "kb1", "a.txt"))
	require.NoError(t, statErr, "a.txt 应因 kb1 权限注入保留")
	_, statErr = os.Stat(filepath.Join(te.localBase, "10001", "kb2", "b.txt"))
	require.True(t, os.IsNotExist(statErr), "b.txt 应在首轮失败前已删除（中途失败）")

	// 首轮 marker 记录 local 文件数=2；重跑前挂载漂移/多出两个未登记文件 → 必须比对失败。
	require.NoError(t, os.Chmod(locked, 0o755))
	t26WriteFile(t, te.localBase, "10001/kb1/extra1.txt", "x")
	t26WriteFile(t, te.localBase, "10001/kb1/extra2.txt", "y")
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err,
		"重跑必须比对 marker 记录的首轮 local 文件数与当前目录，出现额外文件/挂载漂移应拒绝")
	require.True(t, t26ContainsAny(err.Error(), "local", "本地", "文件", "数量", "挂载", "marker", "标记"),
		"错误必须指向 local 文件数/marker 比对失败；实际：%v", err)
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "比对失败必须零删除")
	for _, rel := range []string{"10001/kb1/a.txt", "10001/kb1/extra1.txt", "10001/kb1/extra2.txt"} {
		_, statErr = os.Stat(filepath.Join(te.localBase, filepath.FromSlash(rel)))
		require.NoError(t, statErr, "%s 必须保留", rel)
	}
}

func TestT26M5WalkErrorsFailGate(t *testing.T) {
	te, _ := t26LocalOnlyFixture(t)
	env := te.env
	markT18Prerequisites(t, env)
	t26WriteFile(t, te.localBase, "10001/only.txt", "x")
	lockedDir := filepath.Join(te.localBase, "10001")
	require.NoError(t, os.Chmod(lockedDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

	env.ConfirmStorage = "local"
	result, out := t26DryRun(t, te)
	require.Positive(t, result.Counts["dry_run_gate_failures"],
		"walk/Lstat 非 NotExist 错误（EACCES）必须计入 issues 并让 dry-run gate FAIL")
	require.True(t, t26ContainsAny(out, "权限", "不可读", "遍历", "walk", "permission", "本地对象路径"),
		"输出必须体现目录遍历/权限错误；实际输出：\n%s", out)

	env.DryRun = false
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "walk 权限错误必须让 apply 门禁拒绝")
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "门禁拒绝必须零删除")
}

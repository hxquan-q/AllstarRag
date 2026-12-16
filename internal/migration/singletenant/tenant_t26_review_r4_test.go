package singletenant

// T26 复审 r4 增量红测（T26.md §12）：
// - N-H1：apply 在任何 DB 写之前探测每个 local base 写权限，只读/不可写时零写入拒绝并给下一步；
// - M-1：marker 记录 <base> device+inode，重跑挂载漂移（同路径不同 inode）FAIL 零删除；
//   首轮 <base> 为空且无 <base>/10024 必须 FAIL（防镜像预建空 /data/files）；
// - M-2：storage://<id>/ 的 BackendID 必须与 Stores 中 store 的 id+provider+bucket 匹配；
// - N-M4：dry-run 逐空间显示 marker/objects-done 状态与被豁免缺失条数；
// - N-M5：active 缺失/根目录不可用/权限类报错给出下一步；非法路径定位空间并打印样例；
// - L-1：MinIO NoSuchBucket 必须报错，不得当成已清理。

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26r4HasLine(text string, pred func(line string) bool) bool {
	for _, line := range strings.Split(text, "\n") {
		if pred(line) {
			return true
		}
	}
	return false
}

func t26r4HasLineWithGroups(text string, groups ...[]string) bool {
	return t26r4HasLine(text, func(line string) bool {
		lower := strings.ToLower(line)
		for _, group := range groups {
			matched := false
			for _, token := range group {
				if strings.Contains(lower, strings.ToLower(token)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	})
}

func t26r4HasLineMatching(text string, re *regexp.Regexp, groups ...[]string) bool {
	return t26r4HasLine(text, func(line string) bool {
		lower := strings.ToLower(line)
		for _, group := range groups {
			matched := false
			for _, token := range group {
				if strings.Contains(lower, strings.ToLower(token)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return re.MatchString(line)
	})
}

func t26r4HasNextStepHint(text string) bool {
	lower := strings.ToLower(text)
	for _, token := range []string{
		"下一步", "请检查", "请先", "请确认", "停手", "报用户",
		"挂载卷", "卷名", "local_storage_base_dir", "chmod",
		"读写", "核对挂载", "检查挂载", "恢复挂载", "mount",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func t26r4HasGateFailureLine(out string, groups ...[]string) bool {
	return t26r4HasLine(out, func(line string) bool {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "[dry-run gate]") ||
			strings.Contains(line, "apply 数据门禁只读预跑通过") {
			return false
		}
		if !t26r4HasNextStepHint(line) {
			return false
		}
		for _, group := range groups {
			matched := false
			for _, token := range group {
				if strings.Contains(lower, strings.ToLower(token)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	})
}

func t26r4Count(t *testing.T, env *Env, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, env.DB.Raw(query, args...).Scan(&n).Error)
	return n
}

func TestT26NH1ApplyWriteProbeRejectsBeforeAnyDBWrite(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)

	// 提前 DB 写会留下的痕迹：孤儿审计、10024 重复软删成员、跨租户共享/组织/收藏。
	seedT17User(t, env, t17UserSeed{ID: "u-orph01", Email: "o01@example.com", Home: 10001})
	seedT17User(t, env, t17UserSeed{ID: "u-dup", Email: "dup@example.com", Home: 10024})
	seedT17Member(t, env, "u-dup", 10024, "admin", "active", false)
	// SQLite 测试 schema 有 (user_id, tenant_id) 唯一索引；模拟历史遗留的软删重复成员行。
	require.NoError(t, env.DB.Exec(
		"DROP INDEX IF EXISTS idx_tenant_members_user_tenant_unique").Error)
	seedT17Member(t, env, "u-dup", 10024, "admin", "active", true)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO organizations (id, name, owner_id, owner_tenant_id) "+
			"VALUES ('org01', 'o', 'u-dup', 10001)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO kb_shares (id, knowledge_base_id, organization_id, "+
			"shared_by_user_id, source_tenant_id) "+
			"VALUES ('share01', 'kb-10001', 'org01', 'u-dup', 10001)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO user_resource_favorites (user_id, tenant_id, resource_type, resource_id) "+
			"VALUES ('u-dup', 10024, 'knowledge_base', 'kb-10001')").Error)

	localFileBefore := filepath.Join(te.localBase, "10001", "kb", "a.txt")
	contentBefore, readErr := os.ReadFile(localFileBefore)
	require.NoError(t, readErr)

	t26PrepareApply(t, te, 1)
	env.ConfirmStorage = te.minioHost

	// 只读挂载模拟：非 root 下 base 目录不可写。
	require.NoError(t, os.Chmod(te.localBase, 0o500))
	t.Cleanup(func() { _ = os.Chmod(te.localBase, 0o755) })

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "local base 不可写时 apply 必须在任何 DB 写之前拒绝（N-H1）")
	require.True(t,
		t26ContainsAny(err.Error(), "写", "权限", "可写", "只读", "writable", "permission", "read-only"),
		"错误必须指向 local base 写权限/只读挂载；实际：%v", err)

	require.Zero(t, t26r4Count(t, env,
		"SELECT COUNT(*) FROM audit_logs WHERE action = ?", "tenant.orphan_accepted"),
		"写权限探测失败前不得写孤儿审计")
	require.EqualValues(t, 1, t26r4Count(t, env,
		"SELECT COUNT(*) FROM tenant_members WHERE tenant_id = ? AND deleted_at IS NOT NULL", 10024),
		"写权限探测失败前不得清理 10024 重复软删成员行")
	require.EqualValues(t, 1, t26r4Count(t, env,
		"SELECT COUNT(*) FROM kb_shares WHERE source_tenant_id = ?", 10001),
		"写权限探测失败前不得清理跨租户 kb_shares")
	require.EqualValues(t, 1, t26r4Count(t, env,
		"SELECT COUNT(*) FROM organizations WHERE owner_tenant_id = ?", 10001),
		"写权限探测失败前不得清理待删空间自有组织")
	require.EqualValues(t, 1, t26r4Count(t, env,
		"SELECT COUNT(*) FROM user_resource_favorites WHERE resource_id = ?", "kb-10001"),
		"写权限探测失败前不得清理 KB 收藏")
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "tenants 行必须不变")
	require.Positive(t, t26r4Count(t, env,
		"SELECT COUNT(*) FROM knowledges WHERE tenant_id = ?", 10001),
		"knowledges 行必须不变")
	require.Zero(t, t26r4Count(t, env,
		"SELECT COUNT(*) FROM single_tenant_migration_steps WHERE step LIKE ? OR step LIKE ?",
		"delete-tenants:%", "delete-objects-%"),
		"写权限探测失败前不得写删除子步骤/对象标记")
	contentAfter, readErr := os.ReadFile(localFileBefore)
	require.NoError(t, readErr, "只读拒绝时 local 文件必须保留")
	require.Equal(t, string(contentBefore), string(contentAfter))
	for _, key := range []string{"10001/kb/m.txt", "10001/res/rm.bin"} {
		require.True(t, te.s3.has(key), "只读拒绝时 MinIO 对象 %s 必须保留", key)
	}
	require.True(t, t26r4HasNextStepHint(err.Error()),
		"只读/权限类错误必须给出下一步指引；实际：%v", err)
}

func TestT26M1RerunBaseIdentityDriftFails(t *testing.T) {
	te, kbID := t26LocalOnlyFixture(t)
	env := te.env
	markT18Prerequisites(t, env)
	t26WriteFile(t, te.localBase, "10001/kb1/a.txt", "a")
	t26WriteFile(t, te.localBase, "10001/kb2/b.txt", "b")
	insertKnowledgePath(t, env, "kA", 10001, kbID, "local://10001/kb1/a.txt", false)
	insertKnowledgePath(t, env, "kB", 10001, kbID, "local://10001/kb2/b.txt", false)

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = "local"
	digest := env.ConfirmTenants

	locked := filepath.Join(te.localBase, "10001", "kb1")
	require.NoError(t, os.Chmod(locked, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10001 删除失败")
	require.NoError(t, os.Chmod(locked, 0o755))
	_, statErr := os.Stat(filepath.Join(te.localBase, "10001", "kb1", "a.txt"))
	require.NoError(t, statErr, "首轮应保留 kb1/a.txt（kb2/b.txt 已在中途删除）")
	rec, loadErr := env.loadStep(objectDeleteMarkerStep(10001, digest))
	require.NoError(t, loadErr)
	require.NotNil(t, rec, "首轮失败后必须留有本空间本指纹的已开始标记")

	// 同路径挂载漂移：把原 base 换成一个新的同路径目录（不同 inode），文件数不多于首轮。
	oldBase := te.localBase + "-old"
	require.NoError(t, os.Rename(te.localBase, oldBase))
	t26WriteFile(t, te.localBase, "10001/kb1/a.txt", "a2")

	t26PrepareApply(t, te, 0)
	require.Equal(t, digest, env.ConfirmTenants, "重跑必须保持同一删除清单指纹")
	env.ConfirmStorage = "local"
	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err,
		"重跑指向不同 inode 的同路径 base（挂载漂移）必须 FAIL 且零删除")
	require.True(t,
		t26ContainsAny(err.Error(), "inode", "device", "设备", "挂载", "漂移", "根目录", "base", "身份", "不一致"),
		"错误必须指向 base 身份/挂载漂移；实际：%v", err)
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "挂载漂移拒绝必须零删除")
	newData, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "kb1", "a.txt"))
	require.NoError(t, readErr, "新 base 下的文件必须保留")
	require.Equal(t, "a2", string(newData))
	oldData, readErr := os.ReadFile(filepath.Join(oldBase, "10001", "kb1", "a.txt"))
	require.NoError(t, readErr, "旧 base 下的文件必须保留")
	require.Equal(t, "a", string(oldData))
	doneRec, loadErr := loadMarkerStep(env, objectsDoneMarkerStep(10001, digest), objectsDoneMarkerStatus)
	require.NoError(t, loadErr)
	require.Nil(t, doneRec, "挂载漂移失败不得写 objects-done 标记")
}

func TestT26M1EmptyLocalBaseFailsFirstRound(t *testing.T) {
	t.Run("empty-base-without-10024-fails", func(t *testing.T) {
		te, _ := t26LocalOnlyFixture(t)
		env := te.env
		markT18Prerequisites(t, env)
		require.NoError(t, os.MkdirAll(te.localBase, 0o755))
		entries, readErr := os.ReadDir(te.localBase)
		require.NoError(t, readErr)
		require.Empty(t, entries, "夹具：local base 必须为空且无 10024")

		env.ConfirmStorage = "local"
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"首轮 local base 为空且无 <base>/10024 必须 FAIL（防镜像预建空 /data/files 被当真实卷）")
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"[dry-run gate]"},
			[]string{"根目录", "base", "本地存储"},
			[]string{"空", "empty", "10024", "未挂载", "挂载"}),
			"dry-run gate 必须指出 local base 为空/缺少 10024（疑似未挂载真实卷）；实际输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = "local"
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "首轮空 local base 时 apply 必须拒绝零删除")
		require.True(t,
			t26ContainsAny(err.Error(), "空", "empty", "10024", "挂载", "根目录", "base"),
			"apply 错误必须指出空 base/未挂载；实际：%v", err)
		require.True(t, t26r4HasNextStepHint(err.Error()),
			"空 base/未挂载类错误必须给出下一步指引；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
	})

	t.Run("base-with-10024-is-allowed", func(t *testing.T) {
		te, _ := t26LocalOnlyFixture(t)
		env := te.env
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10024/keep.txt", "protected")
		env.ConfirmStorage = "local"
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"base 非空/含 10024 时首轮不应因空 base 门禁失败；实际输出：\n%s", out)
	})
}

func TestT26M2StorageBackendIDMustMatchStore(t *testing.T) {
	t.Run("same-bucket-different-id-or-provider-mismatch-is-invalid", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		// 已软删的旧 MinIO 后端：bucket 名相同，但不在目标空间 Stores 里。
		// 用 .invalid 保留域避免短名解析到生产 MinIO。
		t26SeedBackend(t, env, "sb-old-minio", 10001, "minio",
			t26MinioConfig(t, "old-minio.invalid:9000", t26MinioBucket, ""))
		require.NoError(t, env.DB.Exec(
			"UPDATE storage_backends SET deleted_at = '2026-01-01 00:00:00' "+
				"WHERE id = 'sb-old-minio'").Error)

		t26WriteFile(t, te.localBase, "10001/keep.txt", "local-keep")
		insertKnowledgePath(t, env, "kGoodLocal", 10001, kbID, "local://10001/keep.txt", false)
		te.s3.put("10001/kb/old.txt", "old-remote")
		te.s3.put("10001/kb/x.txt", "remote")
		te.s3.put("10001/kb/y.txt", "remote")
		insertKnowledgePath(t, env, "kOldID", 10001, kbID,
			"storage://sb-old-minio/minio://"+t26MinioBucket+"/10001/kb/old.txt", false)
		insertKnowledgePath(t, env, "kWrongBucket", 10001, kbID,
			"storage://sb-10001-minio/minio://other-bucket/10001/kb/x.txt", false)
		insertKnowledgePath(t, env, "kWrongProvider", 10001, kbID,
			"storage://sb-10001-local/minio://"+t26MinioBucket+"/10001/kb/y.txt", false)

		env.ConfirmStorage = te.minioHost
		result, _ := t26DryRun(t, te)
		require.EqualValues(t, 3, result.Counts["objects_invalid_paths"],
			"storage://<id>/ 的 BackendID 必须与 Stores 中 store 的 id+provider+bucket 匹配；"+
				"旧软删 id、bucket 不匹配、provider 不匹配都必须计为非法")
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"BackendID 不匹配必须让 dry-run gate FAIL")

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "storage:// BackendID 不匹配必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "keep.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "local-keep", string(data))
		for _, key := range []string{"10001/kb/old.txt", "10001/kb/x.txt", "10001/kb/y.txt"} {
			require.True(t, te.s3.has(key), "拒绝时 MinIO 对象 %s 必须保留", key)
		}
	})

	t.Run("matching-id-provider-bucket-is-valid", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/kb/local.txt", "local")
		te.s3.put("10001/kb/m.txt", "remote")
		insertKnowledgePath(t, env, "kStorageMinio", 10001, kbID,
			"storage://sb-10001-minio/minio://"+t26MinioBucket+"/10001/kb/m.txt", false)
		insertKnowledgePath(t, env, "kStorageLocal", 10001, kbID,
			"storage://sb-10001-local/local://10001/kb/local.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["objects_invalid_paths"],
			"id+provider+bucket 均匹配的 storage:// 记录必须合法；输出：\n%s", out)
		require.Zero(t, result.Counts["objects_unrecognized"])
		require.Zero(t, result.Counts["dry_run_gate_failures"])

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err, "id+provider+bucket 匹配的 storage:// 包裹路径应可删除")
		require.Zero(t, tenantCount(t, env, 10001))
		require.False(t, te.s3.has("10001/kb/m.txt"))
		_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
		require.True(t, os.IsNotExist(statErr))
	})
}

func TestT26NM4DryRunShowsMarkerStateAndExemptedMissing(t *testing.T) {
	t.Run("objects-started-shows-state-and-exempted-missing", func(t *testing.T) {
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
		require.NoError(t, os.Chmod(locked, 0o755))
		_, statErr := os.Stat(filepath.Join(te.localBase, "10001", "kb2", "b.txt"))
		require.True(t, os.IsNotExist(statErr), "首轮必须已删掉 kb2/b.txt（中途失败）")

		env.DryRun = true
		buf := &strings.Builder{}
		env.Out = buf
		result, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err)
		require.EqualValues(t, 1, result.Counts["objects_local_active_missing"],
			"重跑 dry-run 必须统计 active 缺失 1 条（kB）")
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"同空间同指纹 marker 豁免后 dry-run gate 应通过")
		out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"10001"},
			[]string{"objects-started", "objects_started", "已开始", "started"}),
			"dry-run 必须逐空间显示 objects-started/已开始状态；实际输出：\n%s", out)
		require.True(t, t26r4HasLineMatching(out,
			regexp.MustCompile(`(?i)(豁免|exempt)[^0-9]{0,12}1|1[^0-9]{0,12}(豁免|exempt)`),
			[]string{"10001"},
			[]string{"缺失", "active", "missing"},
			[]string{"豁免", "exempt"}),
			"dry-run 必须显示被豁免的 active 缺失 1 条（与 objects_local_active_missing 对账）；实际输出：\n%s", out)
	})

	t.Run("objects-done-shows-completed-state", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedMixedFixture(t, te)
		markT18Prerequisites(t, env)
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		digest := env.ConfirmTenants
		require.NoError(t, env.DB.Exec(
			"CREATE TRIGGER t26r4_abort_tenant_delete BEFORE DELETE ON tenants "+
				"WHEN OLD.id = 10001 BEGIN SELECT RAISE(ABORT, 'injected db failure'); END").Error)
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "首轮对象阶段完成、DB 阶段失败")
		require.NoError(t, env.DB.Exec("DROP TRIGGER t26r4_abort_tenant_delete").Error)
		doneRec, loadErr := loadMarkerStep(env, objectsDoneMarkerStep(10001, digest), objectsDoneMarkerStatus)
		require.NoError(t, loadErr)
		require.NotNil(t, doneRec, "夹具：对象阶段完成后应存在 objects-done 标记")

		env.DryRun = true
		buf := &strings.Builder{}
		env.Out = buf
		result, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err)
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"objects-done 空间重跑 dry-run 不应因对象阶段门禁失败")
		out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"10001"},
			[]string{"objects-done", "objects_done", "对象阶段已完成", "对象阶段完成"}),
			"dry-run 必须逐空间显示 objects-done/对象阶段已完成状态；实际输出：\n%s", out)
	})
}

func TestT26NM5ErrorsGiveNextStepAndLocateInvalidPaths(t *testing.T) {
	t.Run("active-missing-has-next-step", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		kbID := t26SeedMixedFixture(t, te)
		markT18Prerequisites(t, env)
		insertKnowledgePath(t, env, "kActiveMissing", 10001, kbID,
			"local://10001/kb/missing-active.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r4HasGateFailureLine(out,
			[]string{"active", "缺失", "missing"}),
			"active 缺失的 dry-run gate 报错必须给出下一步指引；实际输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err)
		require.True(t, t26ContainsAny(err.Error(), "active", "缺失", "missing"),
			"错误必须指向 active 缺失；实际：%v", err)
		require.True(t, t26r4HasNextStepHint(err.Error()),
			"active 缺失报错必须包含下一步指引；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "kb", "a.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "local-a", string(data))
		require.True(t, te.s3.has("10001/kb/m.txt"))
	})

	t.Run("local-base-unavailable-has-next-step", func(t *testing.T) {
		te, _ := t26LocalOnlyFixture(t)
		env := te.env
		markT18Prerequisites(t, env)
		_, statErr := os.Stat(te.localBase)
		require.True(t, os.IsNotExist(statErr), "夹具：local base 应不存在")

		env.ConfirmStorage = "local"
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r4HasGateFailureLine(out,
			[]string{"根目录", "base", "本地存储", "不可用"}),
			"本地存储根目录不可用的 gate 报错必须给出下一步指引；实际输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = "local"
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err)
		require.True(t, t26ContainsAny(err.Error(), "根目录", "base", "本地存储", "不可用"),
			"错误必须指向本地存储根目录不可用；实际：%v", err)
		require.True(t, t26r4HasNextStepHint(err.Error()),
			"根目录不可用报错必须包含下一步指引；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
	})

	t.Run("permission-walk-error-has-next-step", func(t *testing.T) {
		te, kbID := t26LocalOnlyFixture(t)
		env := te.env
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/only.txt", "x")
		insertKnowledgePath(t, env, "kOnly", 10001, kbID, "local://10001/only.txt", false)
		locked := filepath.Join(te.localBase, "10001")
		require.NoError(t, os.Chmod(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

		env.ConfirmStorage = "local"
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r4HasGateFailureLine(out,
			[]string{"权限", "permission", "遍历", "walk", "不可读"}),
			"权限/遍历错误的 gate 报错必须给出下一步指引；实际输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = "local"
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err)
		require.True(t, t26ContainsAny(err.Error(),
			"权限", "permission", "遍历", "walk", "不可读"),
			"错误必须指向权限/遍历失败；实际：%v", err)
		require.True(t, t26r4HasNextStepHint(err.Error()),
			"权限类报错必须包含下一步指引；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
	})

	t.Run("invalid-paths-locate-space-and-print-samples", func(t *testing.T) {
		te := newT26TestEnv(t, 10001, 10022)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kb01 := t26SeedTargetKB(t, te, 10001, "local")
		kb22 := t26SeedTargetKB(t, te, 10022, "minio")
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/ok.txt", "ok")
		insertKnowledgePath(t, env, "kGood", 10001, kb01, "local://10001/ok.txt", false)
		insertKnowledgePath(t, env, "aBad1", 10001, kb01,
			"local://10001/../10001x/escape.txt", false)
		insertKnowledgePath(t, env, "aBad2", 10001, kb01,
			"local:///etc/passwd", false)
		insertKnowledgePath(t, env, "aBad3", 10001, kb01,
			"minio://other-bucket/10001/kb/x.txt", false)
		insertKnowledgePath(t, env, "zBad22", 10022, kb22,
			"minio://"+t26MinioBucket+"/10022x/x.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, 4, result.Counts["objects_invalid_paths"])
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r4HasLineMatching(out,
			regexp.MustCompile(`(?i)(invalid|非法)[^0-9]{0,12}3|3[^0-9]{0,12}(invalid|非法)`),
			[]string{"10001"}),
			"dry-run 必须逐空间输出空间 10001 的 invalid=3；实际输出：\n%s", out)
		require.True(t, t26r4HasLineMatching(out,
			regexp.MustCompile(`(?i)(invalid|非法)[^0-9]{0,12}1|1[^0-9]{0,12}(invalid|非法)`),
			[]string{"10022"}),
			"dry-run 必须逐空间输出空间 10022 的 invalid=1；实际输出：\n%s", out)
		for _, sample := range []struct{ id, scheme string }{
			{"aBad1", "local"}, {"aBad2", "local"}, {"aBad3", "minio"},
		} {
			require.True(t, t26r4HasLineWithGroups(out,
				[]string{sample.id}, []string{"knowledges"}, []string{sample.scheme}),
				"非法路径样例必须包含表名/记录 id/scheme（knowledges/%s/%s）；实际输出：\n%s",
				sample.id, sample.scheme, out)
		}
		require.NotContains(t, out, te.root, "样例不得打印完整本地根路径")

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "非法路径必须拒绝 apply")
		require.True(t, t26ContainsAny(err.Error(), "10001"),
			"非法路径 gate 报错必须定位到空间 10001；实际：%v", err)
		require.True(t, t26ContainsAny(err.Error(), "非法", "invalid", "路径"),
			"错误必须指向非法路径；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
		require.EqualValues(t, 1, tenantCount(t, env, 10022))
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "ok.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "ok", string(data))
	})
}

func TestT26L1NoSuchBucketIsErrorNotCleaned(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	markT18Prerequisites(t, env)

	// fake S3 只服务 weknora；把目标空间的 minio store 与记录都指向不存在的 bucket。
	t26UpdateBackendConfig(t, env, "sb-10001-minio",
		t26MinioConfig(t, te.minioHost, "missing-bucket", ""))
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "sibling")
	insertKnowledgePath(t, env, "kMissingBucket", 10001, kbID,
		"minio://missing-bucket/10001/kb/m.txt", false)

	env.ConfirmStorage = te.minioHost
	result, out := t26DryRun(t, te)
	require.Positive(t, result.Counts["dry_run_gate_failures"],
		"§14：dry-run 只读探测遇到 NoSuchBucket 必须计入 dry_run_gate_failures；实际输出：\n%s", out)
	require.True(t, t26r6HasGateLineWith(out,
		[]string{"10001"}, []string{"missing-bucket"}, []string{"backend:sb-10001-minio"},
		[]string{"NoSuchBucket", "桶", "不存在"}),
		"dry-run [dry-run gate] 行必须点名空间 10001、bucket missing-bucket、"+
			"来源 backend:sb-10001-minio 与 NoSuchBucket/桶不存在；实际输出：\n%s", out)

	env.DryRun = false
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	digest := env.ConfirmTenants
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "MinIO NoSuchBucket 必须报错，不得当成已清理")
	require.True(t,
		t26ContainsAny(err.Error(), "NoSuchBucket", "bucket", "桶", "不存在", "missing-bucket"),
		"错误必须指出 bucket 不存在/NoSuchBucket；实际：%v", err)
	require.EqualValues(t, 1, tenantCount(t, env, 10001),
		"NoSuchBucket 报错时不得继续删除空间/DB 行")
	require.Positive(t, t26r4Count(t, env,
		"SELECT COUNT(*) FROM knowledges WHERE tenant_id = ?", 10001),
		"NoSuchBucket 报错时不得删除业务行")
	doneRec, loadErr := loadMarkerStep(env, objectsDoneMarkerStep(10001, digest), objectsDoneMarkerStatus)
	require.NoError(t, loadErr)
	require.Nil(t, doneRec, "NoSuchBucket 不得写 objects-done 标记（不能假完成）")
	require.Equal(t, StepStatusFailed, t26FindSubStepStatus(t, env, "delete-tenants:10001"))
	data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001x", "keep.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "sibling", string(data))
}

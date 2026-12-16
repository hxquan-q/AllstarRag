package singletenant

// T26 复审 M1/M6/M8 红测：
// - M1：本空间自有且已纳入 Stores 的 provider（local KB + minio KB）不算 KB 独立存储 override。
// - M6：host 一致性行按空间统计「有远端空间数/总数」并点名纯 local；
//   有 minio:// 记录的空间 host 必须等于 confirm。
// - M8：T16 storageHost 与 T18 host() 统一保留 host:port；指纹不一致报错提示已有
//   marker 的旧指纹，不引导“重新 dry-run 换新指纹”。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestT26M1MixedKBProvidersNotOverride(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedProtectedBasics(t, te)
	kbLocal := t26SeedTargetKB(t, te, 10001, "local")
	kbMinio := "kb-minio"
	insertKnowledgeBase(t, env, kbMinio, 10001, "m1", "m1")
	require.NoError(t, env.DB.Exec(
		"UPDATE knowledge_bases SET storage_backend_id = ?, storage_provider_config = ? WHERE id = ?",
		"sb-10001-minio", `{"provider":"minio"}`, kbMinio).Error)
	markT18Prerequisites(t, env)

	t26WriteFile(t, te.localBase, "10001/kb/l.txt", "local")
	insertKnowledgePath(t, env, "kLocalKB", 10001, kbLocal, "local://10001/kb/l.txt", false)
	insertKnowledgePath(t, env, "kMinioKB", 10001, kbMinio, t26MinioPath(10001, "kb/m.txt"), false)
	te.s3.put("10001/kb/m.txt", "remote")

	env.ConfirmStorage = te.minioHost
	result, out := t26DryRun(t, te)
	require.Zero(t, result.Counts["dry_run_gate_failures"],
		"同空间 local KB + minio KB（均为本空间自有已纳入 Stores）不得被 KB 独立存储门禁拦截")
	require.Zero(t, result.Counts["kb_storage_overrides"],
		"自有 local/minio KB provider 不算 KB 独立存储 override")
	require.NotContains(t, out, "KB 独立存储", "不得报 KB 独立存储门禁")

	env.DryRun = false
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	_, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err, "混合 local+minio KB 的空间应可 apply")
	require.Zero(t, tenantCount(t, env, 10001))
	require.False(t, te.s3.has("10001/kb/m.txt"))
}

func TestT26M6HostConsistencyCountsAndPureLocal(t *testing.T) {
	t.Run("counts-remote-spaces-and-names-pure-local", func(t *testing.T) {
		te := newT26TestEnv(t, 10001, 10022, 10023)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kb01 := t26SeedTargetKB(t, te, 10001, "local")
		kb22 := t26SeedTargetKB(t, te, 10022, "minio")
		kb23 := t26SeedTargetKB(t, te, 10023, "local")
		// 10023 纯 local：移除自带 minio 后端，仅保留 local 后端。
		t26RemoveMinioBackends(t, env, 10023)
		localCfg := fmt.Sprintf(`{"path_prefix":%q}`, t26LocalPathPrefix)
		t26SeedBackend(t, env, "sb-10023-local", 10023, "local", localCfg)
		t26SetDefaultBackend(t, env, 10023, "sb-10023-local")
		markT18Prerequisites(t, env)

		require.NoError(t, os.MkdirAll(te.localBase, 0o755))
		t26WriteFile(t, te.localBase, "10023/l.txt", "local-10023")
		insertKnowledgePath(t, env, "k01M", 10001, kb01, t26MinioPath(10001, "m.txt"), false)
		insertKnowledgePath(t, env, "k22M", 10022, kb22, t26MinioPath(10022, "m.txt"), false)
		insertKnowledgePath(t, env, "k23L", 10023, kb23, "local://10023/l.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26HasLineWithAll(out, "一致", te.minioHost, "2/3", "10023"),
			"host 一致性行必须含 host、有远端空间数/总数 2/3 并点名纯 local 空间 10023；实际输出：\n%s", out)
		require.True(t, t26ContainsAny(out, "纯 local", "纯local"),
			"一致性判定必须明确标注纯 local 空间；实际输出：\n%s", out)
		require.NotContains(t, out, "存储主机不一致")
	})

	t.Run("minio-record-space-host-must-match-confirm", func(t *testing.T) {
		te := newT26TestEnv(t, 10001, 10022)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kb01 := t26SeedTargetKB(t, te, 10001, "local")
		kb22 := t26SeedTargetKB(t, te, 10022, "minio")
		markT18Prerequisites(t, env)
		require.NoError(t, os.MkdirAll(te.localBase, 0o755))
		// 主机必须用本机 fake S3 的地址（127.0.0.1 随机端口），不要写死
		// "minio:9000"：开发机上该短名解析到生产 MinIO（probe 会打过去）。
		// 第二个 fake S3 提供不同的 host:port，制造 host 不一致且探测不连外部。
		otherFake := newT26FakeS3(t, t26MinioBucket)
		otherHost := otherFake.host()
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26MinioConfig(t, te.minioHost, t26MinioBucket, ""))
		t26UpdateBackendConfig(t, env, "sb-10022-minio",
			t26MinioConfig(t, otherHost, t26MinioBucket, ""))
		insertKnowledgePath(t, env, "k01M", 10001, kb01, t26MinioPath(10001, "m.txt"), false)
		insertKnowledgePath(t, env, "k22M", 10022, kb22, t26MinioPath(10022, "m.txt"), false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"有 minio:// 记录的空间 host 与 confirm 不一致必须 FAIL")
		require.True(t, t26HasLineWithAll(out, "不一致", te.minioHost, otherHost),
			"host 一致性行必须显式判定不一致并列出两个 host；实际输出：\n%s", out)
		require.Contains(t, out, "2/2", "不一致判定行也必须给出有远端空间数/总数")
	})
}

func TestT26M8ConfirmStorageHostPortUnified(t *testing.T) {
	backend := types.StorageBackend{
		Provider: "minio",
		// 只用 .test 保留域做字符串比较，不得使用 minio:9000 这类可能解析到生产的主机名。
		Config: types.StorageBackendConfig{Endpoint: "https://minio.test:9000/prefix"},
	}
	require.Equal(t, "minio.test:9000", storageHost(backend),
		"T16 storageHost 必须与 T18 一致保留 host:port，不得去掉端口")
	cfg := objectStoreConfigFromBackend(backend)
	require.Equal(t, "minio.test:9000", cfg.host(),
		"T18 host() 必须保留 host:port")
	require.Equal(t, storageHost(backend), cfg.host(),
		"T16/T18 --confirm-storage host 口径必须统一")
}

func TestT26M8ConfirmMismatchMentionsExistingMarkerFingerprint(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)
	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	oldDigest := env.ConfirmTenants

	locked := filepath.Join(te.localBase, "10001", "res")
	require.NoError(t, os.Chmod(locked, 0o500))
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "空间 10001 删除失败")
	require.NoError(t, os.Chmod(locked, 0o755))

	// 加入 10022 → 新计划指纹 F2；操作员仍用旧 dry-run 指纹 F1。
	seedTenants(t, env.DB, 10022)
	t26SeedBackend(t, env, "sb-10022-minio", 10022, "minio",
		t26MinioConfig(t, te.minioHost, t26MinioBucket, ""))
	t26SetDefaultBackend(t, env, 10022, "sb-10022-minio")
	plan2 := t26PrepareApply(t, te, 0)
	require.NotEqual(t, oldDigest, plan2.Digest)
	env.ConfirmTenants = oldDigest

	_, err = RunDeleteTenants(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), oldDigest,
		"指纹不一致报错必须提示已有 marker 的旧指纹 %s", oldDigest)
	require.True(t, t26ContainsAny(err.Error(), "标记", "marker", "已开始", "已有"),
		"指纹不一致报错必须说明旧指纹已有对象删除标记；实际：%v", err)
	require.NotContains(t, strings.ToLower(err.Error()), "请重新 dry-run",
		"不得引导操作员重新 dry-run 换新指纹")
}

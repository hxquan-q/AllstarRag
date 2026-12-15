package singletenant

// T26 复审 H1/H3/M2/M7 红测：
// - H1：MinIO key 布局是 <tenant>/...（bucket 单独），删除/复检前缀必须是 <tenant>/，
//   不得拼入 backend path_prefix；path_prefix 取空/weknora/foo/bar 前缀都不变。
// - H3：逐条解析 minio://<bucket>/<key>，要求存在 Provider=minio 且 Bucket 相同的 store，
//   且 key 落在整段 <tenant>/ 下；否则非法，apply 拒绝。
// - M2：先解包 storage://<backend-id>/... 再按内层 scheme 分派；未知 scheme/旧绝对路径
//   计入 objects_unrecognized 且 apply 拒绝。
// - M7：dry-run 逐空间输出 local 目录/文件数、minio bucket/前缀/记录数、unrecognized、
//   path_prefix 实际值与“对象存在性未核对”。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26MinioPath(tenantID uint64, rest string) string {
	return "minio://" + t26MinioBucket + "/" + itoaT26(tenantID) + "/" + rest
}

func itoaT26(value uint64) string {
	const digits = "0123456789"
	if value == 0 {
		return "0"
	}
	var buf [20]byte
	index := len(buf)
	for value > 0 {
		index--
		buf[index] = digits[value%10]
		value /= 10
	}
	return string(buf[index:])
}

func t26DryRun(t *testing.T, te *t26TestEnv) (StepResult, string) {
	t.Helper()
	te.env.DryRun = true
	buf := &strings.Builder{}
	te.env.Out = buf
	result, err := RunDeleteTenants(context.Background(), te.env)
	require.NoError(t, err)
	return result, buf.String() + "\n" + strings.Join(result.Notes, "\n")
}

// H1：path_prefix 取空/weknora/foo/bar，删除与复检前缀始终 10001/；兄弟 key 保留；
// dry-run 对账 minio 记录 100% 落在前缀内，并打印每行 path_prefix 实际值。
func TestT26H1MinioPrefixIgnoresBackendPathPrefix(t *testing.T) {
	for _, pathPrefix := range []string{"", "weknora", "foo/bar"} {
		t.Run("path_prefix="+pathPrefix, func(t *testing.T) {
			te := newT26TestEnv(t, 10001)
			env := te.env
			t26SeedMixedFixture(t, te)
			markT18Prerequisites(t, env)
			cfg := t26MinioConfig(t, te.minioHost, t26MinioBucket, pathPrefix)
			t26UpdateBackendConfig(t, env, "sb-10001-minio", cfg)
			t26UpdateBackendConfig(t, env, "sb-10024-minio", cfg)

			result, out := t26DryRun(t, te)
			require.Zero(t, result.Counts["dry_run_gate_failures"],
				"合法 minio://weknora/10001/... 记录不得被误判非法/阻塞")
			require.EqualValues(t, 0, result.Counts["objects_invalid_paths"],
				"minio 记录的 bucket/key 应 100%% 落在删除前缀内")
			display := pathPrefix
			if display == "" {
				display = "(空)"
			}
			require.True(t, t26HasLineWithAll(out,
				"space=10001", "minio_bucket=weknora", "minio_prefix=10001/",
				"minio_path_prefix="+display, "unrecognized=0"),
				"dry-run 必须逐空间输出 minio bucket/前缀/记录与 path_prefix 实际值=%q；实际输出：\n%s",
				display, out)

			env.DryRun = false
			t26PrepareApply(t, te, 0)
			env.ConfirmStorage = te.minioHost
			_, err := RunDeleteTenants(context.Background(), env)
			require.NoError(t, err, "path_prefix=%q 时混合空间应可正常删除", pathPrefix)
			require.Zero(t, tenantCount(t, env, 10001))

			for _, key := range te.s3.keys() {
				require.False(t, strings.HasPrefix(key, "10001/"),
					"MinIO key %s 应已在 10001/ 前缀删除", key)
			}
			for _, key := range []string{
				"10001", "10001x/keep.txt", "100010/keep.txt", "10024/keep.txt",
			} {
				require.True(t, te.s3.has(key),
					"兄弟/无尾斜杠/protected key %s 必须保留（path_prefix=%q）", key, pathPrefix)
			}
			prefixes := te.s3.listPrefixesSeen()
			require.NotEmpty(t, prefixes, "删除/复检必须按前缀列举 MinIO")
			for _, prefix := range prefixes {
				require.Equal(t, "10001/", prefix,
					"MinIO 删除/复检前缀必须是 10001/，不得拼入 path_prefix=%q", pathPrefix)
			}
		})
	}
}

// H3：minio:// 记录逐条校验 bucket/store 与 key 整段前缀；local-only 空间出现 minio
// 记录必须非法并在 apply 拒绝（零删除）。
func TestT26H3MinioRecordValidation(t *testing.T) {
	t.Run("local-only-space-with-minio-record", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		t26RemoveMinioBackends(t, env, 10001)
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/keep.txt", "local-keep")
		insertKnowledgePath(t, env, "kLocal", 10001, kbID, "local://10001/keep.txt", false)
		insertKnowledgePath(t, env, "kMinioNoStore", 10001, kbID,
			t26MinioPath(10001, "kb/x.txt"), false)

		env.ConfirmStorage = "local"
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["objects_invalid_paths"],
			"local-only 空间出现 minio:// 记录且无匹配 store，必须计为非法路径")
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"非法 minio 记录必须让 dry-run gate FAIL")
		require.True(t, t26ContainsAny(out, "minio", "bucket", "非法", "invalid"),
			"dry-run 输出必须指出 minio 记录/缺少匹配 store；实际：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = "local"
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "local-only 空间含 minio:// 记录时 apply 必须拒绝")
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "apply 拒绝必须零删除")
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "keep.txt"))
		require.NoError(t, readErr, "拒绝时本地文件必须保留")
		require.Equal(t, "local-keep", string(data))
	})

	t.Run("bucket-mismatch", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		require.NoError(t, os.MkdirAll(te.localBase, 0o755))
		insertKnowledgePath(t, env, "kBadBucket", 10001, kbID,
			"minio://other-bucket/10001/kb/x.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["objects_invalid_paths"],
			"minio bucket 无 Provider=minio 且 Bucket 相同的 store 时必须计为非法")
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26ContainsAny(out, "bucket", "store", "minio", "非法", "invalid"),
			"输出必须指出 bucket/store 不匹配；实际：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "bucket 不匹配的 minio:// 记录必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
	})

	t.Run("key-outside-tenant-segment", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		require.NoError(t, os.MkdirAll(te.localBase, 0o755))
		badPaths := map[string]string{
			"k10001x":   "minio://" + t26MinioBucket + "/10001x/x.txt",
			"k100010":   "minio://" + t26MinioBucket + "/100010/x.txt",
			"k20001":    "minio://" + t26MinioBucket + "/20001/x.txt",
			"k10001raw": "minio://" + t26MinioBucket + "/10001",
		}
		for id, path := range badPaths {
			insertKnowledgePath(t, env, id, 10001, kbID, path, false)
		}
		for _, key := range []string{"10001x/x.txt", "100010/x.txt", "20001/x.txt"} {
			te.s3.put(key, "remote")
		}

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, len(badPaths), result.Counts["objects_invalid_paths"],
			"key 不在整段 <tenant>/ 下（10001x/100010/20001/无尾斜杠 10001）必须全部计为非法")
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26ContainsAny(out, "10001x", "100010", "前缀", "prefix", "非法", "invalid", "unrecognized"),
			"输出必须提示整段前缀/非法 key；实际：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "key 落在整段 10001/ 之外的记录必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
		for _, key := range []string{"10001x/x.txt", "100010/x.txt", "20001/x.txt"} {
			require.True(t, te.s3.has(key), "拒绝 apply 时兄弟 key %s 必须保留", key)
		}
	})
}

// M7：dry-run 逐空间列 local 目录/文件数、minio bucket/前缀/记录数、unrecognized、
// path_prefix 实际值与整段目录删除范围；按 §14 新口径 dry-run 仅做一次
// maxKeys=1 ListObjects 只读探测（prefix=<tenant>/，零写入）。
func TestT26M7DryRunPerSpaceObjectBreakdown(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, te.env)

	result, out := t26DryRun(t, te)
	require.Zero(t, result.Counts["dry_run_gate_failures"])
	require.EqualValues(t, 0, result.Counts["objects_unrecognized"])
	require.True(t, t26HasLineWithAll(out,
		"space=10001", "local_dirs=3", "local_files=3", "整段目录"),
		"dry-run 必须逐空间列出 local 目录/文件数与整段目录删除范围；实际输出：\n%s", out)
	require.True(t, t26HasLineWithAll(out,
		"space=10001", "minio_bucket=weknora", "minio_prefix=10001/",
		"minio_records=3", "minio_path_prefix=(空)", "unrecognized=0"),
		"dry-run 必须逐空间列出 minio bucket/前缀/记录数/unrecognized；实际输出：\n%s", out)
	// §14：dry-run 只读连接 MinIO；仅 maxKeys=1/prefix=<tenant>/ 的 ListObjects，
	// 不得出现 delete/put 等写操作。
	t26r6AssertProbeRequests(t, te.s3.requestsSeen(), "10001/",
		map[string]string{t26MinioBucket: "minioadmin"})
}

// M2：storage://<backend-id>/... 先解包 id 再按内层 scheme 分派；未知 scheme/旧绝对路径
// 计为 unrecognized 并拒绝 apply。
func TestT26M2SchemeParsing(t *testing.T) {
	t.Run("storage-wrapper-dispatches-inner-scheme", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/kb/slocal.txt", "local")
		insertKnowledgePath(t, env, "kStorageMinio", 10001, kbID,
			"storage://sb-10001-minio/minio://weknora/10001/kb/s.txt", false)
		insertKnowledgePath(t, env, "kStorageLocal", 10001, kbID,
			"storage://sb-10001-local/local://10001/kb/slocal.txt", false)
		te.s3.put("10001/kb/s.txt", "remote")

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"合法 storage://<id>/minio://... 与 storage://<id>/local://... 必须通过")
		require.EqualValues(t, 1, result.Counts["objects_local_active"],
			"storage://<id>/local://... 必须按内层 local scheme 分派")
		require.EqualValues(t, 1, result.Counts["objects_minio_active"],
			"storage://<id>/minio://... 必须按内层 minio scheme 分派")
		require.EqualValues(t, 0, result.Counts["objects_invalid_paths"])
		require.EqualValues(t, 0, result.Counts["objects_unrecognized"])
		require.True(t, t26HasLineWithAll(out, "space=10001", "unrecognized=0"),
			"storage:// 包装路径不得计为 unrecognized；实际输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err)
		require.Zero(t, tenantCount(t, env, 10001))
		require.False(t, te.s3.has("10001/kb/s.txt"), "内层 minio 对象应删除")
		_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
		require.True(t, os.IsNotExist(statErr), "内层 local 目录应删除")
	})

	t.Run("unknown-scheme-and-legacy-absolute-invalid", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		legacyAbs := filepath.Join(te.localBase, "10001", "legacy.txt")
		t26WriteFile(t, te.localBase, "10001/legacy.txt", "legacy")
		insertKnowledgePath(t, env, "kUnknownScheme", 10001, kbID,
			"foo://bucket/10001/x.txt", false)
		insertKnowledgePath(t, env, "kLegacyAbs", 10001, kbID, legacyAbs, false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, 2, result.Counts["objects_unrecognized"],
			"未知 scheme 与旧绝对路径必须计为 unrecognized=2")
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"unrecognized 路径必须让 dry-run gate FAIL")
		require.True(t, t26ContainsAny(out, "unrecognized", "未识别", "foo"),
			"输出必须显式给出 unrecognized/未知 scheme；实际：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "未知 scheme/旧绝对路径必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝时零删除")
		data, readErr := os.ReadFile(legacyAbs)
		require.NoError(t, readErr, "拒绝时旧绝对路径文件必须保留")
		require.Equal(t, "legacy", string(data))
	})
}

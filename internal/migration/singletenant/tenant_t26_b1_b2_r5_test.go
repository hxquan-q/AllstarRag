package singletenant

// T26 r5 红测（T26.md §13）：
// - B1：env 默认 minio store 仅在空间存在 bucket==env MINIO_BUCKET_NAME 且 host 与
//   env MINIO_ENDPOINT 一致的 minio:// 记录时补入该空间 Stores；删除按 <tenant>/ 前缀
//   覆盖自有 images 桶与环境默认 weknora 桶；不能无条件给所有空间并入；
//   dry-run 逐空间输出 env 默认 store 已纳入/未纳入（原因）。
// - B2：resource://<id> 归已知非对象 scheme，不计 objects_unrecognized，单独计数
//   objects_resource_refs；apply 不因此拒绝；未知 scheme/旧绝对路径仍 unrecognized。

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

const t26r5ImagesBucket = "images"

func t26r5SetEnvMinio(t *testing.T, endpoint, bucket string) {
	t.Helper()
	t.Setenv("STORAGE_TYPE", "minio")
	t.Setenv("MINIO_ENDPOINT", endpoint)
	t.Setenv("MINIO_BUCKET_NAME", bucket)
	t.Setenv("MINIO_ACCESS_KEY_ID", "minioadmin")
	t.Setenv("MINIO_SECRET_ACCESS_KEY", "minioadmin")
	t.Setenv("MINIO_USE_SSL", "false")
}

func t26r5AssertEnvStoreStatus(
	t *testing.T, out string, space uint64, included bool, reasonGroups ...[]string,
) {
	t.Helper()
	spaceToken := strconv.FormatUint(space, 10)
	groups := [][]string{
		{spaceToken},
		{"env", "环境默认", "env默认", "默认 store", "默认store", "默认存储"},
	}
	status := "已纳入"
	if included {
		groups = append(groups, []string{"已纳入", "included"})
	} else {
		status = "未纳入"
		groups = append(groups, []string{"未纳入", "not included", "excluded"})
		if len(reasonGroups) > 0 {
			groups = append(groups, reasonGroups...)
		} else {
			groups = append(groups, []string{
				"原因", "无", "没有", "缺少", "不匹配", "未匹配", "不一致",
				"host", "bucket", "记录", "未引用", "不含",
			})
		}
	}
	require.True(t, t26r4HasLineWithGroups(out, groups...),
		"dry-run 必须逐空间输出 env 默认 store %s（含原因）；space=%d；实际输出：\n%s",
		status, space, out)
}

func TestT26B1EnvDefaultMinioStoreIncluded(t *testing.T) {
	t.Run("own-images-plus-env-weknora-records-included-and-purged", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26r5SetEnvMinio(t, te.minioHost, t26MinioBucket)
		te.s3.addBucket(t26r5ImagesBucket)
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26MinioConfig(t, te.minioHost, t26r5ImagesBucket, ""))
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sibling")

		for _, item := range []struct{ bucket, key, content string }{
			{t26r5ImagesBucket, "10001/kb/img.txt", "img"},
			{t26r5ImagesBucket, "10001/res/r.bin", "res"},
			{t26r5ImagesBucket, "10001x/keep.txt", "sibling-img"},
			{t26r5ImagesBucket, "100010/keep.txt", "sibling-img-2"},
			{t26MinioBucket, "10001/kb/doc.txt", "doc"},
			{t26MinioBucket, "10001x/keep.txt", "sibling-env"},
			{t26MinioBucket, "10024/keep.txt", "protected"},
		} {
			te.s3.putInBucket(item.bucket, item.key, item.content)
		}
		insertKnowledgePath(t, env, "kImg", 10001, kbID,
			"minio://"+t26r5ImagesBucket+"/10001/kb/img.txt", false)
		insertKnowledgePath(t, env, "kEnv", 10001, kbID,
			"minio://"+t26MinioBucket+"/10001/kb/doc.txt", false)
		t26InsertResource(t, env, "rImg", 10001, "minio",
			"minio://"+t26r5ImagesBucket+"/10001/res/r.bin", "res", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["objects_invalid_paths"],
			"自有无匹配 store 的 minio://weknora/... 必须通过 env 默认 store 纳入后合法")
		require.Zero(t, result.Counts["objects_unrecognized"])
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"env 默认 store 纳入后 dry-run gate 应通过；输出：\n%s", out)
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"space=10001"}, []string{"minio_bucket=" + t26r5ImagesBucket}),
			"dry-run 逐空间必须输出自有 images bucket；输出：\n%s", out)
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"space=10001"}, []string{"minio_bucket=" + t26MinioBucket}),
			"dry-run 逐空间必须输出纳入后的 env weknora bucket；输出：\n%s", out)
		t26r5AssertEnvStoreStatus(t, out, 10001, true)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err, "包含 env 默认 store 的空间应可 apply 删除")
		require.Zero(t, tenantCount(t, env, 10001))

		for _, key := range []string{"10001/kb/img.txt", "10001/res/r.bin"} {
			require.False(t, te.s3.hasInBucket(t26r5ImagesBucket, key),
				"images 桶 %s 应按 10001/ 前缀删除", key)
		}
		require.True(t, te.s3.hasInBucket(t26r5ImagesBucket, "10001x/keep.txt"),
			"images 桶兄弟 10001x/ 必须保留")
		require.True(t, te.s3.hasInBucket(t26r5ImagesBucket, "100010/keep.txt"),
			"images 桶兄弟 100010/ 必须保留")
		require.False(t, te.s3.hasInBucket(t26MinioBucket, "10001/kb/doc.txt"),
			"weknora 桶 10001/ 前缀应按 env 默认 store 删除")
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10001x/keep.txt"),
			"weknora 桶兄弟 10001x/ 必须保留")
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10024/keep.txt"),
			"weknora 桶保护对象 10024/ 必须保留")
	})

	t.Run("space-without-weknora-record-must-not-include-env-store", func(t *testing.T) {
		te := newT26TestEnv(t, 10022)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10022, "minio")
		markT18Prerequisites(t, env)
		t26r5SetEnvMinio(t, te.minioHost, t26MinioBucket)
		te.s3.addBucket(t26r5ImagesBucket)
		t26UpdateBackendConfig(t, env, "sb-10022-minio",
			t26MinioConfig(t, te.minioHost, t26r5ImagesBucket, ""))
		te.s3.putInBucket(t26r5ImagesBucket, "10022/kb/doc.txt", "doc")
		te.s3.putInBucket(t26r5ImagesBucket, "10022x/keep.txt", "sibling")
		te.s3.putInBucket(t26MinioBucket, "10022/should-remain.txt", "must-keep")
		insertKnowledgePath(t, env, "kOnlyImages", 10022, kbID,
			"minio://"+t26r5ImagesBucket+"/10022/kb/doc.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["objects_invalid_paths"])
		require.Zero(t, result.Counts["objects_unrecognized"])
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"空间无 weknora 桶记录时不应因未并入 env store 失败；输出：\n%s", out)
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"space=10022"}, []string{"minio_bucket=" + t26r5ImagesBucket}),
			"dry-run 逐空间必须输出自有 images bucket；输出：\n%s", out)
		require.False(t, t26r4HasLineWithGroups(out,
			[]string{"space=10022"}, []string{"minio_bucket=" + t26MinioBucket}),
			"空间没有任何 weknora 桶记录时不得无条件并入 env 默认 store；输出：\n%s", out)
		t26r5AssertEnvStoreStatus(t, out, 10022, false)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err)
		require.Zero(t, tenantCount(t, env, 10022))
		require.False(t, te.s3.hasInBucket(t26r5ImagesBucket, "10022/kb/doc.txt"),
			"自有 images 桶目标前缀应删除")
		require.True(t, te.s3.hasInBucket(t26r5ImagesBucket, "10022x/keep.txt"),
			"images 桶兄弟应保留")
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10022/should-remain.txt"),
			"env weknora 桶不应被并入该空间 Stores，对象必须保留")
	})

	t.Run("bucket-not-own-and-not-env-default-still-invalid", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26r5SetEnvMinio(t, te.minioHost, t26MinioBucket)
		te.s3.addBucket(t26r5ImagesBucket)
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26MinioConfig(t, te.minioHost, t26r5ImagesBucket, ""))
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sibling")
		te.s3.putInBucket(t26r5ImagesBucket, "10001/kb/img.txt", "img")
		te.s3.putInBucket(t26MinioBucket, "10001/kb/doc.txt", "doc")

		insertKnowledgePath(t, env, "kImg", 10001, kbID,
			"minio://"+t26r5ImagesBucket+"/10001/kb/img.txt", false)
		insertKnowledgePath(t, env, "kEnv", 10001, kbID,
			"minio://"+t26MinioBucket+"/10001/kb/doc.txt", false)
		insertKnowledgePath(t, env, "kOtherBucket", 10001, kbID,
			"minio://other-bucket/10001/kb/bad.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, 1, result.Counts["objects_invalid_paths"],
			"bucket 既非自有也非 env 默认的记录必须仍判非法")
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		t26r5AssertEnvStoreStatus(t, out, 10001, true)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "非法 bucket 记录必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
		require.True(t, te.s3.hasInBucket(t26r5ImagesBucket, "10001/kb/img.txt"))
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10001/kb/doc.txt"))
	})

	t.Run("env-host-mismatch-still-invalid-and-not-merged", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		te.s3.addBucket(t26r5ImagesBucket)
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26MinioConfig(t, te.minioHost, t26r5ImagesBucket, ""))
		t26r5SetEnvMinio(t, "other-minio.invalid:9000", t26MinioBucket)
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sibling")
		te.s3.putInBucket(t26r5ImagesBucket, "10001/kb/img.txt", "img")
		te.s3.putInBucket(t26MinioBucket, "10001/kb/env.txt", "env")

		insertKnowledgePath(t, env, "kImg", 10001, kbID,
			"minio://"+t26r5ImagesBucket+"/10001/kb/img.txt", false)
		insertKnowledgePath(t, env, "kEnvHostMismatch", 10001, kbID,
			"minio://"+t26MinioBucket+"/10001/kb/env.txt", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["objects_invalid_paths"],
			"env 默认 store host 与空间/确认 host 不一致时 bucket=weknora 记录仍必须判非法")
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"10001"},
			[]string{"env", "环境默认", "env默认", "默认 store", "默认store", "默认存储"},
			[]string{"未纳入", "not included", "excluded"},
			[]string{"host", "主机", "endpoint", "不一致", "不匹配"}),
			"env host 不一致时 dry-run 必须输出未纳入及 host 原因；输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "env host 不一致的记录必须拒绝 apply")
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
		require.True(t, te.s3.hasInBucket(t26r5ImagesBucket, "10001/kb/img.txt"))
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10001/kb/env.txt"))
	})
}

func TestT26B2ResourceSchemeKnownNonObject(t *testing.T) {
	t.Run("resource-refs-counted-separately-and-apply-allowed", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/ok.txt", "ok")
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "sibling")
		insertKnowledgePath(t, env, "kLocal", 10001, kbID, "local://10001/ok.txt", false)
		insertKnowledgePath(t, env, "kRes1", 10001, kbID, "resource://res-1", false)
		insertKnowledgePath(t, env, "kRes2", 10001, kbID, "resource://res-2", false)
		t26InsertResource(t, env, "rRes3", 10001, "resource", "resource://res-3", "res3", false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, 3, result.Counts["objects_resource_refs"],
			"resource://<id> 记录必须单独计数 objects_resource_refs=3")
		require.Zero(t, result.Counts["objects_unrecognized"],
			"resource:// 不得再计入 objects_unrecognized")
		require.Zero(t, result.Counts["objects_invalid_paths"])
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"resource:// 记录不得让 dry-run gate 失败；输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err, "resource:// 记录不得导致 apply 拒绝")
		require.Zero(t, tenantCount(t, env, 10001))
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001x", "keep.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "sibling", string(data))
	})

	t.Run("unknown-scheme-and-legacy-absolute-still-unrecognized", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		markT18Prerequisites(t, env)
		t26WriteFile(t, te.localBase, "10001/ok.txt", "ok")
		insertKnowledgePath(t, env, "kLocal", 10001, kbID, "local://10001/ok.txt", false)
		insertKnowledgePath(t, env, "kRes1", 10001, kbID, "resource://res-1", false)
		insertKnowledgePath(t, env, "kUnknown", 10001, kbID,
			"foo://bucket/10001/x.txt", false)
		legacyAbs := filepath.Join(te.root, "legacy-10001.txt")
		insertKnowledgePath(t, env, "kLegacyAbs", 10001, kbID, legacyAbs, false)

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.EqualValues(t, 1, result.Counts["objects_resource_refs"],
			"仅 resource:// 计入 objects_resource_refs")
		require.EqualValues(t, 2, result.Counts["objects_unrecognized"],
			"未知 scheme 与旧绝对路径仍必须计入 objects_unrecognized")
		require.Zero(t, result.Counts["objects_invalid_paths"])
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.NotContains(t, out, te.root, "dry-run 样例不得打印完整本地根路径")

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "未知 scheme/旧绝对路径必须拒绝 apply")
		require.True(t, t26ContainsAny(err.Error(), "未识别", "unrecognized"),
			"错误必须指向未识别对象路径；实际：%v", err)
		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001", "ok.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "ok", string(data))
	})
}

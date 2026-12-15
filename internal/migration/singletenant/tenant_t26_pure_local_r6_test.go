package singletenant

// T26 纯 local 空间 + env 默认桶裸记录（监管者 2026-12-16 裁决）：
// 纯 local 空间没有任何自有 MinIO store 时，只要配置了 env MINIO_BUCKET_NAME/
// MINIO_ENDPOINT 且存在裸 minio://<env bucket>/<tenant>/... 记录，仍按 B1 纳入
// env 默认 store；--confirm-storage 与 env host 一致则正常删除 env 桶 <tenant>/ 前缀，
// 不一致则 apply 拒绝且零删除。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26r6SetEnvMinioVars(t *testing.T, endpoint, bucket string) {
	t.Helper()
	t.Setenv("MINIO_ENDPOINT", endpoint)
	t.Setenv("MINIO_BUCKET_NAME", bucket)
	t.Setenv("MINIO_ACCESS_KEY_ID", "minioadmin")
	t.Setenv("MINIO_SECRET_ACCESS_KEY", "minioadmin")
	t.Setenv("MINIO_USE_SSL", "false")
}

// t26r6PureLocalFixture 造一个纯 local 空间（10001 删除自有 minio 后端），
// 同时配置 env 默认桶并写入一条裸 minio://weknora/10001/... 记录。
func t26r6PureLocalFixture(t *testing.T) *t26TestEnv {
	t.Helper()
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26RemoveMinioBackends(t, env, 10001)
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	markT18Prerequisites(t, env)
	t26r6SetEnvMinioVars(t, te.minioHost, t26MinioBucket)

	t26WriteFile(t, te.localBase, "10001/kb/local.txt", "local-doc")
	t26WriteFile(t, te.localBase, "10001x/local-keep.txt", "local-sibling")
	insertKnowledgePath(t, env, "kLocal", 10001, kbID, "local://10001/kb/local.txt", false)

	te.s3.putInBucket(t26MinioBucket, "10001/kb/doc.txt", "env-doc")
	te.s3.putInBucket(t26MinioBucket, "10001x/keep.txt", "env-sibling")
	te.s3.putInBucket(t26MinioBucket, "10024/keep.txt", "env-protected")
	insertKnowledgePath(t, env, "kEnvBare", 10001, kbID,
		"minio://"+t26MinioBucket+"/10001/kb/doc.txt", false)
	return te
}

func TestT26PureLocalEnvDefaultStorePaired(t *testing.T) {
	t.Run("positive-env-store-included-and-deletes-env-prefix-only", func(t *testing.T) {
		te := t26r6PureLocalFixture(t)
		env := te.env

		env.ConfirmStorage = te.minioHost
		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["objects_invalid_paths"],
			"纯 local 空间 + env 默认桶裸记录不得判非法；输出：\n%s", out)
		require.Zero(t, result.Counts["objects_unrecognized"])
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"--confirm-storage 与 env host 一致时 dry-run gate 应通过；输出：\n%s", out)
		t26r5AssertEnvStoreStatus(t, out, 10001, true)
		require.True(t, t26r4HasLineWithGroups(out,
			[]string{"space=10001"}, []string{"minio_bucket=" + t26MinioBucket}),
			"dry-run 逐空间必须输出纳入后的 env weknora bucket；输出：\n%s", out)

		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = te.minioHost
		_, err := RunDeleteTenants(context.Background(), env)
		require.NoError(t, err, "纯 local 空间 + env 默认桶记录应可 apply")
		require.Zero(t, tenantCount(t, env, 10001))

		require.False(t, te.s3.hasInBucket(t26MinioBucket, "10001/kb/doc.txt"),
			"env 桶 10001/ 前缀必须删除")
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10001x/keep.txt"),
			"env 桶兄弟 10001x/ 必须保留")
		require.True(t, te.s3.hasInBucket(t26MinioBucket, "10024/keep.txt"),
			"env 桶保护对象 10024/ 必须保留")

		_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
		require.True(t, os.IsNotExist(statErr), "local 仍按本地规则删除 <base>/10001 整段目录")
		data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001x", "local-keep.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "local-sibling", string(data), "local 兄弟目录必须保留")
	})

	t.Run("negative-confirm-storage-mismatch-rejects-zero-deletion", func(t *testing.T) {
		te := t26r6PureLocalFixture(t)
		env := te.env
		env.ConfirmStorage = "other-confirm-host:9000"
		env.DryRun = false
		t26PrepareApply(t, te, 0)
		env.ConfirmStorage = "other-confirm-host:9000"

		countsBefore := t26r4EntryCounts(t, env)
		keysBefore := te.s3.keys()
		localFile := filepath.Join(te.localBase, "10001", "kb", "local.txt")
		contentBefore, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)

		_, err := RunDeleteTenants(context.Background(), env)
		require.Error(t, err, "env MINIO_ENDPOINT 与 --confirm-storage host 不一致时 apply 必须拒绝")
		require.True(t,
			t26ContainsAny(err.Error(), "存储确认", "confirm-storage", "确认值", "host", "不一致"),
			"错误必须指向 confirm-storage/host 不一致；实际：%v", err)

		require.EqualValues(t, 1, tenantCount(t, env, 10001), "拒绝必须零删除")
		require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
			"拒绝时业务行/审计行必须保持不变")
		require.Equal(t, keysBefore, te.s3.keys(),
			"拒绝时 env 桶目标/兄弟/保护对象必须全部保留")
		contentAfter, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)
		require.Equal(t, string(contentBefore), string(contentAfter),
			"拒绝时本地文件必须保留")
	})
}

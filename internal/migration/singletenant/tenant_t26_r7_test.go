package singletenant

// T26 r7 §15 红测：
// - R7-1：Registry.Run 入口轻量认证探测跳过同指纹/同清单已有 objects-done marker 的空间
//   （仅 SELECT、steps 表不存在按无标记处理且不得建表）；其余空间仍探测，失败仍拒绝。
// - R7-2：dry-run 与 apply 入口逐 store 输出 [storage-auth] 结果行：
//   PASS / FAIL(reason=认证|bucket不存在|连接) / SKIP(reason=objects-done)；
//   同空间多 bucket 各一行；有 2 条其他待清理门禁时 PASS 行仍在；失败 store 只有 FAIL 行。

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26r7HasStorageAuthLine(out, space, bucket, source, result, reason string) bool {
	return t26r4HasLine(out, func(line string) bool {
		if !strings.Contains(line, "[storage-auth]") {
			return false
		}
		for _, token := range []string{
			"space=" + space,
			"bucket=" + bucket,
			"source=" + source,
			"result=" + result,
		} {
			if !strings.Contains(line, token) {
				return false
			}
		}
		if reason != "" {
			if !strings.Contains(line, "reason=") || !strings.Contains(line, "reason="+reason) {
				return false
			}
		}
		return true
	})
}

func t26r7RequestsForBucket(reqs []t26S3Request, bucket string) []t26S3Request {
	var out []t26S3Request
	for _, req := range reqs {
		if req.Bucket == bucket {
			out = append(out, req)
		}
	}
	return out
}

func t26r7ProbeRequestsForBucket(
	reqs []t26S3Request, bucket, prefix, accessKey string,
) int {
	count := 0
	for _, req := range reqs {
		if req.Bucket != bucket || req.Method != http.MethodGet || req.IsLocation {
			continue
		}
		if req.Key != "" || req.MaxKeys != "1" || req.Prefix != prefix {
			continue
		}
		if accessKey != "" && req.AccessKey != accessKey {
			continue
		}
		count++
	}
	return count
}

// t26r7TwoSpaceFixture 构造纯 minio 两空间夹具（10001=a-bucket/坏凭据，10002=b-bucket/好凭据）。
func t26r7TwoSpaceFixture(t *testing.T) *t26TestEnv {
	t.Helper()
	te := newT26TestEnv(t, 10001, 10002)
	env := te.env
	t26r6ClearEnvMinio(t)
	require.NoError(t, env.DB.Exec(
		"DELETE FROM storage_backends WHERE tenant_id = ? AND provider = 'local'", 10001).Error)
	t26SetDefaultBackend(t, env, 10001, "sb-10001-minio")
	t26SeedProtectedBasics(t, te)
	markT18Prerequisites(t, env)
	te.s3.addBucket("a-bucket")
	te.s3.addBucket("b-bucket")
	t26UpdateBackendConfig(t, env, "sb-10001-minio",
		t26r6MinioConfig(t, te.minioHost, "a-bucket", "bad-key", "bad-secret"))
	t26UpdateBackendConfig(t, env, "sb-10002-minio",
		t26r6MinioConfig(t, te.minioHost, "b-bucket", "good-key", "good-secret"))
	return te
}

func TestT26R7ObjectsDoneEntrySkip(t *testing.T) {
	t.Run("positive-done-space-skipped-pending-space-probed-and-apply-completes", func(t *testing.T) {
		te := t26r7TwoSpaceFixture(t)
		env := te.env
		te.s3.requireAccessKeys("good-key", "env-key")
		// B(10002) 同时有自有 b-bucket 与 B1 env 默认 weknora 桶，验证多 bucket 逐行 PASS。
		t26r6SetEnvMinioCreds(t, te.minioHost, t26MinioBucket, "env-key", "env-secret")
		kb02 := t26SeedTargetKB(t, te, 10002, "minio")
		te.s3.putInBucket("b-bucket", "10002/kb/obj.txt", "obj")
		te.s3.putInBucket(t26MinioBucket, "10002/kb/doc.txt", "doc")
		insertKnowledgePath(t, env, "k02Env", 10002, kb02,
			"minio://"+t26MinioBucket+"/10002/kb/doc.txt", false)
		digest := deleteTargetsDigest([]uint64{10001, 10002})
		require.NoError(t, writeObjectsDoneMarker(env, 10001, digest))

		env.ConfirmStorage = te.minioHost
		env.ConfirmTenants = digest
		env.AcceptOrphanUsers = 0
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false
		buf := &strings.Builder{}
		env.Out = buf

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
		out := buf.String()
		require.NoError(t, err,
			"A 已 objects-done 应绕过入口认证探测并完成 DB 收尾；B 凭据正常应可删除。输出：\n%s", out)
		require.Zero(t, tenantCount(t, env, 10001), "A 应完成 DB 收尾")
		require.Zero(t, tenantCount(t, env, 10002), "B 应正常删除")
		rec, loadErr := env.loadStep("delete-tenants")
		require.NoError(t, loadErr)
		require.NotNil(t, rec)
		require.Equal(t, StepStatusCompleted, rec.Status)

		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "SKIP", "objects-done"),
			"apply 入口必须输出 A 的 SKIP 行；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10002", "b-bucket", "backend:sb-10002-minio", "PASS", ""),
			"apply 入口必须输出 B 自有 DB store 的 PASS 行；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10002", t26MinioBucket, "env", "PASS", ""),
			"apply 入口必须输出 B env store 的 PASS 行；输出：\n%s", out)

		reqs := te.s3.requestsSeen()
		require.Empty(t, t26r7RequestsForBucket(reqs, "a-bucket"),
			"A 已 objects-done，a-bucket 不得收到任何 ListObjects/请求：%+v", reqs)
		require.Positive(t, t26r7ProbeRequestsForBucket(reqs, "b-bucket", "10002/", "good-key"),
			"B 自有 bucket 应被正常只读探测（maxKeys=1/prefix=10002/）：%+v", reqs)
		require.Positive(t, t26r7ProbeRequestsForBucket(reqs, t26MinioBucket, "10002/", "env-key"),
			"B env bucket 应被正常只读探测（maxKeys=1/prefix=10002/）：%+v", reqs)
	})

	t.Run("negative-done-skipped-pending-bad-credentials-rejects-b-without-writes", func(t *testing.T) {
		te := t26r7TwoSpaceFixture(t)
		env := te.env
		te.s3.requireAccessKeys("good-key")
		t26UpdateBackendConfig(t, env, "sb-10002-minio",
			t26r6MinioConfig(t, te.minioHost, "b-bucket", "bad-key", "bad-secret"))
		digest := deleteTargetsDigest([]uint64{10001, 10002})
		require.NoError(t, writeObjectsDoneMarker(env, 10001, digest))

		env.ConfirmStorage = te.minioHost
		env.ConfirmTenants = digest
		env.AcceptOrphanUsers = 0
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false
		buf := &strings.Builder{}
		env.Out = buf

		countsBefore := t26r4EntryCounts(t, env)
		keysBefore := te.s3.keys()
		stepsBefore := t26r4Count(t, env,
			"SELECT COUNT(*) FROM single_tenant_migration_steps")
		parentBefore, loadErr := env.loadStep("delete-tenants")
		require.NoError(t, loadErr)
		require.Nil(t, parentBefore)

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
		out := buf.String()
		require.Error(t, err, "A done 跳过，B 坏凭据必须被入口拒绝")
		require.True(t, t26ContainsAny(err.Error(),
			"10002", "b-bucket", "backend:sb-10002-minio"),
			"错误必须点名 B 空间 10002、bucket b-bucket、来源 backend:sb-10002-minio；实际：%v", err)
		require.NotContains(t, err.Error(), "10001",
			"A 已 objects-done 被跳过，错误不得指向 A；实际：%v", err)

		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "SKIP", "objects-done"),
			"apply 入口必须输出 A 的 SKIP 行；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10002", "b-bucket", "backend:sb-10002-minio", "FAIL", "认证"),
			"apply 入口必须输出 B 的 FAIL 行（reason=认证）；输出：\n%s", out)
		require.False(t, t26r7HasStorageAuthLine(out,
			"10002", "b-bucket", "backend:sb-10002-minio", "PASS", ""),
			"失败 store 只应有 FAIL 行，不得有 PASS 行；输出：\n%s", out)

		reqs := te.s3.requestsSeen()
		require.Empty(t, t26r7RequestsForBucket(reqs, "a-bucket"),
			"A 已 objects-done，a-bucket 不得发请求：%+v", reqs)
		t26r6AssertReadOnlyRequests(t, reqs)
		require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
			"入口拒绝不得有任何额外 DB 写/删除")
		require.Equal(t, keysBefore, te.s3.keys(), "入口拒绝不得改动/删除对象")
		require.Equal(t, stepsBefore, t26r4Count(t, env,
			"SELECT COUNT(*) FROM single_tenant_migration_steps"),
			"入口拒绝不得新增步骤行")
		parentAfter, loadErr := env.loadStep("delete-tenants")
		require.NoError(t, loadErr)
		require.Nil(t, parentAfter, "入口拒绝不得写 delete-tenants 父步骤行")
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
		require.EqualValues(t, 1, tenantCount(t, env, 10002))
	})

	t.Run("different-fingerprint-objects-done-marker-does-not-exempt", func(t *testing.T) {
		te := t26r7TwoSpaceFixture(t)
		env := te.env
		te.s3.requireAccessKeys("good-key")
		oldDigest := deleteTargetsDigest([]uint64{10001})
		require.NoError(t, writeObjectsDoneMarker(env, 10001, oldDigest))
		digest := deleteTargetsDigest([]uint64{10001, 10002})

		env.ConfirmStorage = te.minioHost
		env.ConfirmTenants = digest
		env.AcceptOrphanUsers = 0
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false
		buf := &strings.Builder{}
		env.Out = buf

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
		out := buf.String()
		require.Error(t, err, "不同指纹的 objects-done marker 不得豁免 A")
		require.True(t, t26ContainsAny(err.Error(),
			"10001", "a-bucket", "backend:sb-10001-minio"),
			"不同指纹应继续探测 A 并在坏凭据拒绝时点名 A；实际：%v", err)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "FAIL", "认证"),
			"不同指纹时 A 应输出 FAIL 行；输出：\n%s", out)
		require.False(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "SKIP", "objects-done"),
			"不同指纹 marker 不得输出 SKIP reason=objects-done；输出：\n%s", out)
		reqs := te.s3.requestsSeen()
		t26r6AssertReadOnlyRequests(t, reqs)
		require.EqualValues(t, 1, tenantCount(t, env, 10001))
		require.EqualValues(t, 1, tenantCount(t, env, 10002))
	})

	t.Run("entry-probe-without-steps-table-does-not-create-table", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26r6ClearEnvMinio(t)
		require.NoError(t, env.DB.Exec(
			"DELETE FROM storage_backends WHERE tenant_id = ? AND provider = 'local'", 10001).Error)
		t26SetDefaultBackend(t, env, 10001, "sb-10001-minio")
		te.s3.requireAccessKeys("good-key")
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26r6MinioConfig(t, te.minioHost, t26MinioBucket, "good-key", "good-secret"))
		require.False(t, env.StepsTableExists(), "夹具：steps 表必须不存在")

		require.NoError(t, probeDeleteMinioStoresReadOnly(context.Background(), env),
			"steps 表不存在时应按无 objects-done 标记处理并正常探测")
		require.False(t, env.StepsTableExists(), "入口轻量探测不得创建步骤表")
		require.False(t, env.DB.Migrator().HasTable(StepsTable),
			"入口轻量探测读取 objects-done 标记只允许 SELECT，不得建表")
	})
}

func TestT26R7DryRunStorageAuthResultLines(t *testing.T) {
	t.Run("pass-and-fail-lines-for-db-and-env-stores", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		te.s3.addBucket("images")
		te.s3.requireAccessKeys("db-key", "good-env-key")
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26r6MinioConfig(t, te.minioHost, "images", "db-key", "db-secret"))
		t26r6SetEnvMinioCreds(t, te.minioHost, t26MinioBucket, "bad-env-key", "bad-env-secret")
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sib")
		insertKnowledgePath(t, env, "kImg", 10001, kbID,
			"minio://images/10001/kb/img.txt", false)
		insertKnowledgePath(t, env, "kEnv", 10001, kbID,
			"minio://"+t26MinioBucket+"/10001/kb/env.txt", false)
		env.ConfirmStorage = te.minioHost

		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"])
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "images", "backend:sb-10001-minio", "PASS", ""),
			"dry-run 必须输出 DB store PASS 行；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", t26MinioBucket, "env", "FAIL", "认证"),
			"dry-run 必须输出 env store FAIL 行（reason=认证）；输出：\n%s", out)
		require.False(t, t26r7HasStorageAuthLine(out,
			"10001", t26MinioBucket, "env", "PASS", ""),
			"失败 store 只应有 FAIL 行，不得有 PASS 行；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})

	t.Run("skip-line-for-objects-done-and-pass-line-for-pending-space", func(t *testing.T) {
		te := t26r7TwoSpaceFixture(t)
		env := te.env
		te.s3.requireAccessKeys("good-key")
		digest := deleteTargetsDigest([]uint64{10001, 10002})
		require.NoError(t, writeObjectsDoneMarker(env, 10001, digest))
		env.ConfirmStorage = te.minioHost

		result, out := t26DryRun(t, te)
		require.Zero(t, result.Counts["dry_run_gate_failures"],
			"dry-run 跳过 objects-done 的 A、探测 B 应通过；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "SKIP", "objects-done"),
			"dry-run 必须输出 A 的 SKIP 行；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10002", "b-bucket", "backend:sb-10002-minio", "PASS", ""),
			"dry-run 必须输出 B 的 PASS 行；输出：\n%s", out)
		require.False(t, t26r7HasStorageAuthLine(out,
			"10001", "a-bucket", "backend:sb-10001-minio", "PASS", ""),
			"A 为 objects-done，不应输出 PASS 行；输出：\n%s", out)
		reqs := te.s3.requestsSeen()
		require.Empty(t, t26r7RequestsForBucket(reqs, "a-bucket"),
			"dry-run 对 objects-done 的 A store 不得发请求：%+v", reqs)
		require.Positive(t, t26r7ProbeRequestsForBucket(reqs, "b-bucket", "10002/", "good-key"),
			"dry-run 应对 B store 做一次 maxKeys=1/prefix=10002/ 只读探测：%+v", reqs)
		t26r6AssertReadOnlyRequests(t, reqs)
	})

	t.Run("pass-lines-remain-with-two-other-gate-failures", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
		te.s3.addBucket("images")
		te.s3.requireAccessKeys("db-key", "env-key")
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26r6MinioConfig(t, te.minioHost, "images", "db-key", "db-secret"))
		t26r6SetEnvMinioCreds(t, te.minioHost, t26MinioBucket, "env-key", "env-secret")
		t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sib")
		insertKnowledgePath(t, env, "kImg", 10001, kbID,
			"minio://images/10001/kb/img.txt", false)
		insertKnowledgePath(t, env, "kEnv", 10001, kbID,
			"minio://"+t26MinioBucket+"/10001/kb/env.txt", false)

		// 2 条其他待清理门禁：KB 独立存储 override + 10024 引用待删前缀。
		insertKnowledgeBase(t, env, "kb-bad-override", 10001, "m1", "m1")
		require.NoError(t, env.DB.Exec(
			"UPDATE knowledge_bases SET storage_provider_config = ? WHERE id = ?",
			`{"provider":"cos","bucket_name":"x"}`, "kb-bad-override").Error)
		insertKnowledgePath(t, env, "kStale24", 10024, "kb-10024",
			"local://10001/kb/stale.txt", false)
		env.ConfirmStorage = te.minioHost

		result, out := t26DryRun(t, te)
		require.GreaterOrEqual(t, result.Counts["dry_run_gate_failures"], int64(2),
			"夹具应至少有 2 条其他门禁失败；输出：\n%s", out)
		require.Contains(t, out, "KB 独立存储")
		require.Contains(t, out, "路径前缀")
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", "images", "backend:sb-10001-minio", "PASS", ""),
			"其他门禁失败时 DB store PASS 行仍必须存在；输出：\n%s", out)
		require.True(t, t26r7HasStorageAuthLine(out,
			"10001", t26MinioBucket, "env", "PASS", ""),
			"其他门禁失败时 env store PASS 行仍必须存在；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})

	t.Run("fail-lines-for-nosuchbucket-and-connection-reasons", func(t *testing.T) {
		t.Run("nosuchbucket", func(t *testing.T) {
			te := newT26TestEnv(t, 10001)
			env := te.env
			t26r6SeedSingleStoreSpace(t, te,
				t26r6MinioConfig(t, te.minioHost, "missing-bucket", "minioadmin", "minioadmin"),
				"minio://missing-bucket/10001/kb/doc.txt")
			env.ConfirmStorage = te.minioHost

			result, out := t26DryRun(t, te)
			require.Positive(t, result.Counts["dry_run_gate_failures"])
			require.True(t, t26r7HasStorageAuthLine(out,
				"10001", "missing-bucket", "backend:sb-10001-minio", "FAIL", "bucket不存在"),
				"dry-run 必须输出 NoSuchBucket 的 FAIL 行（reason=bucket不存在）；输出：\n%s", out)
			require.False(t, t26r7HasStorageAuthLine(out,
				"10001", "missing-bucket", "backend:sb-10001-minio", "PASS", ""),
				"失败 store 只应有 FAIL 行；输出：\n%s", out)
			t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
		})

		t.Run("connection-failure", func(t *testing.T) {
			dead := t26r6DeadEndpoint(t)
			te := newT26TestEnv(t, 10001)
			env := te.env
			t26r6SeedSingleStoreSpace(t, te,
				t26r6MinioConfig(t, dead, t26MinioBucket, "minioadmin", "minioadmin"),
				"minio://"+t26MinioBucket+"/10001/kb/doc.txt")
			env.ConfirmStorage = dead

			result, out := t26DryRun(t, te)
			require.Positive(t, result.Counts["dry_run_gate_failures"])
			require.True(t, t26r7HasStorageAuthLine(out,
				"10001", t26MinioBucket, "backend:sb-10001-minio", "FAIL", "连接"),
				"dry-run 必须输出连接失败的 FAIL 行（reason=连接）；输出：\n%s", out)
			require.False(t, t26r7HasStorageAuthLine(out,
				"10001", t26MinioBucket, "backend:sb-10001-minio", "PASS", ""),
				"失败 store 只应有 FAIL 行；输出：\n%s", out)
			t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
		})
	})
}

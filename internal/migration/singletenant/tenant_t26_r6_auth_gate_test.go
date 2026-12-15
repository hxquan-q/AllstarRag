package singletenant

// T26 r6 §14 红测：MinIO store 只读认证/桶探测门禁。
// - dry-run 与 apply 入口（选中步骤含 delete-tenants，Only 或全链）对每个将要删除的
//   MinIO store（DB 配置 + B1 纳入的 env 默认 store）各做一次只读 ListObjects
//   （maxKeys=1，prefix=<tenant>/）；
// - 认证失败 / NoSuchBucket / 连接失败判 FAIL，点名空间 id、bucket、凭据来源
//   （env 或 backend:<id>）；
// - dry-run 仅出现 maxKeys=1 ListObjects（零写，不得 delete/put）；
// - apply 入口探测在任何步骤/DB 写入/marker 之前，失败零 DB 写、无 steps 表。

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26r6MinioConfig(t *testing.T, endpoint, bucket, accessKey, secretKey string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"mode":              "remote",
		"endpoint":          endpoint,
		"access_key_id":     accessKey,
		"secret_access_key": secretKey,
		"bucket_name":       bucket,
		"path_prefix":       "",
		"use_ssl":           false,
	})
	require.NoError(t, err)
	return string(raw)
}

func t26r6SetEnvMinioCreds(t *testing.T, endpoint, bucket, accessKey, secretKey string) {
	t.Helper()
	t.Setenv("MINIO_ENDPOINT", endpoint)
	t.Setenv("MINIO_BUCKET_NAME", bucket)
	t.Setenv("MINIO_ACCESS_KEY_ID", accessKey)
	t.Setenv("MINIO_SECRET_ACCESS_KEY", secretKey)
	t.Setenv("MINIO_USE_SSL", "false")
}

func t26r6ClearEnvMinio(t *testing.T) {
	t.Helper()
	t.Setenv("MINIO_ENDPOINT", "")
	t.Setenv("MINIO_BUCKET_NAME", "")
	t.Setenv("MINIO_ACCESS_KEY_ID", "")
	t.Setenv("MINIO_SECRET_ACCESS_KEY", "")
	t.Setenv("MINIO_USE_SSL", "false")
}

func t26r6HasGateLineWith(out string, groups ...[]string) bool {
	return t26r4HasLine(out, func(line string) bool {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "[dry-run gate]") || strings.Contains(lower, "只读预跑通过") {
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

func t26r6AssertReadOnlyRequests(t *testing.T, reqs []t26S3Request) {
	t.Helper()
	for _, req := range reqs {
		require.Equal(t, http.MethodGet, req.Method,
			"dry-run 只能有只读 GET 请求（不得 delete/put/修改）：%+v", req)
	}
}

func t26r6AssertProbeRequests(
	t *testing.T, reqs []t26S3Request, prefix string, expected map[string]string,
) {
	t.Helper()
	t26r6AssertReadOnlyRequests(t, reqs)
	lists := map[string]int{}
	for _, req := range reqs {
		if req.IsLocation {
			continue
		}
		require.Empty(t, req.Key, "ListObjects 必须为 bucket 级请求：%+v", req)
		require.Equal(t, "1", req.MaxKeys, "MinIO 只读探测必须 maxKeys=1：%+v", req)
		require.Equal(t, prefix, req.Prefix, "MinIO 只读探测必须 prefix=%s：%+v", prefix, req)
		lists[req.Bucket]++
	}
	require.Equal(t, len(expected), len(lists),
		"ListObjects 覆盖的 bucket 数量不符：%+v；请求：%+v", lists, reqs)
	for bucket, accessKey := range expected {
		require.EqualValues(t, 1, lists[bucket],
			"bucket %s 应恰好做一次只读 ListObjects（maxKeys=1/prefix=%s）：%+v", bucket, prefix, reqs)
		for _, req := range reqs {
			if req.Bucket != bucket {
				continue
			}
			if accessKey != "" {
				require.Equal(t, accessKey, req.AccessKey,
					"bucket %s 请求凭据 AccessKey 不符：%+v", bucket, req)
			}
		}
	}
}

func t26r6DeadEndpoint(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	return addr
}

// t26r6SeedSingleStoreSpace 构造 10001 本地 + 单个自有 MinIO store 的夹具（不建 steps 表）。
func t26r6SeedSingleStoreSpace(
	t *testing.T, te *t26TestEnv, cfg, recordPath string,
) string {
	t.Helper()
	env := te.env
	t26r6ClearEnvMinio(t)
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	t26UpdateBackendConfig(t, env, "sb-10001-minio", cfg)
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sib")
	insertKnowledgePath(t, env, "kMinio", 10001, kbID, recordPath, false)
	return kbID
}

func TestT26R6MinioAuthProbePositive(t *testing.T) {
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
	te.s3.putInBucket("images", "10001/kb/img.txt", "img")
	te.s3.putInBucket(t26MinioBucket, "10001/kb/env.txt", "env")
	insertKnowledgePath(t, env, "kImg", 10001, kbID,
		"minio://images/10001/kb/img.txt", false)
	insertKnowledgePath(t, env, "kEnv", 10001, kbID,
		"minio://"+t26MinioBucket+"/10001/kb/env.txt", false)

	countsBefore := t26r4EntryCounts(t, env)
	env.ConfirmStorage = te.minioHost
	result, out := t26DryRun(t, te)
	require.Zero(t, result.Counts["objects_invalid_paths"],
		"DB store + env 默认 store 均应合法；输出：\n%s", out)
	require.Zero(t, result.Counts["dry_run_gate_failures"],
		"DB store 与 env store 认证/桶探测均 PASS 时 dry-run gate 应通过；输出：\n%s", out)
	require.False(t, env.StepsTableExists(), "dry-run 不得创建步骤表")
	require.Equal(t, countsBefore, t26r4EntryCounts(t, env), "dry-run 不得写业务行")

	t26r6AssertProbeRequests(t, te.s3.requestsSeen(), "10001/", map[string]string{
		"images":       "db-key",
		t26MinioBucket: "env-key",
	})
}

func TestT26R6MinioAuthProbeFailures(t *testing.T) {
	t.Run("bad-credentials-db-store-dry-run-fails", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		te.s3.requireAccessKeys("good-key")
		te.s3.addBucket("images")
		env := te.env
		t26r6SeedSingleStoreSpace(t, te,
			t26r6MinioConfig(t, te.minioHost, "images", "bad-key", "bad-secret"),
			"minio://images/10001/kb/doc.txt")
		env.ConfirmStorage = te.minioHost

		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"坏凭据（backend store）必须让 dry-run gate 计入失败；输出：\n%s", out)
		require.True(t, t26r6HasGateLineWith(out,
			[]string{"10001"}, []string{"images"}, []string{"backend:sb-10001-minio"}),
			"认证失败 gate 行必须点名空间 10001、bucket images、来源 backend:sb-10001-minio；输出：\n%s", out)
		require.True(t, t26ContainsAny(out,
			"InvalidAccessKeyId", "Access Key", "access key", "认证", "凭据", "403"),
			"输出必须体现认证/凭据失败；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})

	t.Run("bad-credentials-env-store-dry-run-fails", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		te.s3.addBucket("images")
		te.s3.requireAccessKeys("db-key", "good-env-key")
		env := te.env
		t26SeedProtectedBasics(t, te)
		kbID := t26SeedTargetKB(t, te, 10001, "local")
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
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"坏凭据（env store）必须让 dry-run gate 计入失败；输出：\n%s", out)
		require.True(t, t26r6HasGateLineWith(out,
			[]string{"10001"}, []string{t26MinioBucket}, []string{"env"}),
			"认证失败 gate 行必须点名空间 10001、bucket weknora、来源 env；输出：\n%s", out)
		require.True(t, t26ContainsAny(out,
			"InvalidAccessKeyId", "Access Key", "access key", "认证", "凭据", "403"),
			"输出必须体现认证/凭据失败；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})

	t.Run("nosuchbucket-dry-run-fails", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26r6SeedSingleStoreSpace(t, te,
			t26r6MinioConfig(t, te.minioHost, "missing-bucket", "minioadmin", "minioadmin"),
			"minio://missing-bucket/10001/kb/doc.txt")
		env.ConfirmStorage = te.minioHost

		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"NoSuchBucket 必须让 dry-run gate 计入失败；输出：\n%s", out)
		require.True(t, t26r6HasGateLineWith(out,
			[]string{"10001"}, []string{"missing-bucket"}, []string{"backend:sb-10001-minio"}),
			"bucket 不存在 gate 行必须点名空间 10001、bucket missing-bucket、来源 backend:sb-10001-minio；输出：\n%s", out)
		require.True(t, t26ContainsAny(out, "NoSuchBucket", "bucket", "桶", "不存在"),
			"输出必须体现 bucket 不存在/NoSuchBucket；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})

	t.Run("connection-failure-dry-run-fails", func(t *testing.T) {
		dead := t26r6DeadEndpoint(t)
		te := newT26TestEnv(t, 10001)
		env := te.env
		t26r6SeedSingleStoreSpace(t, te,
			t26r6MinioConfig(t, dead, t26MinioBucket, "minioadmin", "minioadmin"),
			"minio://"+t26MinioBucket+"/10001/kb/doc.txt")
		env.ConfirmStorage = dead

		result, out := t26DryRun(t, te)
		require.Positive(t, result.Counts["dry_run_gate_failures"],
			"连接失败必须让 dry-run gate 计入失败；输出：\n%s", out)
		require.True(t, t26r6HasGateLineWith(out,
			[]string{"10001"}, []string{t26MinioBucket}, []string{"backend:sb-10001-minio"}),
			"连接失败 gate 行必须点名空间 10001、bucket weknora、来源 backend:sb-10001-minio；输出：\n%s", out)
		require.True(t, t26ContainsAny(out,
			"connection refused", "dial", "connect", "连接", "refused", "network", "timeout", "超时"),
			"输出必须体现连接失败；输出：\n%s", out)
		t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())
	})
}

func TestT26R6MinioAuthProbeApplyRejectsZeroWrite(t *testing.T) {
	t.Run("only-delete-tenants-bad-auth-zero-db-write", func(t *testing.T) {
		te := newT26TestEnv(t, 10001)
		env := te.env
		te.s3.requireAccessKeys("good-key")
		te.s3.addBucket("images")
		kbID := t26r6SeedSingleStoreSpace(t, te,
			t26r6MinioConfig(t, te.minioHost, "images", "bad-key", "bad-secret"),
			"minio://images/10001/kb/doc.txt")
		t26WriteFile(t, te.localBase, "10001/kb/local.txt", "local-active")
		insertKnowledgePath(t, env, "kLocal", 10001, kbID, "local://10001/kb/local.txt", false)
		te.s3.putInBucket("images", "10001/kb/doc.txt", "doc")
		te.s3.putInBucket("images", "10001x/keep.txt", "sib")
		env.ConfirmStorage = te.minioHost
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false

		countsBefore := t26r4EntryCounts(t, env)
		keysBefore := te.s3.keys()
		localFile := filepath.Join(te.localBase, "10001", "kb", "local.txt")
		contentBefore, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
		require.Error(t, err, "apply 入口 MinIO 认证失败必须拒绝")
		require.True(t, t26ContainsAny(err.Error(),
			"10001", "images", "backend:sb-10001-minio"),
			"apply 错误必须点名空间 10001、bucket images、来源 backend:sb-10001-minio；实际：%v", err)
		require.True(t, t26ContainsAny(err.Error(),
			"InvalidAccessKeyId", "Access Key", "access key", "认证", "凭据", "403"),
			"apply 错误必须体现认证/凭据失败；实际：%v", err)

		require.False(t, env.StepsTableExists(), "入口探测失败不得创建 %s 表", StepsTable)
		require.False(t, env.DB.Migrator().HasTable(StepsTable), "入口探测失败不得创建步骤表")
		require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
			"入口探测失败不得有任何 DB 写/删除或审计行")
		require.Equal(t, keysBefore, te.s3.keys(), "入口探测失败不得改动/删除对象")
		contentAfter, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)
		require.Equal(t, string(contentBefore), string(contentAfter),
			"入口探测失败不得改动本地文件")
	})

	t.Run("full-chain-bad-auth-zero-db-write", func(t *testing.T) {
		te := newT26TestEnv(t, 10001, 10022)
		env := te.env
		t26r6ClearEnvMinio(t)
		te.s3.addBucket("images")
		te.s3.requireAccessKeys("good-key")
		t26r4SeedFullChainPendingFixture(t, te)
		insertKnowledgeBase(t, env, "kb-src01", 10001, "src-model-01", "src-model-01")
		insertKnowledgePath(t, env, "k-src01-minio", 10001, "kb-src01",
			"minio://images/10001/kb/doc.txt", false)
		te.s3.putInBucket("images", "10001/kb/doc.txt", "doc")
		t26UpdateBackendConfig(t, env, "sb-10001-minio",
			t26r6MinioConfig(t, te.minioHost, "images", "bad-key", "bad-secret"))
		t26UpdateBackendConfig(t, env, "sb-10022-minio",
			t26r6MinioConfig(t, te.minioHost, t26MinioBucket, "good-key", "good-secret"))
		env.ConfirmStorage = te.minioHost
		env.SnapshotPath = snapshotFixture(t)
		env.DryRun = false

		countsBefore := t26r4EntryCounts(t, env)
		keysBefore := te.s3.keys()
		localFile := filepath.Join(te.localBase, "10001", "kb", "a.txt")
		contentBefore, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)

		err := DefaultRegistry().Run(context.Background(), env, RunOptions{})
		require.Error(t, err, "全链 apply 入口 MinIO 认证失败必须拒绝")
		require.True(t, t26ContainsAny(err.Error(),
			"10001", "images", "backend:sb-10001-minio"),
			"全链错误必须点名空间 10001、bucket images、来源 backend:sb-10001-minio；实际：%v", err)

		require.False(t, env.StepsTableExists(), "全链入口探测失败不得创建 %s 表", StepsTable)
		require.False(t, env.DB.Migrator().HasTable(StepsTable), "全链入口探测失败不得创建步骤表")
		require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
			"全链入口探测失败不得写 T15–T17 业务数据或审计行")
		require.Equal(t, uint64(10001), t26r4IDTenant(t, env, "models", "src-model-01"))
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "knowledge_bases", "kb-src22"))
		require.Equal(t, uint64(10022), t26r4IDTenant(t, env, "knowledges", "k-src22"))
		require.Equal(t, int64(10022), t26r4UserHome(t, env, "u-src22").Int64)
		require.Equal(t, keysBefore, te.s3.keys(), "全链入口探测失败不得改动/删除对象")
		contentAfter, readErr := os.ReadFile(localFile)
		require.NoError(t, readErr)
		require.Equal(t, string(contentBefore), string(contentAfter),
			"全链入口探测失败不得改动本地文件")
	})
}

// T18 Preflight 阶段新出现的 store：入口轻量探测通过后，计划/store 集合变化，
// T18 Preflight 用当时计划重探发现坏凭据 → 拒绝，零 DB 写/无 steps 表/无 marker/无删除。
func TestT26R6MinioAuthProbePreflightRejectsLateStore(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26r6ClearEnvMinio(t)
	te.s3.requireAccessKeys("good-key")
	t26SeedProtectedBasics(t, te)
	kbID := t26SeedTargetKB(t, te, 10001, "local")
	t26UpdateBackendConfig(t, env, "sb-10001-minio",
		t26r6MinioConfig(t, te.minioHost, t26MinioBucket, "good-key", "good-secret"))
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "local-sib")
	te.s3.putInBucket(t26MinioBucket, "10001/kb/doc.txt", "doc")
	insertKnowledgePath(t, env, "kGood", 10001, kbID,
		"minio://"+t26MinioBucket+"/10001/kb/doc.txt", false)

	// 1) 入口轻量只读探测通过（此时只有认证通过的 store），且零写入/无 steps 表。
	require.NoError(t, probeDeleteMinioStoresReadOnly(context.Background(), env),
		"入口轻量 MinIO 探测应通过（当前只有认证通过的 store）")
	require.False(t, env.StepsTableExists(), "入口轻量探测不得创建步骤表")
	t26r6AssertProbeRequests(t, te.s3.requestsSeen(), "10001/",
		map[string]string{t26MinioBucket: "good-key"})

	// 2) 入口探测之后新增一个坏凭据 MinIO store（模拟并发/后续出现的新 store）。
	require.NoError(t, env.DB.Exec(
		"INSERT INTO storage_backends "+
			"(id, tenant_id, name, provider, config, source, status, legacy_alias) "+
			"VALUES (?, ?, ?, ?, ?, 'user', 'active', 0)",
		"sb-late-bad", 10001, "name-sb-late-bad", "minio",
		[]byte(t26r6MinioConfig(t, te.minioHost, "images", "bad-key", "bad-secret"))).Error)
	te.s3.addBucket("images")
	plan, err := buildTenantDeletePlan(env)
	require.NoError(t, err)
	env.ConfirmTenants = plan.Digest

	countsBefore := t26r4EntryCounts(t, env)
	keysBefore := te.s3.keys()
	localSibling := filepath.Join(te.localBase, "10001x", "keep.txt")
	contentBefore, readErr := os.ReadFile(localSibling)
	require.NoError(t, readErr)

	// 3) T18 Preflight 按当时计划重探 store，发现坏凭据 → 拒绝。
	preflightErr := preflightDeleteTenantsManifest(env)
	require.Error(t, preflightErr,
		"T18 Preflight 必须按当时计划重探 MinIO store，发现新出现商店的坏凭据应拒绝")
	require.True(t, t26ContainsAny(preflightErr.Error(),
		"10001", "images", "backend:sb-late-bad"),
		"Preflight 错误必须点名空间 10001、bucket images、来源 backend:sb-late-bad；实际：%v", preflightErr)
	require.True(t, t26ContainsAny(preflightErr.Error(),
		"InvalidAccessKeyId", "Access Key", "access key", "认证", "凭据", "403"),
		"Preflight 错误必须体现认证/凭据失败；实际：%v", preflightErr)
	t26r6AssertReadOnlyRequests(t, te.s3.requestsSeen())

	require.False(t, env.StepsTableExists(), "T18 Preflight 拒绝不得创建步骤表")
	require.False(t, env.DB.Migrator().HasTable(StepsTable), "T18 Preflight 拒绝不得创建步骤表")
	require.Equal(t, countsBefore, t26r4EntryCounts(t, env),
		"T18 Preflight 拒绝不得有任何 DB 写/删除或审计行")
	require.Equal(t, keysBefore, te.s3.keys(), "T18 Preflight 拒绝不得改动/删除对象")
	contentAfter, readErr := os.ReadFile(localSibling)
	require.NoError(t, readErr)
	require.Equal(t, string(contentBefore), string(contentAfter),
		"T18 Preflight 拒绝不得改动本地文件")
	markerRec, loadErr := loadMarkerStep(env,
		objectsDoneMarkerStep(10001, env.ConfirmTenants), objectsDoneMarkerStatus)
	require.NoError(t, loadErr)
	require.Nil(t, markerRec, "T18 Preflight 拒绝不得写 objects-done 标记")
}

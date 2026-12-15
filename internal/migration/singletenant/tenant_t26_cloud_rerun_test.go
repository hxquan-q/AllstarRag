package singletenant

// T26 红阶段（续）：空云后端行不阻塞、storage_backends deleted_at 过滤、
// 软删 KB/knowledges/resources 仍算引用；混合目标与其余 MinIO 空间同删及失败重跑。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26CloudConfig(provider string) string {
	return fmt.Sprintf(
		`{"endpoint":"%s.example.test","bucket_name":"b-%s","region":"ap-test",`+
			`"access_key_id":"id","secret_access_key":"secret","path_prefix":"weknora"}`,
		provider, provider)
}

// 4：6 个空云后端行（未被任何 KB/资源引用，含软删非云数据）不阻塞 provider/主机门禁；
// storage_backends deleted_at 非空行被过滤。
func TestT26EmptyCloudBackendsIgnored(t *testing.T) {
	te := newT26TestEnv(t, 10001)
	env := te.env
	t26SeedMixedFixture(t, te)
	markT18Prerequisites(t, env)

	for _, provider := range []string{"cos", "tos", "s3", "oss", "ks3", "obs"} {
		t26SeedBackend(t, env, "sb-cloud-"+provider, 10001, provider, t26CloudConfig(provider))
	}
	// 已软删的云后端行：loadStorageBackends 必须按 deleted_at IS NULL 过滤。
	t26SeedBackend(t, env, "sb-cloud-deleted", 10001, "s3", t26CloudConfig("s3"))
	require.NoError(t, env.DB.Exec(
		"UPDATE storage_backends SET deleted_at = '2026-01-01 00:00:00' WHERE id = 'sb-cloud-deleted'").Error)
	// 软删 KB 引用 local 后端（非云）：说明使用判定需覆盖软删数据，但不能误伤空云后端。
	insertKnowledgeBase(t, env, "kb-del-local", 10001, "m1", "m1")
	require.NoError(t, env.DB.Exec(
		"UPDATE knowledge_bases SET deleted_at = '2026-01-01 00:00:00', "+
			"storage_backend_id = 'sb-10001-local', storage_provider_config = ? WHERE id = 'kb-del-local'",
		`{"provider":"local"}`).Error)

	env.DryRun = true
	env.ConfirmStorage = te.minioHost
	buf := &strings.Builder{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)
	require.Zero(t, result.Counts["dry_run_gate_failures"],
		"空云后端行（未被 KB/资源引用）不得阻塞 provider 与主机一致性门禁")
	out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
	require.NotContains(t, out, "不支持按前缀删除",
		"空云后端不应触发不支持 provider 报错；实际输出：\n%s", out)
	require.EqualValues(t, 1, tenantCount(t, env, 10001), "dry-run 零写")
}

// 4 续：软删 KB / knowledge / resource 对云后端的引用仍算“实际使用”，必须阻塞。
func TestT26CloudBackendReferencedBySoftDeletedRowsBlocks(t *testing.T) {
	kbProvider := "cos"
	knowledgeProvider := "s3"
	resourceProvider := "oss"

	type testCase struct {
		name     string
		provider string
		seed     func(t *testing.T, te *t26TestEnv, kbID string)
	}
	cases := []testCase{
		{
			name: "soft-deleted-kb-backend-id", provider: kbProvider,
			seed: func(t *testing.T, te *t26TestEnv, _ string) {
				insertKnowledgeBase(t, te.env, "kb-del-cloud", 10001, "m1", "m1")
				require.NoError(t, te.env.DB.Exec(
					"UPDATE knowledge_bases SET deleted_at = '2026-01-01 00:00:00', "+
						"storage_backend_id = 'sb-cloud-cos', storage_provider_config = ? "+
						"WHERE id = 'kb-del-cloud'", `{"provider":"cos"}`).Error)
			},
		},
		{
			name: "soft-deleted-knowledge-scheme", provider: knowledgeProvider,
			seed: func(t *testing.T, te *t26TestEnv, kbID string) {
				insertKnowledgePath(t, te.env, "kDelCloud", 10001, kbID,
					"s3://bucket/weknora/10001/x.txt", true)
			},
		},
		{
			name: "soft-deleted-resource-path", provider: resourceProvider,
			seed: func(t *testing.T, te *t26TestEnv, _ string) {
				t26InsertResource(t, te.env, "rDelCloud", 10001, "oss",
					"oss://bucket/weknora/10001/x.bin", "x", true)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := newT26TestEnv(t, 10001)
			env := te.env
			kbID := t26SeedMixedFixture(t, te)
			markT18Prerequisites(t, env)
			t26SeedBackend(t, env, "sb-cloud-"+tc.provider, 10001, tc.provider,
				t26CloudConfig(tc.provider))
			tc.seed(t, te, kbID)

			env.DryRun = true
			env.ConfirmStorage = te.minioHost
			buf := &strings.Builder{}
			env.Out = buf
			result, err := RunDeleteTenants(context.Background(), env)
			require.NoError(t, err)
			require.Positive(t, result.Counts["dry_run_gate_failures"],
				"被软删行引用的 %s 后端仍属实际使用，必须阻塞门禁", tc.provider)
			out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
			require.Contains(t, out, "不支持按前缀删除",
				"必须明确提示 %s provider 不支持按前缀删除；实际输出：\n%s", tc.provider, out)
			require.Contains(t, strings.ToLower(out), tc.provider)
		})
	}
}

// 5 + 6：混合 local+minio 目标 10001 与纯 minio 目标 10022 同删；
// 对象步骤失败后停写/保留失败空间，重跑收敛到 completed。
func TestT26MixedWithMinioSpacesAndRerun(t *testing.T) {
	te := newT26TestEnv(t, 10001, 10022)
	env := te.env
	t26SeedProtectedBasics(t, te)
	kb01 := t26SeedTargetKB(t, te, 10001, "local")
	kb22 := t26SeedTargetKB(t, te, 10022, "minio")
	markT18Prerequisites(t, env)

	t26WriteFile(t, te.localBase, "10001/l.txt", "local-10001")
	t26WriteFile(t, te.localBase, "10001x/keep.txt", "sibling-local")
	insertKnowledgePath(t, env, "k01L", 10001, kb01, "local://10001/l.txt", false)
	insertKnowledgePath(t, env, "k01M", 10001, kb01,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/m.txt", false)
	insertKnowledgePath(t, env, "k22M", 10022, kb22,
		"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10022/m22.txt", false)
	for _, key := range []string{
		"weknora/10001/m.txt",
		"weknora/10022/m22.txt",
		"weknora/10001x/keep.txt",
		"weknora/10022x/keep.txt",
		"weknora/10024/keep.txt",
	} {
		te.s3.put(key, "remote")
	}

	t26PrepareApply(t, te, 0)
	env.ConfirmStorage = te.minioHost
	te.s3.setFailPrefix("weknora/10022/")
	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "第二个空间 MinIO 删除失败时必须停止")
	require.Contains(t, err.Error(), "空间 10022 删除失败")
	require.Zero(t, tenantCount(t, env, 10001), "前一个空间 10001 应已完成")
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "失败空间 10022 必须保留")
	require.Equal(t, StepStatusCompleted, t26FindSubStepStatus(t, env, "delete-tenants:10001"))
	require.False(t, te.s3.has("weknora/10001/m.txt"), "10001 MinIO 对象应已清理")
	require.True(t, te.s3.has("weknora/10022/m22.txt"), "失败的 10022 对象应仍在")
	_, statErr := os.Stat(filepath.Join(te.localBase, "10001"))
	require.True(t, os.IsNotExist(statErr), "已完成的 10001 本地目录应删除")

	te.s3.setFailPrefix("")
	t26PrepareApply(t, te, 0)
	_, err = RunDeleteTenants(context.Background(), env)
	require.NoError(t, err, "修复 MinIO 故障后同指纹重跑应完成")
	require.Zero(t, tenantCount(t, env, 10022), "重跑后 10022 应删除")
	require.Equal(t, StepStatusCompleted, t26FindSubStepStatus(t, env, "delete-tenants:10022"))
	require.Equal(t, StepStatusCompleted, t26FindSubStepStatus(t, env, "delete-tenants:10001"))
	for _, key := range []string{
		"weknora/10001/m.txt",
		"weknora/10022/m22.txt",
	} {
		require.False(t, te.s3.has(key), "重跑后 %s 应已删除", key)
	}
	for _, key := range []string{
		"weknora/10001x/keep.txt",
		"weknora/10022x/keep.txt",
		"weknora/10024/keep.txt",
	} {
		require.True(t, te.s3.has(key), "非目标前缀对象 %s 必须保留", key)
	}
	data, readErr := os.ReadFile(filepath.Join(te.localBase, "10001x", "keep.txt"))
	require.NoError(t, readErr, "本地兄弟文件必须保留")
	require.Equal(t, "sibling-local", string(data))
}

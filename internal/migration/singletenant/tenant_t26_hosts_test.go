package singletenant

// T26 AC3 补充（队长/监管者要求）：dry-run 必须打印每个待删空间解析出的
// storage host，并让 host 一致性判定可见；演练要求 28 个空间全部等于
// minio:9000（--confirm-storage 使用 host:port，不能退化成旧的 minio）。

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func t26TargetSegment(out string, tenantID uint64) string {
	marker := fmt.Sprintf("[target] %d", tenantID)
	index := strings.Index(out, marker)
	if index < 0 {
		return ""
	}
	rest := out[index:]
	next := strings.Index(rest[len(marker):], "[target] ")
	if next >= 0 {
		return rest[:len(marker)+next]
	}
	return rest
}

func t26HasHostConsistencyLine(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "不一致") {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(line, "一致") &&
			(strings.Contains(lower, "host") || strings.Contains(line, "主机") ||
				strings.Contains(line, "存储")) {
			return true
		}
	}
	return false
}

func TestT26DryRunPrintsStorageHostsAndConsistency(t *testing.T) {
	root := t.TempDir()
	t.Setenv("STORAGE_TYPE", "local")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", root)
	t.Setenv("LOCAL_STORAGE_PATH_PREFIX", "")
	t.Setenv("APP_EXTERNAL_URL", "")
	t.Setenv("RETRIEVE_DRIVER", "")
	env := newTestEnv(t, newMigratedSQLite(t), false)

	const minioHost = "minio:9000"
	tenantIDs := []uint64{10000, 10024}
	var targets []uint64
	for id := uint64(10001); id <= 10029; id++ {
		if id == 10024 {
			continue
		}
		targets = append(targets, id)
		tenantIDs = append(tenantIDs, id)
	}
	require.Len(t, targets, 28, "演练口径：28 个待删空间")
	seedTenants(t, env.DB, tenantIDs...)

	minioCfg := t26MinioConfig(t, minioHost, t26MinioBucket, t26MinioPathPrefix)
	t26SeedBackend(t, env, "sb-10024-minio", 10024, "minio", minioCfg)
	t26SetDefaultBackend(t, env, 10024, "sb-10024-minio")
	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	insertKnowledgeBase(t, env, "kb-10024", 10024, "m1", "m1")

	localBase := filepath.Join(root, filepath.FromSlash(t26LocalPathPrefix))
	for _, id := range targets {
		backendID := fmt.Sprintf("sb-%d-minio", id)
		t26SeedBackend(t, env, backendID, id, "minio", minioCfg)
		t26SetDefaultBackend(t, env, id, backendID)
		kbID := fmt.Sprintf("kb-%d", id)
		insertKnowledgeBase(t, env, kbID, id, "m1", "m1")
		if id == 10001 {
			localCfg := fmt.Sprintf(`{"path_prefix":%q}`, t26LocalPathPrefix)
			t26SeedBackend(t, env, "sb-10001-local", 10001, "local", localCfg)
			t26SetDefaultBackend(t, env, 10001, "sb-10001-local")
			require.NoError(t, env.DB.Exec(
				"UPDATE knowledge_bases SET storage_provider_config = ? WHERE id = ?",
				`{"provider":"local"}`, kbID).Error)
			t26WriteFile(t, localBase, "10001/l.txt", "local")
			insertKnowledgePath(t, env, "k-10001-local", 10001, kbID,
				"local://10001/l.txt", false)
			insertKnowledgePath(t, env, "k-10001-minio", 10001, kbID,
				"minio://"+t26MinioBucket+"/"+t26MinioPathPrefix+"/10001/m.txt", false)
			continue
		}
		require.NoError(t, env.DB.Exec(
			"UPDATE knowledge_bases SET storage_provider_config = ? WHERE id = ?",
			`{"provider":"minio"}`, kbID).Error)
		insertKnowledgePath(t, env, fmt.Sprintf("k-%d", id), id, kbID,
			fmt.Sprintf("minio://%s/%s/%d/m.txt", t26MinioBucket, t26MinioPathPrefix, id), false)
	}
	markT18Prerequisites(t, env)

	env.DryRun = true
	env.ConfirmStorage = minioHost
	buf := &strings.Builder{}
	env.Out = buf
	result, err := RunDeleteTenants(context.Background(), env)
	require.NoError(t, err)
	require.Zero(t, result.Counts["dry_run_gate_failures"],
		"28 个空间远端 host 一致且 confirm-storage 匹配 host:port，dry-run gate 应 PASS")
	require.EqualValues(t, 28, result.Counts["targets"])

	out := buf.String() + "\n" + strings.Join(result.Notes, "\n")
	require.NotContains(t, out, "host=minio ",
		"host 必须保留 host:port，不得截断成旧的 minio")
	require.NotContains(t, out, "host=minio\n",
		"host 必须保留 host:port，不得截断成旧的 minio")
	for _, id := range targets {
		segment := t26TargetSegment(out, id)
		require.NotEmpty(t, segment, "dry-run 输出必须包含空间 %d 的 [target] 段", id)
		require.Contains(t, segment, "host="+minioHost,
			"空间 %d 段内必须打印解析出的 storage host=minio:9000；段内容：\n%s", id, segment)
	}
	require.True(t, t26HasHostConsistencyLine(out),
		"dry-run 输出必须可见 storage host 一致性判定（不能只列 host 无判定）；实际输出：\n%s", out)
	require.NotContains(t, out, "存储主机不一致",
		"全部待删空间远端 host 相同，不应判定不一致")
}

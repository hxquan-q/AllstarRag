package singletenant

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func runVerifyForTest(t *testing.T, env *Env) (string, error) {
	t.Helper()
	buf := &bytes.Buffer{}
	env.Out = buf
	_, err := RunVerify(context.Background(), env)
	return buf.String(), err
}

// AC-4/F2：动态枚举 tenant_id 表；audit_logs 必须排除。
func TestVerifyDynamicTablesExcludeAuditLogs(t *testing.T) {
	env := newMinimalVerifyEnv(t)
	seedTenants(t, env.DB, 10000, 10024)
	// audit_logs 保留原 tenant_id 语义，残留个位数不应让 verify 失败。
	require.NoError(t, env.DB.Exec(
		"INSERT INTO audit_logs (tenant_id, action) VALUES (10001, 'system.test')").Error)

	out, err := runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[PASS] 残留 docs：0（总行数 0）")
	require.NotContains(t, out, "残留 audit_logs")

	// 往动态枚举到的 tenant_id 表写一条非保留空间行：delete-tenants 未开始时
	// 属预期残留，降 WARN（N-H2），不再 FAIL。
	require.NoError(t, env.DB.Exec("INSERT INTO docs (id, tenant_id) VALUES ('d1', 10001)").Error)
	out, err = runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[WARN] 残留 docs：delete-tenants 未完成，预期残留：1（总行数 1）")
}

// AC-4/F2：真实 SQLite 迁移链也必须能完成动态枚举。
// 当前实现用 GORM SQLite HasColumn，会把 source_tenant_id 误判为 tenant_id，
// 在 agent_shares 上生成 no such column: tenant_id。本用例是缺陷证据。
func TestVerifyRealMigrationSchemaEnumeratesTenantTables(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10024)

	_, err := RunVerify(context.Background(), env)
	require.NoError(t, err, "真实 SQLite schema 上 verify 不得因列误判失败")
}

// AC-4/F1：messages 无 tenant_id，按父表 sessions 反向 NOT EXISTS 判残留；
// 父表已删、子表残留必须算残留。
func TestVerifyMessagesParentReverse(t *testing.T) {
	env := newMinimalVerifyEnv(t)
	seedTenants(t, env.DB, 10000, 10024)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO sessions (id, tenant_id) VALUES ('s1', 10000)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO messages (id, session_id, role, content) VALUES ('m1', 's1', 'user', 'hello')").Error)

	out, err := runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[PASS] 残留 messages：0（父表 sessions 反查）")

	require.NoError(t, env.DB.Exec("DELETE FROM sessions WHERE id = 's1'").Error)
	out, err = runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[WARN] 残留 messages：delete-tenants 未完成，预期残留：1")

	// 迁移前 dry-run：预期残留保持 WARN，不失败。
	env.PreMigration = true
	out, err = runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[WARN] 残留 messages")
}

// AC-4/F1：embeddings 无 tenant_id，按父表 knowledges 反向 NOT EXISTS 判残留。
// SQLite 主链没有 embeddings 表，这里按生产列最小集建测试夹具。
func TestVerifyEmbeddingsParentReverse(t *testing.T) {
	env := newMinimalVerifyEnv(t)
	seedTenants(t, env.DB, 10000, 10024)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledges (id, tenant_id) VALUES ('k1', 10024)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO embeddings (id, knowledge_id, knowledge_base_id, source_id, dimension) "+
			"VALUES ('e1', 'k1', 'kb-k1', 'src', 1024)").Error)

	out, err := runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[PASS] 残留 embeddings：0（父表 knowledges 反查）")

	require.NoError(t, env.DB.Exec("DELETE FROM knowledges WHERE id = 'k1'").Error)
	out, err = runVerifyForTest(t, env)
	require.NoError(t, err)
	require.Contains(t, out, "[WARN] 残留 embeddings：delete-tenants 未完成，预期残留：1")
}

// AC-4/F9：Qdrant 残留过滤用 must_not 排除保留空间 KB；空清单返回 nil。
func TestResidualQdrantFilter(t *testing.T) {
	require.Nil(t, residualQdrantFilter(nil))
	require.Nil(t, residualQdrantFilter([]string{}))

	ids := []string{"kb-a", "kb-b"}
	filter := residualQdrantFilter(ids)
	require.NotNil(t, filter)
	require.Len(t, filter.MustNot, 1)
	field := filter.MustNot[0].GetField()
	require.NotNil(t, field)
	require.Equal(t, "knowledge_base_id", field.Key)
	require.Equal(t, ids, field.GetMatch().GetKeywords().GetStrings())
}

// AC-4：collection 名按 <prefix>_<dimension> 匹配，维度非数字不参与。
func TestMatchQdrantCollections(t *testing.T) {
	t.Setenv("QDRANT_COLLECTION", "")
	require.Equal(t, defaultQdrantCollection, qdrantCollectionPrefix(nil))
	t.Setenv("QDRANT_COLLECTION", "custom_prefix")
	require.Equal(t, "custom_prefix", qdrantCollectionPrefix(nil))

	matched := matchQdrantCollections("weknora_embeddings", []string{
		"weknora_embeddings_1024",
		"weknora_embeddings_768",
		"weknora_embeddings_not_dim",
		"other_1024",
	})
	require.Equal(t, []string{"weknora_embeddings_1024", "weknora_embeddings_768"}, matched)
}

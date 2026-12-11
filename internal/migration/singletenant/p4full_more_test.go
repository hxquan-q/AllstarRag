package singletenant

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// M8：agent_shares 只重建 source_tenant_id=10022 的共享，其他空间同 ID 共享不动。
func TestP4M8AgentSharesSourceTenant(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO custom_agents (id, name, is_builtin, tenant_id, config) "+
			"VALUES ('ag1', 'other-space', 0, 10001, '{}')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO agent_shares (id, agent_id, organization_id, shared_by_user_id, "+
			"source_tenant_id, permission) VALUES ('shOther', 'ag1', 'org1', 'u1', 10001, 'viewer')").Error)

	_, err := runT16Apply(t, env)
	require.NoError(t, err)
	var migrated, other uint64
	require.NoError(t, env.DB.Table("agent_shares").Select("source_tenant_id").
		Where("id = 'sh1'").Scan(&migrated).Error)
	require.NoError(t, env.DB.Table("agent_shares").Select("source_tenant_id").
		Where("id = 'shOther'").Scan(&other).Error)
	require.Equal(t, uint64(10024), migrated)
	require.Equal(t, uint64(10001), other, "非 10022 来源的共享不得被改写")
}

// M9：vector_store 连接键包含 Database。
func TestP4M9VectorStoreConnectionKeyIncludesDatabase(t *testing.T) {
	base := types.VectorStore{
		EngineType: "qdrant",
		ConnectionConfig: types.ConnectionConfig{
			Addr: "h:6334", Database: "db1",
		},
	}
	same := base
	differentDB := base
	differentDB.ConnectionConfig.Database = "db2"
	key := vectorStoreConnectionKey(base)
	require.NotEmpty(t, key)
	require.Equal(t, key, vectorStoreConnectionKey(same))
	require.NotEqual(t, key, vectorStoreConnectionKey(differentDB), "Database 必须进入连接键")
}

// M10：待删空间 KB 级 cos/独立存储/外部 vector_store 门禁 FAIL。
func TestP4M10TargetKBStorageGates(t *testing.T) {
	env, _ := newT18Env(t)
	insertKnowledgeBase(t, env, "kb22", 10022, "m1", "m1")
	plan := &tenantDeletePlan{AllIDs: []uint64{10022}}

	require.NoError(t, env.DB.Exec(`UPDATE knowledge_bases SET cos_config = '{"bucket":"b"}' WHERE id = 'kb22'`).Error)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "KB 级 cos_config 必须拒绝")

	require.NoError(t, env.DB.Exec(
		`UPDATE knowledge_bases SET cos_config = '{}', `+
			`storage_provider_config = '{"mode":"docker"}' WHERE id = 'kb22'`).Error)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "storage Mode=docker 必须拒绝")

	require.NoError(t, env.DB.Exec(
		`UPDATE knowledge_bases SET storage_provider_config = '{}', `+
			`vector_store_id = 'external-vs' WHERE id = 'kb22'`).Error)
	require.Error(t, gateTargetKBStorageOverrides(env, plan), "外部/受保护 vector_store 必须拒绝")
}

// M11：待删空间 is_builtin 的 mcp/models 行门禁 FAIL。
func TestP4M11BuiltinPlatformRowsGate(t *testing.T) {
	env, _ := newT18Env(t)
	plan := &tenantDeletePlan{AllIDs: []uint64{10022}}
	seedModel(t, env, modelSeed{ID: "builtin22", TenantID: 10022, Name: "b", Type: "embedding", Builtin: true})
	require.Error(t, gateBuiltinPlatformRows(env, plan), "待删空间内置 model 必须拒绝")
	require.NoError(t, env.DB.Exec("DELETE FROM models WHERE id = 'builtin22'").Error)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO mcp_services (id, tenant_id, name, transport_type, is_builtin) "+
			"VALUES ('mcp22', 10022, 'm', 'http', 1)").Error)
	require.Error(t, gateBuiltinPlatformRows(env, plan), "待删空间内置 mcp 必须拒绝")
}

// M7：缺表/缺列直接 FAIL（用改名 users 模拟）。
func TestP4M7DeleteSchemaMissingColumn(t *testing.T) {
	env, _ := newT18Env(t)
	require.NoError(t, env.DB.Exec("ALTER TABLE users RENAME TO users_renamed").Error)
	err := requireDeleteSchema(env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "缺少表/列 users")
}

// H6 静态：实现文件均 ≤500 行。
func TestP4H6ImplementationFilesWithinLimit(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, readErr := os.ReadFile(name)
		require.NoError(t, readErr)
		lines := strings.Count(string(data), "\n") + 1
		require.LessOrEqual(t, lines, 500, "%s 超过 500 行", name)
	}
}

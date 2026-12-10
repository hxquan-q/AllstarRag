package singletenant

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// newT18Env 构造 T18 测试环境：真实 SQLite 迁移链 + 临时 local 存储。
func newT18Env(t *testing.T) (*Env, string) {
	t.Helper()
	baseDir := t.TempDir()
	t.Setenv("STORAGE_TYPE", "local")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", baseDir)
	t.Setenv("LOCAL_STORAGE_PATH_PREFIX", "")
	t.Setenv("RETRIEVE_DRIVER", "")
	env := newTestEnv(t, newMigratedSQLite(t), false)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	env.ConfirmStorage = "local"
	return env, baseDir
}

// markT18Prerequisites 把 5 个前置步骤写成 completed。
func markT18Prerequisites(t *testing.T, env *Env) {
	t.Helper()
	require.NoError(t, env.ensureStepsTable())
	for _, name := range []string{
		"migrate-models", "migrate-10022", "bootstrap-groups", "merge-users", "transfer-owner",
	} {
		require.NoError(t, env.markRunning(name))
		require.NoError(t, env.markCompleted(name, "{}"))
	}
}

// t18SetConfirm 按当前清单写入指纹与接受孤儿数。
func t18SetConfirm(t *testing.T, env *Env, acceptOrphans int64) *tenantDeletePlan {
	t.Helper()
	plan, err := buildTenantDeletePlan(env)
	require.NoError(t, err)
	env.ConfirmTenants = plan.Digest
	env.AcceptOrphanUsers = acceptOrphans
	env.SnapshotPath = snapshotFixture(t)
	return plan
}

// runT18ViaRegistry 经 runner 执行 delete-tenants，写入主步骤 metadata。
func runT18ViaRegistry(t *testing.T, env *Env, acceptOrphans int64) error {
	t.Helper()
	t18SetConfirm(t, env, acceptOrphans)
	registry := &Registry{Steps: []*Step{{
		Name: "delete-tenants", Title: "删除空间", Deletes: true,
		Implemented: true, Run: RunDeleteTenants,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: "delete-tenants"})
}

// seedT18Data 造出保护空间与两个待删空间的数据、对象、停写行与孤儿账号。
func seedT18Data(t *testing.T, env *Env, baseDir string) {
	t.Helper()
	writeLocalFile(t, baseDir, "10022/kb22/doc.txt", "doc22")
	writeLocalFile(t, baseDir, "10022/res/r22.bin", "res22")
	writeLocalFile(t, baseDir, "10001/kb01/doc.txt", "doc01")
	writeLocalFile(t, baseDir, "10024/kbT/doc.txt", "keep24")

	seedModel(t, env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	insertKnowledgeBase(t, env, "kbP", 10000, "m1", "m1")
	insertKnowledgeBase(t, env, "kbT", 10024, "m1", "m1")
	insertKnowledgeBase(t, env, "kb22", 10022, "m1", "m1")
	insertKnowledgeBase(t, env, "kb01", 10001, "m1", "m1")
	insertKnowledgePath(t, env, "kP", 10000, "kbP", "local://10000/kbP/a.txt", false)
	insertKnowledgePath(t, env, "kT", 10024, "kbT", "local://10024/kbT/doc.txt", false)
	insertKnowledgePath(t, env, "k22", 10022, "kb22", "local://10022/kb22/doc.txt", false)
	insertKnowledgePath(t, env, "k01", 10001, "kb01", "local://10001/kb01/doc.txt", false)

	insertResource(t, env, "r22", 10022, "local://10022/res/r22.bin", "res22", false)
	insertResourceBinding(t, env, "rb22", "r22", 10022, "knowledge", "k22")
	require.NoError(t, env.DB.Exec(
		"INSERT INTO custom_agents (id, name, is_builtin, tenant_id, config) VALUES "+
			"('ag22', 'a', 0, 10022, '{}'), ('ag24', 'b', 0, 10024, '{}')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO sessions (id, tenant_id) VALUES ('s22', 10022)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO messages (id, request_id, session_id, role, content) "+
			"VALUES ('msg22', 'req', 's22', 'user', 'x')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO audit_logs (tenant_id, action) VALUES (10022, 'test.keep')").Error)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO organizations (id, name, owner_id, owner_tenant_id) VALUES ('org22', 'o', 'u1', 10022)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO kb_shares (id, knowledge_base_id, organization_id, shared_by_user_id, source_tenant_id) "+
			"VALUES ('share22', 'kb22', 'org22', 'u1', 10022)").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO user_resource_favorites (user_id, tenant_id, resource_type, resource_id) "+
			"VALUES ('u1', 10024, 'knowledge_base', 'kb22'), ('u1', 10024, 'kb', 'kb22')").Error)

	require.NoError(t, env.DB.Exec(
		"INSERT INTO tenant_api_keys (tenant_id, name, key_hash) VALUES (10022, 'k', 'hash22')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO im_channels (id, tenant_id, agent_id, platform) VALUES ('im22', 10022, 'ag22', 'feishu')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO data_sources (id, tenant_id, knowledge_base_id, name, type) "+
			"VALUES ('ds22', 10022, 'kb22', 'ds', 'feishu')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO sync_logs (id, data_source_id, tenant_id, status) "+
			"VALUES ('sl22', 'ds22', 10022, 'running')").Error)

	seedT17User(t, env, t17UserSeed{ID: "u1", Email: "u1@example.com", Home: 10024})
	seedT17User(t, env, t17UserSeed{
		ID: "u-orphan22", Email: "o22@example.com", Home: 10022,
		Preferences: `{"last_active_tenant_id":10022}`,
	})
	seedT17User(t, env, t17UserSeed{ID: "u-orphan01", Email: "o01@example.com", Home: 10001})
	seedT17Member(t, env, "u1", 10024, "admin", "active", false)
	seedT17Member(t, env, "u-orphan22", 10022, "viewer", "active", false)
	seedT17Member(t, env, "u-orphan01", 10001, "viewer", "active", false)
}

func tenantCount(t *testing.T, env *Env, id uint64) int64 {
	t.Helper()
	var n int64
	require.NoError(t, env.DB.Table("tenants").Where("id = ?", id).Count(&n).Error)
	return n
}

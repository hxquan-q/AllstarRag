package singletenant

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// preflightRun 执行 RunPreflight 并收集输出。
func preflightRun(t *testing.T, env *Env) (StepResult, string, error) {
	t.Helper()
	buf := &bytes.Buffer{}
	env.Out = buf
	result, err := RunPreflight(context.Background(), env)
	return result, buf.String(), err
}

func seedPreflightBase(t *testing.T, env *Env) {
	t.Helper()
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	insertUser(t, env.DB, "u-owner", 10024)
	insertUser(t, env.DB, "u-admin", 10024)
	insertUser(t, env.DB, "u-source", 10022)
	insertMember(t, env.DB, "u-owner", 10024, "owner", "active")
	insertMember(t, env.DB, "u-admin", 10024, "admin", "active")
	insertMember(t, env.DB, "u-source", 10022, "viewer", "active")
	require.NoError(t, env.DB.Exec(
		"INSERT INTO models (id, tenant_id, name, type, source, parameters) "+
			"VALUES ('m-target', 10024, 'shared-model', 'embedding', 'remote', '{}')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO models (id, tenant_id, name, type, source, parameters) "+
			"VALUES ('m-src', 10001, 'shared-model', 'embedding', 'remote', '{}')").Error)
	require.NoError(t, env.DB.Exec(
		"INSERT INTO knowledge_bases (id, name, tenant_id, embedding_model_id, summary_model_id) "+
			"VALUES ('kb-target', 'kb', 10024, 'm-target', 'm-target')").Error)
	insertKnowledge(t, env.DB, "k-target", 10024)
}

// AC-3：真实迁移链上 preflight 通过，并输出目标/源计数与冲突预检。
func TestPreflightPassAndCounts(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedPreflightBase(t, env)

	result, out, err := preflightRun(t, env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["target_members_active"])
	require.EqualValues(t, 1, result.Counts["target_owners"])
	require.EqualValues(t, 1, result.Counts["target_models"])
	require.EqualValues(t, 1, result.Counts["target_knowledge_bases"])
	require.EqualValues(t, 1, result.Counts["target_knowledges"])
	require.EqualValues(t, 1, result.Counts["source_10001_models"])
	require.EqualValues(t, 0, result.Counts["source_10022_models"])
	require.EqualValues(t, 1, result.Counts["source_10022_members_active"])
	require.Contains(t, result.Notes, "preflight 通过")
	require.Contains(t, out, "[PASS] owner 唯一索引")
	require.Contains(t, out, "预检结论：PASS")
	require.Contains(t, out, "[WARN] 模型重名预检：1 个模型与目标空间重名")
}

// AC-5/D-12/M5：跑真实 SQLite 迁移链后，owner 部分唯一索引来自迁移而不是 AutoMigrate。
func TestOwnerPartialIndexFromMigrationChain(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10024, 10001)

	var definition string
	require.NoError(t, env.DB.Table("sqlite_master").Select("sql").
		Where("type = ? AND name = ?", "index", ownerUniqueIndex).
		Scan(&definition).Error)
	require.Contains(t, strings.ToUpper(definition), "UNIQUE")
	require.Contains(t, strings.ReplaceAll(definition, " ", ""), "role='owner'")
	require.Contains(t, strings.ToUpper(definition), "DELETED_AT IS NULL")

	insertMember(t, env.DB, "owner-1", 10024, "owner", "active")
	err := env.DB.Exec(
		"INSERT INTO tenant_members (user_id, tenant_id, role, status) VALUES ('owner-2', 10024, 'owner', 'active')",
	).Error
	require.Error(t, err, "部分唯一索引必须阻止同空间第二个未删除 owner")

	// 软删 owner 不占用索引；其他空间 owner 不受影响。
	require.NoError(t, env.DB.Exec(
		"INSERT INTO tenant_members (user_id, tenant_id, role, status, deleted_at) "+
			"VALUES ('owner-old', 10024, 'owner', 'active', CURRENT_TIMESTAMP)").Error)
	insertMember(t, env.DB, "owner-other", 10001, "owner", "active")
}

// D6：SQLite 未显式传 --expected-schema-version 必须失败并读出实际版本。
// 新文案只保留「必须显式传 + 当前库版本 N + 不自动补跑」，
// 不再出现「若按 PG 默认……要求 139」；实现未到前本用例预期 RED。
func TestPreflightFailsOnSchemaVersion(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	var head int64
	require.NoError(t, env.DB.Raw("SELECT version FROM schema_migrations").Scan(&head).Error)
	env.ExpectedSchemaVersion = 0 // 未显式传

	_, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "preflight 有 1 项失败")
	require.Contains(t, out, "SQLite 必须显式传 --expected-schema-version")
	require.Contains(t, out, fmt.Sprintf("当前库版本 %d", head))
	require.Contains(t, out, "不自动补跑迁移")
	require.NotContains(t, out, "若按 PG 默认")
	require.NotContains(t, out, "139", "SQLite 文案不得再出现 PG 默认版本 139")
}

// D5：SQLite 显式传迁移链 head 必须 PASS；显式传 head+1 必须 FAIL。
// head 从 schema_migrations 读出，不硬编码 56。
func TestPreflightExplicitSQLiteVersionPasses(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	var head int64
	require.NoError(t, env.DB.Raw("SELECT version FROM schema_migrations").Scan(&head).Error)
	require.Positive(t, head)

	env.ExpectedSchemaVersion = head
	_, out, err := preflightRun(t, env)
	require.NoError(t, err)
	require.Contains(t, out, fmt.Sprintf("schema 版本：%d（符合预期）", head))

	env.ExpectedSchemaVersion = head + 1
	_, out, err = preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out,
		fmt.Sprintf("当前 %d，要求 %d；工具不会自动补跑迁移", head, head+1))
}

// AC-3：schema_migrations.dirty=true 必须失败。
func TestPreflightFailsOnDirtySchema(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	require.NoError(t, env.DB.Exec("UPDATE schema_migrations SET dirty = 1").Error)

	_, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out, "dirty=true；先用应用迁移/人工修复，工具不会自动补跑")
}

// AC-3/F8：owner 索引缺失或不是 role='owner' 部分索引都必须失败。
func TestPreflightFailsWhenOwnerIndexMissing(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)

	require.NoError(t, env.DB.Exec("DROP INDEX "+ownerUniqueIndex).Error)
	_, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out, "缺少 "+ownerUniqueIndex)

	require.NoError(t, env.DB.Exec(
		"CREATE UNIQUE INDEX "+ownerUniqueIndex+" ON tenant_members(tenant_id)").Error)
	_, out, err = preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out, "缺少 role='owner' 部分条件")
}

// AC-3/F8：RETRIEVE_DRIVER 为空必须失败。
func TestPreflightFailsWithoutRetrieveDriver(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	t.Setenv("RETRIEVE_DRIVER", "   ")

	_, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out, "RETRIEVE_DRIVER 为空")
}

// AC-3：受保护空间 10000/10024 与源空间 10001/10022 缺失都必须失败。
func TestPreflightFailsOnMissingTenants(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000)

	_, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.Contains(t, out, "受保护空间 10024：缺失（硬保护空间必须存在）")
	require.Contains(t, out, "源空间 10001：缺失（迁移源空间）")
	require.Contains(t, out, "源空间 10022：缺失（迁移源空间）")
}

// AC-3：多 owner 与目标空间多 owner 冲突必须 FAIL 并输出计数。
func TestPreflightOwnerConflict(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	seedTenants(t, env.DB, 10000, 10001, 10022, 10024)
	require.NoError(t, env.DB.Exec("DROP INDEX "+ownerUniqueIndex).Error)
	insertMember(t, env.DB, "owner-a", 10024, "owner", "active")
	insertMember(t, env.DB, "owner-b", 10024, "owner", "active")

	result, out, err := preflightRun(t, env)
	require.Error(t, err)
	require.EqualValues(t, 2, result.Counts["target_owners"])
	require.Contains(t, out, "每空间唯一 owner：1 个空间存在多个 owner")
	require.Contains(t, out, "目标空间有 2 个 owner，违反每空间唯一 owner")
}

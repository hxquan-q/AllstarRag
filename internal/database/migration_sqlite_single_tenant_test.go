package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// T01：single-tenant 权限组 SQLite 迁移 000056。
//
// 在真实迁移后的 schema 上验证部分唯一索引行为（M5），而不是只查 sqlite_master：
//   - 同租户同非空 department_key 只能一行；空 department_key 可多行；
//   - 每租户最多一个 is_all_members 组，不同租户互不影响；
//   - 成员/绑定/个人例外复合主键唯一；
//   - 个人例外无 effect/deny 列（M4），成员表不加 employees 列；
//   - up/down SQL 可重复执行（幂等），down 后回滚干净。

const (
	singleTenantTestTenantA = 9101
	singleTenantTestTenantB = 9102
)

func TestSQLiteSingleTenantPermissionSchema(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "single-tenant.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))
	// migrator 重复执行不报错（ErrNoChange 由 runner 吞掉）。
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)

	// 5 张表与关键索引真实存在。
	for _, table := range []string{
		"permission_groups",
		"permission_group_members",
		"permission_group_agents",
		"permission_group_knowledge_bases",
		"permission_user_grants",
	} {
		require.Truef(t, sqliteTableExists(t, db, table), "迁移后表 %s 必须存在", table)
	}
	require.True(t, sqliteIndexExists(t, db, "uq_permission_groups_dept"))
	require.True(t, sqliteIndexExists(t, db, "uq_permission_groups_all"))
	// REVIEW-FIX L8：成员表 (tenant_id, user_id) 索引，支撑按租户+用户反查。
	require.True(t, sqliteIndexExists(t, db, "idx_permission_group_members_tenant_user"))

	// 个人例外只支持 allow：不得有 effect/deny 列。
	for _, column := range []string{"effect", "deny", "denied"} {
		require.Falsef(t,
			sqliteColumnExists(t, db, "permission_user_grants", column),
			"permission_user_grants 不应有 %s 列（M4）", column)
	}
	// 组成员唯一事实源是 permission_group_members，不在组表挂 employees 列。
	require.False(t, sqliteColumnExists(t, db, "permission_groups", "employees"))
	require.False(t, sqliteColumnExists(t, db, "permission_group_members", "employees"))

	// (tenant_id, department_key) 非空唯一：重复插入被拒。
	insertGroup(t, db, "g-dept-1", singleTenantTestTenantA, "dept-hr", false)
	_, err := db.Exec(
		`INSERT INTO permission_groups (id, tenant_id, name, department_key) VALUES (?, ?, ?, ?)`,
		"g-dept-2", singleTenantTestTenantA, "hr dup", "dept-hr")
	require.Error(t, err, "同租户同 department_key 的第二个组必须被部分唯一索引拒绝")

	// 空 department_key 不参与唯一：可插入多行。
	insertGroup(t, db, "g-empty-1", singleTenantTestTenantA, "", false)
	insertGroup(t, db, "g-empty-2", singleTenantTestTenantA, "", false)

	// 每租户唯一全员组：同租户第二个 is_all_members 被拒。
	insertGroup(t, db, "g-all-a", singleTenantTestTenantA, "", true)
	_, err = db.Exec(
		`INSERT INTO permission_groups (id, tenant_id, name, is_all_members) VALUES (?, ?, ?, ?)`,
		"g-all-a2", singleTenantTestTenantA, "second all", true)
	require.Error(t, err, "同租户第二个全员组必须被部分唯一索引拒绝")

	// 不同租户的全员组互不影响。
	insertGroup(t, db, "g-all-b", singleTenantTestTenantB, "", true)

	// 成员/绑定/个人例外复合唯一：重复主键被拒。
	require.NoError(t, execInsert(db,
		`INSERT INTO permission_group_members (group_id, user_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "u-1", singleTenantTestTenantA))
	require.Error(t, execInsert(db,
		`INSERT INTO permission_group_members (group_id, user_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "u-1", singleTenantTestTenantA), "成员重复行必须被复合主键拒绝")

	require.NoError(t, execInsert(db,
		`INSERT INTO permission_group_agents (group_id, agent_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "a-1", singleTenantTestTenantA))
	require.Error(t, execInsert(db,
		`INSERT INTO permission_group_agents (group_id, agent_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "a-1", singleTenantTestTenantA), "agent 绑定重复行必须被复合主键拒绝")

	require.NoError(t, execInsert(db,
		`INSERT INTO permission_group_knowledge_bases (group_id, kb_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "kb-1", singleTenantTestTenantA))
	require.Error(t, execInsert(db,
		`INSERT INTO permission_group_knowledge_bases (group_id, kb_id, tenant_id) VALUES (?, ?, ?)`,
		"g-dept-1", "kb-1", singleTenantTestTenantA), "KB 绑定重复行必须被复合主键拒绝")

	require.NoError(t, execInsert(db,
		`INSERT INTO permission_user_grants (user_id, tenant_id, resource_type, resource_id)
		 VALUES (?, ?, ?, ?)`, "u-1", singleTenantTestTenantA, "kb", "kb-1"))
	require.Error(t, execInsert(db,
		`INSERT INTO permission_user_grants (user_id, tenant_id, resource_type, resource_id)
		 VALUES (?, ?, ?, ?)`, "u-1", singleTenantTestTenantA, "kb", "kb-1"),
		"个人例外重复行必须被复合主键拒绝")
	// 主键必须含 tenant_id：不同租户给同一用户授权同一资源不得互相吞掉（M3）。
	require.NoError(t, execInsert(db,
		`INSERT INTO permission_user_grants (user_id, tenant_id, resource_type, resource_id)
		 VALUES (?, ?, ?, ?)`, "u-1", singleTenantTestTenantB, "kb", "kb-1"),
		"跨租户同 (user_id, resource_type, resource_id) 不得冲突")
	var grantCount int64
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM permission_user_grants`).Scan(&grantCount))
	require.EqualValues(t, 2, grantCount, "两个租户的个人例外都必须真实落库")

	// up SQL 不改既有表、不回填数据：只允许 CREATE 语句。
	upSQL := readMigrationSQL(t, repoRoot, "sqlite", "000056_single_tenant_permissions.up.sql")
	assertOnlyCreateStatements(t, upSQL)

	// down → 表与索引全部清理；再 up 一次仍然成功（幂等）。
	downSQL := readMigrationSQL(t, repoRoot, "sqlite", "000056_single_tenant_permissions.down.sql")
	_, err = db.Exec(downSQL)
	require.NoError(t, err)
	for _, table := range []string{
		"permission_groups",
		"permission_group_members",
		"permission_group_agents",
		"permission_group_knowledge_bases",
		"permission_user_grants",
	} {
		require.Falsef(t, sqliteTableExists(t, db, table), "down 后表 %s 必须删除", table)
	}

	_, err = db.Exec(upSQL)
	require.NoError(t, err)
	require.True(t, sqliteTableExists(t, db, "permission_groups"), "down 后再 up 必须重建表")
}

func insertGroup(t *testing.T, db *sql.DB, id string, tenantID int64, departmentKey string, allMembers bool) {
	t.Helper()
	all := 0
	if allMembers {
		all = 1
	}
	require.NoError(t, execInsert(db,
		`INSERT INTO permission_groups (id, tenant_id, name, department_key, is_all_members)
		 VALUES (?, ?, ?, ?, ?)`, id, tenantID, id, departmentKey, all))
}

func execInsert(db *sql.DB, query string, args ...any) error {
	_, err := db.Exec(query, args...)
	return err
}

func readMigrationSQL(t *testing.T, repoRoot, dialect, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "migrations", dialect, name))
	require.NoError(t, err)
	return string(data)
}

// assertOnlyCreateStatements 粗略证明 up SQL 只建新对象：没有 ALTER/UPDATE/
// INSERT/DELETE 等会改动既有表或回填数据的语句。
func assertOnlyCreateStatements(t *testing.T, sqlText string) {
	t.Helper()
	upper := strings.ToUpper(sqlText)
	for _, forbidden := range []string{"ALTER TABLE", "INSERT INTO", "UPDATE ", "DELETE FROM", "DROP TABLE"} {
		require.NotContains(t, upper, forbidden, "000056 up SQL 不应包含 %q（不改既有表/不回填）", forbidden)
	}
}

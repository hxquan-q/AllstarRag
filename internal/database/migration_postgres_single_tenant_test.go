package database

import (
	"database/sql"
	"os"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/stretchr/testify/require"
)

// T01：versioned 迁移 000139_single_tenant_permissions 的 PostgreSQL 方言对齐版。
//
// 只有设置 WEKNORA_MIGRATION_TEST_POSTGRES_DSN 指向一次性库才执行（方式见
// TestPostgresMigrationsServeAgentHistory 头注）。SQLite 用例已覆盖部分唯一
// 索引行为；本用例在真实 PostgreSQL 上复核 000139 的部分索引（非空
// department_key 唯一、每租户唯一全员组）与 down/up。
func TestPostgresSingleTenantPermissionSchema(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_MIGRATION_TEST_POSTGRES_DSN to run PostgreSQL migration tests")
	}
	root := sqliteRepoRoot(t)
	chdirAndRestore(t, root)

	m, err := migrate.New("file://migrations/versioned", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	require.NoError(t, ignoreNoChange(m.Migrate(versionedMigrationBefore(t, root, 139))))

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))

	for _, table := range []string{
		"permission_groups",
		"permission_group_members",
		"permission_group_agents",
		"permission_group_knowledge_bases",
		"permission_user_grants",
	} {
		var n int
		require.NoError(t, db.QueryRow(
			`SELECT COUNT(*) FROM information_schema.tables
			 WHERE table_schema = current_schema() AND table_name = $1`, table).Scan(&n))
		require.Equalf(t, 1, n, "迁移后表 %s 必须存在", table)
	}

	tenantA, tenantB := 9301, 9302
	exec := func(query string, args ...any) error {
		_, execErr := db.Exec(query, args...)
		return execErr
	}

	require.NoError(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, department_key) VALUES ($1,$2,$3,$4)`,
		"pg-g1", tenantA, "hr", "dept-hr"))
	require.Error(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, department_key) VALUES ($1,$2,$3,$4)`,
		"pg-g2", tenantA, "hr dup", "dept-hr"), "同租户同非空 department_key 必须被部分唯一索引拒绝")

	require.NoError(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, department_key) VALUES ($1,$2,$3,$4)`,
		"pg-empty1", tenantA, "e1", ""))
	require.NoError(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, department_key) VALUES ($1,$2,$3,$4)`,
		"pg-empty2", tenantA, "e2", ""))

	require.NoError(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, is_all_members) VALUES ($1,$2,$3,$4)`,
		"pg-all-a", tenantA, "all a", true))
	require.Error(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, is_all_members) VALUES ($1,$2,$3,$4)`,
		"pg-all-a2", tenantA, "all a2", true), "同租户第二个全员组必须被部分唯一索引拒绝")
	require.NoError(t, exec(
		`INSERT INTO permission_groups (id, tenant_id, name, is_all_members) VALUES ($1,$2,$3,$4)`,
		"pg-all-b", tenantB, "all b", true), "不同租户的全员组互不影响")

	// down / up 一圈：000139 的 down 能干净回滚，up 能重建。
	require.NoError(t, ignoreNoChange(m.Steps(-1)))
	var n int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = current_schema() AND table_name = 'permission_groups'`).Scan(&n))
	require.Zero(t, n, "down 后 permission_groups 必须删除")
	require.NoError(t, ignoreNoChange(m.Steps(1)))
}

package singletenant

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// sqliteMigrationHead 是 SQLite 单租户迁移链当前最新版本。
// PG 对应版本为 139；SQLite 主链只到 56（见 internal/database 的版本断言）。
const sqliteMigrationHead int64 = 56

// repoRoot 定位仓库根目录：本包位于 internal/migration/singletenant。
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	return root
}

// runSQLiteMigrations 用真实 migrations/sqlite 主链（不是 AutoMigrate）建库。
func runSQLiteMigrations(t *testing.T, dbPath string) {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	driver, err := sqlite3migrate.WithInstance(sqlDB, &sqlite3migrate.Config{})
	require.NoError(t, err)
	source := "file://" + filepath.ToSlash(filepath.Join(repoRoot(t), "migrations", "sqlite"))
	migrator, err := migrate.NewWithDatabaseInstance(source, "sqlite3", driver)
	require.NoError(t, err)
	require.NoError(t, migrator.Up())
	_, _ = migrator.Close()
}

// newMigratedSQLite 返回一个已跑完整 SQLite 迁移链的临时库路径。
func newMigratedSQLite(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "weknora.db")
	runSQLiteMigrations(t, dbPath)
	return dbPath
}

// openMigratedGorm 以与工具相同的 DSN 打开真实迁移库。
func openMigratedGorm(t *testing.T, dbPath string) *gorm.DB {
	t.Helper()
	return openGormFile(t, dbPath)
}

func openGormFile(t *testing.T, dbPath string) *gorm.DB {
	t.Helper()
	dsn := dbPath + "?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// newTestEnv 构造测试用 Env，并把 DB_PATH 指向临时库，
// 使 SQLite 锁文件不会落到工作目录的 ./data/ 下。
func newTestEnv(t *testing.T, dbPath string, dryRun bool) *Env {
	t.Helper()
	t.Setenv("DB_PATH", dbPath)
	// 默认 postgres 驱动：SQLite 测试库没有 embeddings 表，向量检查只会 WARN。
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	return &Env{
		DB:                    openMigratedGorm(t, dbPath),
		Dialect:               DialectSQLite,
		DryRun:                dryRun,
		Out:                   io.Discard,
		TargetTenantID:        ProtectedTenantIDMain,
		SourceModelTenantID:   DefaultSourceModelTenantID,
		SourceSpaceTenantID:   DefaultSourceSpaceTenantID,
		ExpectedSchemaVersion: sqliteMigrationHead,
	}
}

// seedTenants 插入空间行；迁移链的 tenants 只要求 name/business 非空。
func seedTenants(t *testing.T, db *gorm.DB, ids ...uint64) {
	t.Helper()
	for _, id := range ids {
		err := db.Exec(
			"INSERT INTO tenants (id, name, business) VALUES (?, ?, ?)",
			id, fmt.Sprintf("space-%d", id), "t14-test",
		).Error
		require.NoError(t, err)
	}
}

// insertMember 插入一条成员关系。
func insertMember(t *testing.T, db *gorm.DB, userID string, tenantID uint64, role, status string) {
	t.Helper()
	err := db.Exec(
		"INSERT INTO tenant_members (user_id, tenant_id, role, status, joined_at) "+
			"VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)",
		userID, tenantID, role, status,
	).Error
	require.NoError(t, err)
}

// insertUser 插入用户；home 可为 nil。
func insertUser(t *testing.T, db *gorm.DB, id string, home any) {
	t.Helper()
	err := db.Exec(
		"INSERT INTO users (id, username, email, password_hash, tenant_id) VALUES (?, ?, ?, 'x', ?)",
		id, "u-"+id, id+"@example.com", home,
	).Error
	require.NoError(t, err)
}

// insertKnowledge 插入一条最小 knowledges 行（用于残留用例）。
func insertKnowledge(t *testing.T, db *gorm.DB, id string, tenantID uint64) {
	t.Helper()
	err := db.Exec(
		"INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, source) "+
			"VALUES (?, ?, ?, 'document', ?, 'manual')",
		id, tenantID, "kb-"+id, "title-"+id,
	).Error
	require.NoError(t, err)
}

// writeTestFile 写入测试文件并返回其路径。
func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// dryRunFixtureDDL 是 dry-run 整链所需的最小表结构。
// 用 GORM 自己的建表 SQL（反引号列名）避免 SQLite HasColumn 的
// 「source_tenant_id 被当成 tenant_id」误判，从而让 dry-run 用例只验证零写。
var dryRunFixtureDDL = []string{
	`CREATE TABLE schema_migrations (version INTEGER, dirty BOOLEAN)`,
	`CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, business TEXT)`,
	`CREATE TABLE users (id TEXT PRIMARY KEY, tenant_id INTEGER, ` +
		`is_system_admin BOOLEAN NOT NULL DEFAULT 0, can_access_all_tenants BOOLEAN NOT NULL DEFAULT 0)`,
	`CREATE TABLE tenant_members (user_id TEXT, tenant_id INTEGER, role TEXT, status TEXT, deleted_at DATETIME)`,
	`CREATE UNIQUE INDEX idx_tenant_members_tenant_owner_unique ON tenant_members(tenant_id) ` +
		`WHERE role = 'owner' AND deleted_at IS NULL`,
	`CREATE TABLE models (id TEXT PRIMARY KEY, tenant_id INTEGER, name TEXT, type TEXT, ` +
		`is_builtin BOOLEAN NOT NULL DEFAULT 0, managed_by TEXT NOT NULL DEFAULT '', ` +
		`is_default BOOLEAN NOT NULL DEFAULT 0, deleted_at DATETIME, updated_at DATETIME)`,
	`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, ` +
		`embedding_model_id TEXT, summary_model_id TEXT, deleted_at DATETIME)`,
	`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, ` +
		`type TEXT, title TEXT, source TEXT, deleted_at DATETIME)`,
	`CREATE TABLE custom_agents (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)`,
	`CREATE TABLE permission_groups (id TEXT PRIMARY KEY, tenant_id INTEGER)`,
	`CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)`,
	`CREATE TABLE resources (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)`,
	`CREATE TABLE sessions (id TEXT PRIMARY KEY, tenant_id INTEGER)`,
	`CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, content TEXT)`,
	`CREATE TABLE audit_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id INTEGER, action TEXT)`,
}

// newDryRunEnv 构造一个满足 preflight/verify 最小列需求的 dry-run 环境。
func newDryRunEnv(t *testing.T) *Env {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "dryrun-fixture.db")
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	db := openGormFile(t, dbPath)
	for _, ddl := range dryRunFixtureDDL {
		require.NoError(t, db.Exec(ddl).Error)
	}
	require.NoError(t, db.Exec(
		"INSERT INTO schema_migrations (version, dirty) VALUES (?, ?)",
		sqliteMigrationHead, false).Error)
	return &Env{
		DB:                    db,
		Dialect:               DialectSQLite,
		DryRun:                true,
		Out:                   io.Discard,
		PreMigration:          true,
		TargetTenantID:        ProtectedTenantIDMain,
		SourceModelTenantID:   DefaultSourceModelTenantID,
		SourceSpaceTenantID:   DefaultSourceSpaceTenantID,
		ExpectedSchemaVersion: sqliteMigrationHead,
	}
}

// newMinimalVerifyEnv 构造只含 verify 相关表的最小环境（GORM 建表）。
func newMinimalVerifyEnv(t *testing.T) *Env {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "verify-minimal.db")
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("RETRIEVE_DRIVER", "")
	db := openGormFile(t, dbPath)
	for _, ddl := range []string{
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, business TEXT)`,
		`CREATE TABLE audit_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id INTEGER, action TEXT)`,
		`CREATE TABLE docs (id TEXT PRIMARY KEY, tenant_id INTEGER)`,
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, tenant_id INTEGER)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, content TEXT)`,
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER)`,
		`CREATE TABLE embeddings (id TEXT PRIMARY KEY, knowledge_id TEXT, ` +
			`knowledge_base_id TEXT, source_id TEXT, dimension INTEGER)`,
	} {
		require.NoError(t, db.Exec(ddl).Error)
	}
	return &Env{DB: db, Dialect: DialectSQLite, Out: io.Discard}
}

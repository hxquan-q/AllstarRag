package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/internal/database"
	singletenant "github.com/Tencent/WeKnora/internal/migration/singletenant"
)

// H-1 CLI 级：经 main 的 preflight 在源空间已删除、存在 completed
// delete-tenants:* 子步骤时降 WARN 且整体 PASS。
func TestR1CLIPreflightAfterPartialDelete(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	prev, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(repoRoot))
	t.Cleanup(func() { _ = os.Chdir(prev) })

	dbPath := filepath.Join(t.TempDir(), "preflight.db")
	require.NoError(t, database.RunMigrationsWithOptions(
		"sqlite3://unused", database.MigrationOptions{SQLiteDBPath: dbPath}))

	db, err := gorm.Open(sqlite.Open(dbPath+"?_busy_timeout=5000"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants (id, name, business) VALUES (10000, 'p', 't'), (10024, 'm', 't')").Error)
	require.NoError(t, db.Exec(
		"CREATE TABLE single_tenant_migration_steps ("+
			"step VARCHAR(128) PRIMARY KEY, status VARCHAR(16) NOT NULL, "+
			"started_at TEXT, finished_at TEXT, error TEXT NOT NULL DEFAULT '', "+
			"metadata TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL)").Error)
	require.NoError(t, db.Exec(
		"INSERT INTO single_tenant_migration_steps (step, status, updated_at) "+
			"VALUES ('delete-tenants:10001', 'completed', '2026-01-01T00:00:00Z')").Error)

	t.Setenv("DB_DRIVER", "sqlite")
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	opts := &options{expectedSchemaVersion: 56}
	env := newEnv(opts, "preflight")
	buf := &bytes.Buffer{}
	env.Out = buf

	require.NoError(t, runWithDB(singletenant.DefaultRegistry(), "preflight", opts, env))
	out := buf.String()
	require.Contains(t, out, "源空间 10001：已删除（delete-tenants 已部分完成，重跑允许）")
	require.Contains(t, out, "预检结论：PASS")
}

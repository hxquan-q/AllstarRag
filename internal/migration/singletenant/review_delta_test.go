package singletenant

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// F7 强化（2026-12-10 监管者 delta，队长采纳）：
// --confirm-db 的 PG identity 必须是 host:port/dbname@<system_identifier 前 8 位>，
// 只比 current_database() 不够（8084/8085 都可能叫 WeKnora）。
// 当前实现只查 current_database()，本用例预期失败，作为实现缺陷证据。
func TestPGConfirmIdentityIncludesSystemIdentifier(t *testing.T) {
	t.Setenv("DB_HOST", "db.internal")
	t.Setenv("DB_PORT", "5432")
	t.Setenv("DB_NAME", "WeKnora")

	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT current_database\(\)`).
		WillReturnRows(sqlmock.NewRows([]string{"current_database"}).AddRow("WeKnora"))
	const systemIdentifier = "7341234567890123456"
	mock.ExpectQuery(`(?i)SELECT\s+.*system_identifier.*FROM\s+pg_control_system`).
		WillReturnRows(sqlmock.NewRows([]string{"system_identifier"}).AddRow(systemIdentifier))

	description, identity, err := ConnectionInfo(db, DialectPostgres)
	require.NoError(t, err)
	require.Equal(t, "db.internal:5432/WeKnora@"+systemIdentifier[:8], identity,
		"identity 必须包含 system_identifier 前 8 位，不能只比 current_database()")
	require.Contains(t, description, systemIdentifier[:8],
		"连接描述必须带 system_identifier 前 8 位")
	require.NoError(t, mock.ExpectationsWereMet(),
		"必须查询 pg_control_system().system_identifier")
}

// F7：SQLite 的 --confirm-db identity 仍是数据库绝对路径。
func TestSQLiteConfirmIdentityIsAbsolutePath(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	absPath, err := filepath.Abs(dbPath)
	require.NoError(t, err)

	description, identity, err := ConnectionInfo(env.DB, DialectSQLite)
	require.NoError(t, err)
	require.Equal(t, absPath, identity)
	require.Contains(t, description, "sqlite path="+absPath)
}

// F7：错误信息不得把拼好的完整 identity 作为 --confirm-db 答案打印。
// 当前 main.go 用 `--confirm-db=%q（当前实际库 %q）` 同时打印答案，预期失败。
func TestConfirmDBErrorDoesNotPrintFullAnswer(t *testing.T) {
	path := filepath.Join(repoRoot(t), "cmd", "single-tenant-migrate", "main.go")
	source, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(source), "--confirm-db=%q",
		"错误信息不得打印拼好的完整 identity；只打印当前连接描述（host/port/dbname、sysid 前 8 位）")
}

// Qdrant 集合上限：>20 个 collection 不得静默截断，必须全部检查或显式 FAIL/WARN。
// 当前 vectors.go 用 `index >= qdrantMaxCollections` 静默 break，预期失败。
func TestQdrantCollectionsOverCapAreNotSilentlySkipped(t *testing.T) {
	collections := make([]string, 0, qdrantMaxCollections+5)
	for i := 0; i <= qdrantMaxCollections+4; i++ {
		collections = append(collections, fmt.Sprintf("weknora_embeddings_%d", 100+i))
	}
	matched := matchQdrantCollections("weknora_embeddings", collections)
	require.Len(t, matched, len(collections), "匹配阶段不得丢弃 collection")

	source, err := os.ReadFile("vectors.go")
	require.NoError(t, err)
	require.NotContains(t, string(source), "index >= qdrantMaxCollections",
		"超过上限时不得静默 break；应全部检查或显式 FAIL/WARN")
}

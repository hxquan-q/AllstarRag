package singletenant

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// F7 强化（2026-12-10 监管者 delta + D6，队长采纳）：
// --confirm-db 的 PG identity 必须是 host:port/dbname@<完整 system_identifier>，
// 只比 current_database() 不够（8084/8085 都可能叫 WeKnora）。
// D6 契约：identity 用完整 sysid，不再取前 8 位；实现未到前本用例预期 RED。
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

	description, identity, err := ConnectionInfo(db, DialectPostgres, false)
	require.NoError(t, err)
	require.Equal(t, "db.internal:5432/WeKnora@"+systemIdentifier, identity,
		"identity 必须使用完整 system_identifier，不能只比 current_database() 或截 8 位")
	require.Contains(t, description, systemIdentifier,
		"连接描述必须带完整 system_identifier")
	require.NoError(t, mock.ExpectationsWereMet(),
		"必须查询 pg_control_system().system_identifier")
}

// D6：PG 读不到 system_identifier（非超级用户/无 pg_monitor）时 identity 必须 fail-closed，
// 错误要能指名 system_identifier，不能退化成只比库名。
func TestPGConnectionInfoFailsClosedWhenSystemIdentifierUnreadable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT current_database\(\)`).
		WillReturnRows(sqlmock.NewRows([]string{"current_database"}).AddRow("WeKnora"))
	mock.ExpectQuery(`(?i)SELECT\s+.*system_identifier.*FROM\s+pg_control_system`).
		WillReturnError(errors.New("permission denied for function pg_control_system"))

	_, _, err = ConnectionInfo(db, DialectPostgres, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "system_identifier")
}

// D6：preflight 必须提前读取 system_identifier，把「执行账号读不到 sysid」暴露为 FAIL，
// 不能等 apply 阶段才由 ConnectionInfo 报错。实现未到前本用例预期 RED。
func TestPreflightChecksSystemIdentifierReadable(t *testing.T) {
	source, err := os.ReadFile("preflight.go")
	require.NoError(t, err)
	text := string(source)
	index := strings.Index(text, "pg_control_system")
	require.GreaterOrEqual(t, index, 0, "preflight 必须查询 pg_control_system().system_identifier")

	start := index - 400
	if start < 0 {
		start = 0
	}
	end := index + 800
	if end > len(text) {
		end = len(text)
	}
	require.Contains(t, text[start:end], "checkFail",
		"system_identifier 读取失败必须在 preflight 报 FAIL，而不是 WARN/跳过")
	require.Contains(t, text[start:end], "system_identifier")
}

// F7：SQLite 的 --confirm-db identity 仍是数据库绝对路径。
func TestSQLiteConfirmIdentityIsAbsolutePath(t *testing.T) {
	dbPath := newMigratedSQLite(t)
	env := newTestEnv(t, dbPath, true)
	absPath, err := filepath.Abs(dbPath)
	require.NoError(t, err)

	description, identity, err := ConnectionInfo(env.DB, DialectSQLite, false)
	require.NoError(t, err)
	require.Equal(t, absPath, identity)
	require.Contains(t, description, "sqlite path="+absPath)
}

// F7/D6：错误信息不得把拼好的完整 identity 作为 --confirm-db 答案打印；
// 只打印当前连接描述（host/port/dbname、完整 sysid 组件）。
func TestConfirmDBErrorDoesNotPrintFullAnswer(t *testing.T) {
	path := filepath.Join(repoRoot(t), "cmd", "single-tenant-migrate", "main.go")
	source, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(source), "--confirm-db=%q",
		"错误信息不得打印拼好的完整 identity；只打印当前连接描述")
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

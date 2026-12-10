package singletenant

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func newPostgresSQLMock(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	return db, mock
}

// D7：只读命令的 ConnectionInfo 在 sysid 读不到时不报错，
// identity 留空，描述写 sysid=<不可读>，让 preflight/verify 继续诊断。
func TestReadOnlyConnectionInfoToleratesUnreadableSysid(t *testing.T) {
	t.Setenv("DB_HOST", "db.internal")
	t.Setenv("DB_PORT", "5432")
	t.Setenv("DB_NAME", "WeKnora")
	db, mock := newPostgresSQLMock(t)
	mock.ExpectQuery(`SELECT current_database\(\)`).
		WillReturnRows(sqlmock.NewRows([]string{"current_database"}).AddRow("WeKnora"))
	mock.ExpectQuery(`(?i)SELECT\s+.*system_identifier.*FROM\s+pg_control_system`).
		WillReturnError(errors.New("permission denied for function pg_control_system"))

	description, identity, err := ConnectionInfo(db, DialectPostgres, true)
	require.NoError(t, err)
	require.Empty(t, identity)
	require.Contains(t, description, "sysid=<不可读>")
	require.Contains(t, description, "dbname=WeKnora")
	require.NoError(t, mock.ExpectationsWereMet())
}

// D7：只读 preflight 必须把 sysid 不可读报 FAIL，并提示需要超级用户或 pg_monitor。
func TestCheckSystemIdentifierReportsFailWhenUnreadable(t *testing.T) {
	db, mock := newPostgresSQLMock(t)
	mock.ExpectQuery(`(?i)SELECT\s+.*system_identifier.*FROM\s+pg_control_system`).
		WillReturnError(errors.New("permission denied for function pg_control_system"))

	report := &preflightReport{}
	checkSystemIdentifier(&Env{DB: db, Dialect: DialectPostgres}, report)
	require.Equal(t, 1, report.failures())
	require.Len(t, report.items, 1)
	require.Equal(t, checkFail, report.items[0].status)
	require.Contains(t, report.items[0].detail, "超级用户")
	require.Contains(t, report.items[0].detail, "pg_monitor")

	// SQLite 不需要 sysid：不查库、不产出检查项。
	sqliteReport := &preflightReport{}
	checkSystemIdentifier(&Env{Dialect: DialectSQLite}, sqliteReport)
	require.Empty(t, sqliteReport.items)
}

// D7：--apply 在 identity 为空时必须拒绝，错误含权限提示且不打印拼好的确认值；
// identity 不符也必须拒绝（SQLite 行为由 cmd 包 TestApplyRequiresConfirmDB 覆盖）。
// runWithDB 内部直连数据库，无法注入 sqlmock，这里固定源码契约。
func TestApplyRejectsEmptyIdentityWithoutLeakingConfirmValue(t *testing.T) {
	path := filepath.Join(repoRoot(t), "cmd", "single-tenant-migrate", "main.go")
	source, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, `identity == ""`, "--apply 必须单独拒绝空 identity")
	require.Contains(t, text, "读不到 system_identifier")
	require.Contains(t, text, "pg_monitor", "错误必须提示需要超级用户或 pg_monitor")
	require.Contains(t, text, "opts.confirmDB != identity", "identity 不符必须拒绝")
	require.NotContains(t, text, "--confirm-db=%q", "错误不得打印拼好的确认值")
}

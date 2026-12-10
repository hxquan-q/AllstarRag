package singletenant

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Dialect 是工具实际连接的数据库方言。
type Dialect string

const (
	// DialectPostgres 表示 PostgreSQL（生产与 8084 演练库）。
	DialectPostgres Dialect = "postgres"
	// DialectSQLite 表示 SQLite（单元测试与 Lite 部署）。
	DialectSQLite Dialect = "sqlite"
)

// Env 是一次迁移命令的运行环境，所有步骤共用。
type Env struct {
	// DB 是已打开的数据库连接；snapshot-check 可以没有。
	DB *gorm.DB
	// Dialect 是 DB 的方言，用于少量方言相关分支。
	Dialect Dialect
	// DryRun 为 true 时任何步骤都不得写业务数据或步骤标记。
	DryRun bool
	// Out 是命令输出目标，默认 os.Stdout。
	Out io.Writer
	// SnapshotPath 是 --snapshot 传入的文件或目录。
	SnapshotPath string
	// TargetTenantID 是合并目标空间，默认 10024。
	TargetTenantID uint64
	// SourceModelTenantID 是模型迁移来源空间，默认 10001。
	SourceModelTenantID uint64
	// SourceSpaceTenantID 是资源/账号迁移来源空间，默认 10022。
	SourceSpaceTenantID uint64
	// ExpectedSchemaVersion 是 preflight 要求的目标库 schema_migrations 版本。
	ExpectedSchemaVersion int64
}

// Logf 输出一行命令日志，不打印密码等敏感字段。
func (e *Env) Logf(format string, args ...any) {
	out := e.Out
	if out == nil {
		out = os.Stdout
	}
	_, _ = fmt.Fprintf(out, format+"\n", args...)
}

// IsSQLite 报告当前是否为 SQLite 方言。
func (e *Env) IsSQLite() bool {
	return e.Dialect == DialectSQLite
}

// OpenDB 按环境变量打开数据库。工具不会自动执行应用迁移：
// preflight 会校验 schema_migrations 版本，不匹配就停。
func OpenDB() (*gorm.DB, Dialect, error) {
	driver := strings.ToLower(strings.TrimSpace(os.Getenv("DB_DRIVER")))
	switch driver {
	case string(DialectPostgres):
		return openPostgres()
	case string(DialectSQLite):
		return openSQLite()
	case "":
		return nil, "", fmt.Errorf("DB_DRIVER 未设置；请设为 postgres 或 sqlite")
	default:
		return nil, "", fmt.Errorf("不支持的 DB_DRIVER %q；只支持 postgres 或 sqlite", driver)
	}
}

func openPostgres() (*gorm.DB, Dialect, error) {
	gormDSN := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=disable TimeZone=UTC",
		os.Getenv("DB_HOST"), os.Getenv("DB_PORT"), os.Getenv("DB_USER"),
		os.Getenv("DB_PASSWORD"), os.Getenv("DB_NAME"),
	)
	db, err := gorm.Open(postgres.Open(gormDSN), gormConfig())
	if err != nil {
		return nil, "", fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}
	return db, DialectPostgres, nil
}

func openSQLite() (*gorm.DB, Dialect, error) {
	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = "./data/weknora.db"
	}
	db, err := gorm.Open(sqlite.Open(dbPath+"?_journal_mode=WAL&_busy_timeout=5000"), gormConfig())
	if err != nil {
		return nil, "", fmt.Errorf("打开 SQLite 失败：%w", err)
	}
	return db, DialectSQLite, nil
}

func utcNow() time.Time {
	return time.Now().UTC()
}

func utcTimestamp() string {
	return utcNow().Format(time.RFC3339Nano)
}

// gormConfig 关闭 GORM 的 SQL 日志：CLI 自己打印步骤与计数，
// 也避免把查询参数（可能含账号 id）混进日志。
func gormConfig() *gorm.Config {
	return &gorm.Config{
		NowFunc: utcNow,
		Logger:  logger.Default.LogMode(logger.Silent),
	}
}

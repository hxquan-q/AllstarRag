package singletenant

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	// PreMigration 为 true 时（dry-run 整链）残留检查只告警、不判失败。
	PreMigration bool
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
	// OnConflict 是 migrate-models 的重名策略：keep 保留原名，suffix 加确定性后缀。
	// 空值按 suffix 处理。
	OnConflict string
	// ConfirmStorage 是 migrate-10022 --apply 必填的目标存储核对值
	// （endpoint 主机；local 为 local），防止误读写生产 MinIO/S3。
	ConfirmStorage string
	// BindAllAgents 是 bootstrap-groups 的显式逃生口：缺少 migrate-10022 metadata
	// 或需要全绑时启用；默认关闭，避免把迁入 agent 自动绑进全员组。
	BindAllAgents bool
	// LhgUser 是 transfer-owner 的目标账号：UUID 按 users.id，否则按邮箱
	// 大小写不敏感精确匹配。dry-run 只打印脱敏标识。
	LhgUser string
	// ExpectedSchemaVersion 是 preflight 要求的目标库 schema_migrations 版本。
	// 0 表示未传：PG 默认 139；SQLite 必须显式传，否则 preflight 报错。
	ExpectedSchemaVersion int64
	// SQLitePath 是 SQLite 的数据库文件路径（PostgreSQL 时为空）。
	SQLitePath string
	// ConfirmTenants 是 delete-tenants --apply 的删除清单确认值，
	// 格式 <数量>:<排序后 ID 列表 sha256 前 12 位>；dry-run 会打印该值。
	ConfirmTenants string
	// AcceptOrphanUsers 是显式接受的孤儿账号数量：被 T17 跳过、home 仍落在
	// 待删空间的账号。apply 时该值必须等于实际统计数量，否则拒绝删除。
	AcceptOrphanUsers int64
	// StrictSnapshot 为 true 时 snapshot-check 按删除门禁的严格口径校验：
	// 快照时间/库身份必须可核对、空文件目录必须显式声明、SHA256 覆盖全部文件。
	// 只有删除类步骤（runner.requireSnapshot）会启用。
	StrictSnapshot bool
	// T16Baseline 是整链 dry-run 传阅的 10024 迁移前 KB/agent 清单：
	// migrate-10022 dry-run 只读采集，bootstrap-groups dry-run 复用，不写库。
	T16Baseline map[string]int64
	// PreflightForDelete 表示本次 preflight 是 delete-tenants apply 前的自动预检：
	// 源空间 10001/10022 已被部分删除时按预期降级，不阻塞重跑（H-1）。
	PreflightForDelete bool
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

// OpenDB 按环境变量打开数据库。只读命令以 SQLite mode=ro 打开。
// 工具不会自动执行应用迁移：preflight 会校验 schema_migrations 版本。
func OpenDB(readOnly bool) (*gorm.DB, Dialect, error) {
	driver := strings.ToLower(strings.TrimSpace(os.Getenv("DB_DRIVER")))
	switch driver {
	case string(DialectPostgres):
		return openPostgres(readOnly)
	case string(DialectSQLite):
		return openSQLite(readOnly)
	case "":
		return nil, "", fmt.Errorf("DB_DRIVER 未设置；请设为 postgres 或 sqlite")
	default:
		return nil, "", fmt.Errorf("不支持的 DB_DRIVER %q；只支持 postgres 或 sqlite", driver)
	}
}

func openPostgres(readOnly bool) (*gorm.DB, Dialect, error) {
	gormDSN := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=disable TimeZone=UTC",
		os.Getenv("DB_HOST"), os.Getenv("DB_PORT"), os.Getenv("DB_USER"),
		os.Getenv("DB_PASSWORD"), os.Getenv("DB_NAME"),
	)
	db, err := gorm.Open(postgres.Open(gormDSN), gormConfig())
	if err != nil {
		return nil, "", fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}
	// 会话级 advisory lock 要求所有语句走同一条连接。
	sqlDB, err := db.DB()
	if err != nil {
		return nil, "", fmt.Errorf("获取 PostgreSQL 底层连接失败：%w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if readOnly {
		// dry-run / verify / preflight 必须是真正只读会话：即使后续代码误写，
		// PG 也会拒绝（AC-35 的生产只读 dry-run）。
		if err := db.Exec("SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY").Error; err != nil {
			return nil, "", fmt.Errorf("设置 PostgreSQL 只读会话失败：%w", err)
		}
	}
	return db, DialectPostgres, nil
}

func openSQLite(readOnly bool) (*gorm.DB, Dialect, error) {
	path := sqlitePath()
	dsn := path + "?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on"
	if readOnly {
		dsn = "file:" + filepath.ToSlash(path) + "?mode=ro&_busy_timeout=5000&_foreign_keys=on"
	}
	db, err := gorm.Open(sqlite.Open(dsn), gormConfig())
	if err != nil {
		return nil, "", fmt.Errorf("打开 SQLite 失败：%w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, "", fmt.Errorf("获取 SQLite 底层连接失败：%w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	return db, DialectSQLite, nil
}

func sqlitePath() string {
	path := strings.TrimSpace(os.Getenv("DB_PATH"))
	if path == "" {
		return "./data/weknora.db"
	}
	return path
}

// ConnectionInfo 返回可打印的连接描述与 --confirm-db 比对用身份。
// 描述里不含密码。PG 身份 = host:port/dbname@<完整 system_identifier>，
// 避免 8084/8085 同名库被确认值混淆。
//
// 默认严格模式（apply）：读不到 system_identifier 时 fail-closed。
// 只读命令传 readOnly=true：描述写 sysid=<不可读>、identity 留空，不返回错误，
// 让 preflight/verify 继续诊断；preflight 自己会把 sysid 不可读报 FAIL。
func ConnectionInfo(
	db *gorm.DB, dialect Dialect, readOnly bool,
) (description, identity string, err error) {
	if dialect == DialectSQLite {
		abs, err := filepath.Abs(sqlitePath())
		if err != nil {
			return "", "", fmt.Errorf("解析 SQLite 路径失败：%w", err)
		}
		return "sqlite path=" + abs, abs, nil
	}
	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil {
		return "", "", fmt.Errorf("读取 current_database() 失败：%w", err)
	}
	host := os.Getenv("DB_HOST")
	port := os.Getenv("DB_PORT")
	systemIdentifier, sysidErr := postgresSystemIdentifier(db)
	sysidText := systemIdentifier
	if sysidErr != nil || len(systemIdentifier) < 8 {
		if !readOnly {
			if sysidErr != nil {
				return "", "", sysidErr
			}
			return "", "", fmt.Errorf(
				"system_identifier 无效（%q），无法生成 --confirm-db 身份", systemIdentifier)
		}
		sysidText = "<不可读>"
	} else {
		identity = fmt.Sprintf("%s:%s/%s@%s", host, port, database, systemIdentifier)
	}
	description = fmt.Sprintf("postgres host=%s port=%s dbname=%s sysid=%s",
		host, port, database, sysidText)
	return description, identity, nil
}

func postgresSystemIdentifier(db *gorm.DB) (string, error) {
	var systemIdentifier string
	if err := db.Raw("SELECT system_identifier FROM pg_control_system()").
		Scan(&systemIdentifier).Error; err != nil {
		return "", fmt.Errorf(
			"读取 pg_control_system().system_identifier 失败"+
				"（--confirm-db 需要系统标识；执行账号需要超级用户或 pg_monitor）：%w", err)
	}
	return strings.TrimSpace(systemIdentifier), nil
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

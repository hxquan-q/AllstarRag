package singletenant

// T25 红阶段（P5 发布阻塞修复）：T16 重归属 yunzhijia_employees、verify 残留检查、
// T18 删除前门禁、以及 tenant 删除清单的 tenant_id 列守卫。
//
// 守卫口径（PITFALLS D-12）：SQLite 迁移链只到 56，且 GORM AutoMigrate 不能代表
// 真实迁移；SQLite 用例仅做冒烟，权威断言放在 PG gated 用例（真实 schema 139）。

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// t25EmployeeRow 是 yunzhijia_employees 在测试中需要核对的本地字段。
type t25EmployeeRow struct {
	TenantID       uint64         `gorm:"column:tenant_id"`
	UserID         sql.NullString `gorm:"column:user_id"`
	Status         string         `gorm:"column:status"`
	Blocked        bool           `gorm:"column:blocked"`
	DisabledBySync bool           `gorm:"column:disabled_by_sync"`
}

func seedT25Employee(
	t *testing.T, env *Env, openID string, tenantID uint64,
	userID any, status string, blocked, disabledBySync bool,
) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO yunzhijia_employees "+
			"(open_id, name, department, tenant_id, user_id, status, blocked, disabled_by_sync) "+
			"VALUES (?, ?, '', ?, ?, ?, ?, ?)",
		openID, "姓名-"+openID, tenantID, userID, status, blocked, disabledBySync).Error)
}

func readT25Employee(t *testing.T, env *Env, openID string) t25EmployeeRow {
	t.Helper()
	var row t25EmployeeRow
	require.NoError(t, env.DB.Raw(
		"SELECT tenant_id, user_id, status, blocked, disabled_by_sync "+
			"FROM yunzhijia_employees WHERE open_id = ?", openID).Scan(&row).Error)
	return row
}

// 1. dry-run 报告待重归属员工行数且零写。
// 现状：T16 计划里完全没有 yunzhijia_employees，Counts 无该键。
func TestT25T16Migrate10022EmployeesDryRunReportsRowsNoWrite(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	seedT25Employee(t, env, "open-hr-a", 10022, strPtr("u-hr-a"), "inactive", true, false)
	seedT25Employee(t, env, "open-hr-b", 10022, nil, "active", false, true)
	seedT25Employee(t, env, "open-default", 10024, strPtr("u-default"), "active", false, false)
	env.DryRun = true

	result, err := RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Counts["source_yunzhijia_employees"],
		"dry-run 必须报告 10022 待重归属员工行数（契约键 source_yunzhijia_employees）")

	require.Equal(t, uint64(10022), readT25Employee(t, env, "open-hr-a").TenantID,
		"dry-run 不得写库")
	require.Equal(t, uint64(10022), readT25Employee(t, env, "open-hr-b").TenantID)
}

//  2. apply 把 10022 员工改到 10024，并保留 user_id/blocked/disabled_by_sync/status；
//     保护空间（10000/10024）员工不动。
func TestT25T16Migrate10022EmployeesApplyPreservesLocalFields(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	seedT25Employee(t, env, "open-hr-a", 10022, strPtr("u-hr-a"), "inactive", true, false)
	seedT25Employee(t, env, "open-hr-b", 10022, nil, "active", false, true)
	seedT25Employee(t, env, "open-default", 10024, strPtr("u-default"), "active", false, false)
	seedT25Employee(t, env, "open-platform", 10000, nil, "inactive", true, true)

	_, err := runT16Apply(t, env)
	require.NoError(t, err)

	for _, openID := range []string{"open-hr-a", "open-hr-b"} {
		row := readT25Employee(t, env, openID)
		require.Equal(t, uint64(10024), row.TenantID, "%s 应重归属 10024", openID)
	}

	a := readT25Employee(t, env, "open-hr-a")
	require.True(t, a.UserID.Valid, "user_id 必须保留")
	require.Equal(t, "u-hr-a", a.UserID.String)
	require.Equal(t, "inactive", a.Status, "status 必须保留")
	require.True(t, a.Blocked, "blocked 必须保留")
	require.False(t, a.DisabledBySync, "disabled_by_sync 必须保留")

	b := readT25Employee(t, env, "open-hr-b")
	require.False(t, b.UserID.Valid, "空 user_id 仍为空，不得被补值")
	require.Equal(t, "active", b.Status)
	require.False(t, b.Blocked)
	require.True(t, b.DisabledBySync)

	// open_id 全局唯一，直接 UPDATE，不做跨空间合并：保护空间行原样保留。
	require.Equal(t, uint64(10024), readT25Employee(t, env, "open-default").TenantID)
	require.Equal(t, uint64(10000), readT25Employee(t, env, "open-platform").TenantID)
}

// 3. 二次 apply 幂等：不再改归属、字段不变。
func TestT25T16Migrate10022EmployeesIdempotent(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	seedT25Employee(t, env, "open-hr-a", 10022, strPtr("u-hr-a"), "inactive", true, false)

	_, err := runT16Apply(t, env)
	require.NoError(t, err)
	first := readT25Employee(t, env, "open-hr-a")
	require.Equal(t, uint64(10024), first.TenantID, "首次 apply 应完成重归属")

	_, err = runT16Apply(t, env)
	require.NoError(t, err)
	second := readT25Employee(t, env, "open-hr-a")
	require.Equal(t, first, second, "二次 apply 不得改变员工行")
}

// 4. 表缺失时必须显式记录，不得静默跳过。
func TestT25T16Migrate10022EmployeesMissingTableExplicit(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, env.DB.Exec("DROP TABLE yunzhijia_employees").Error)
	env.DryRun = true

	result, err := RunMigrate10022(context.Background(), env)
	require.NoError(t, err)
	require.GreaterOrEqual(t, result.Counts["schema_missing_tables"], int64(1),
		"缺少 yunzhijia_employees 必须计入 schema_missing_tables")
	notes := strings.Join(result.Notes, "\n")
	require.Contains(t, notes, "yunzhijia_employees",
		"表缺失必须在 dry-run 报告中显式点名，不得静默")
	require.Contains(t, notes, "缺少")
}

// 5. verify：迁移后 yunzhijia_employees 存在 tenant_id ∉ {10000,10024} 的行 → FAIL。
// 现状：checkT16Migration 完全不检查该表，报告中没有相关条目。
func TestT25VerifyFlagsYunzhijiaEmployeesOutsideProtectedTenants(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, runT16ApplyViaRegistry(t, env))

	// 迁移后仍有 10022 残留 + 其他非保护空间行，均应 FAIL。
	seedT25Employee(t, env, "open-residual-22", 10022, nil, "active", false, false)
	seedT25Employee(t, env, "open-residual-01", 10001, nil, "active", false, false)
	seedT25Employee(t, env, "open-protected-24", 10024, nil, "active", false, false)

	report := &preflightReport{counts: map[string]int64{}}
	require.NoError(t, checkT16Migration(context.Background(), env, report))

	item, ok := t25FindFailItem(report, "yunzhijia", "云之家", "员工")
	require.True(t, ok, "verify 必须对非保护空间的云之家员工行报 FAIL；实际条目：%+v", report.items)
	require.EqualValues(t, 2, report.counts["t16_yunzhijia_employees_residual"],
		"残留计数口径应为 tenant_id ∉ {10000,10024}（契约键 t16_yunzhijia_employees_residual）")
	require.Contains(t, item.detail, "2")
}

func t25FindFailItem(report *preflightReport, keywords ...string) (checkItem, bool) {
	for _, item := range report.items {
		if item.status != checkFail {
			continue
		}
		for _, keyword := range keywords {
			if strings.Contains(item.name, keyword) || strings.Contains(item.detail, keyword) {
				return item, true
			}
		}
	}
	return checkItem{}, false
}

// 6. T18 删除前门禁：发现待删空间残留员工行 → FAIL，并提示先跑 T16。
// 现状：门禁不检查 yunzhijia_employees，删除会静默丢掉 user_id 关联。
func TestT25T18GateFlagsResidualYunzhijiaEmployees(t *testing.T) {
	env, baseDir := newT18Env(t)
	seedT18Data(t, env, baseDir)
	markT18Prerequisites(t, env)
	t18SetConfirm(t, env, 2)
	seedT25Employee(t, env, "open-residual-22", 10022, strPtr("u-residual"), "active", false, false)

	_, err := RunDeleteTenants(context.Background(), env)
	require.Error(t, err, "残留 10022 员工行时 delete-tenants 必须被门禁拒绝")
	msg := err.Error()
	require.Contains(t, msg, "yunzhijia_employees")
	require.True(t,
		strings.Contains(msg, "migrate-10022") || strings.Contains(msg, "T16"),
		"错误必须提示先跑 T16 重归属，实际：%s", msg)
	require.EqualValues(t, 1, tenantCount(t, env, 10022), "门禁失败不得删除任何空间行")
}

// 7. tenant 删除清单不得再包含无 tenant_id 的 yunzhijia_sync_runs。
func TestT25DeleteOrderedTenantTablesExcludeSyncRuns(t *testing.T) {
	require.NotContains(t, deleteOrderedTenantTables, "yunzhijia_sync_runs",
		"yunzhijia_sync_runs 无 tenant_id，不得挂在按租户删除清单里")
}

// 8. SQLite 冒烟：清单每张表必须真实存在且有 tenant_id 列。
// 注意（PITFALLS D-12）：SQLite 迁移链只到 56，不能代表 PG 139 真实 schema；
// 权威守卫见 TestT25DeleteOrderedTenantTablesTenantIDColumnPG。
func TestT25DeleteOrderedTenantTablesTenantIDColumnSQLite(t *testing.T) {
	env := newTestEnv(t, newMigratedSQLite(t), false)

	var offenders []string
	for _, table := range deleteOrderedTenantTables {
		if !env.DB.Migrator().HasTable(table) {
			offenders = append(offenders, table+"(表不存在)")
			continue
		}
		if !t25SQLiteHasColumn(t, env, table, "tenant_id") {
			offenders = append(offenders, table+"(缺 tenant_id)")
		}
	}
	require.Empty(t, offenders, "删除清单存在无 tenant_id 的表：%v", offenders)
}

// D-14：SQLite 下不能用 HasColumn 子串匹配，必须用 pragma_table_info 精确比对。
func t25SQLiteHasColumn(t *testing.T, env *Env, table, column string) bool {
	t.Helper()
	var columns []string
	require.NoError(t, env.DB.Raw("SELECT name FROM pragma_table_info(?)", table).
		Scan(&columns).Error,
		"读取 %s 列信息失败", table)
	for _, name := range columns {
		if name == column {
			return true
		}
	}
	return false
}

// 9. PG gated 权威守卫：真实 schema 139 上清单每张表都有 tenant_id。
// 运行条件：WEKNORA_P4_FULL_DSN 指向独立临时库（requireP4FullDSN 校验命名）。
func TestT25DeleteOrderedTenantTablesTenantIDColumnPG(t *testing.T) {
	dsn := requireP4FullDSN(t)
	db, dialect, err := openPostgresDSN(dsn)
	require.NoError(t, err)
	require.Equal(t, DialectPostgres, dialect)

	var version int64
	require.NoError(t, db.Raw("SELECT MAX(version) FROM schema_migrations").Scan(&version).Error)
	require.EqualValues(t, 139, version, "PG gated 库必须由真实迁移建到 139")

	require.NotContains(t, deleteOrderedTenantTables, "yunzhijia_sync_runs")
	for _, table := range deleteOrderedTenantTables {
		var n int64
		require.NoError(t, db.Table("information_schema.columns").
			Where("table_schema = current_schema()").
			Where("table_name = ?", table).
			Where("column_name = ?", "tenant_id").
			Count(&n).Error)
		require.Greater(t, n, int64(0), "PG 139 上 %s 缺少 tenant_id 列", table)
	}
}

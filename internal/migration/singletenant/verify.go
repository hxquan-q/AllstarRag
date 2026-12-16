package singletenant

import (
	"context"
	"fmt"
	"sort"

	"gorm.io/gorm"
)

// RunVerify 输出残留检查（应为 0）、逐表计数与向量抽样。
// 迁移前的 dry-run（env.PreMigration）把预期残留降级为 WARN，退出 0；
// 迁移后的 verify 任一残留都返回错误。
func RunVerify(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("verify 需要数据库连接")
	}
	report := &preflightReport{counts: map[string]int64{}}
	found, err := countProtectedTenants(env.DB)
	if err != nil {
		return StepResult{}, err
	}
	status := checkPass
	if found != int64(len(ProtectedTenantIDs)) {
		status = checkFail
	}
	report.add("受保护空间存在", status, fmt.Sprintf("找到 %d/%d", found, len(ProtectedTenantIDs)))
	_, deleteCompleted, err := deleteTenantsState(env)
	if err != nil {
		return StepResult{}, err
	}
	// delete-tenants 尚未完成时，非保护空间/子表残留是预期状态，降为 WARN；
	// T15–T17 检查仍保持 FAIL。已开始但未完成由 checkT18Deletion 判 FAIL（N-M1）。
	residualIsExpected := !deleteCompleted
	if err := checkResidualTables(env, report, residualIsExpected); err != nil {
		return StepResult{}, err
	}
	if err := checkParentScopedResidual(env, report, residualIsExpected); err != nil {
		return StepResult{}, err
	}
	if err := checkModelMigration(env, report); err != nil {
		return StepResult{}, err
	}
	if err := checkT16Migration(ctx, env, report); err != nil {
		return StepResult{}, err
	}
	if err := checkBootstrapGroups(env, report); err != nil {
		return StepResult{}, err
	}
	if err := checkT17Migration(env, report); err != nil {
		return StepResult{}, err
	}
	if err := checkT18Deletion(ctx, env, report); err != nil {
		return StepResult{}, err
	}
	checkVectors(ctx, env, report)
	if env.PreMigration {
		downgradeToWarnings(report)
	}
	printReport(env, "verify", report)
	if report.failures() > 0 {
		return StepResult{Counts: report.counts},
			fmt.Errorf("verify 有 %d 项失败（残留或向量抽样不合规）", report.failures())
	}
	return StepResult{Counts: report.counts, Notes: []string{"verify 通过：残留为 0"}}, nil
}

// deleteTenantsState 返回 delete-tenants 步骤是否存在/已完成。
// 从未开始 = 不存在；failed/running = 存在但未完成（N-M1）。
func deleteTenantsState(env *Env) (exists, completed bool, err error) {
	if !env.StepsTableExists() {
		return false, false, nil
	}
	rec, err := env.loadStep(deleteStepName)
	if err != nil {
		return false, false, err
	}
	if rec == nil {
		return false, false, nil
	}
	return true, rec.Status == StepStatusCompleted, nil
}

// checkResidualTables 从数据库目录动态枚举带 tenant_id 的表，排除 audit_logs。
func checkResidualTables(env *Env, report *preflightReport, expected bool) error {
	tenantTotal, err := countTable(env.DB, "tenants")
	if err != nil {
		return err
	}
	report.count("tenants.total", tenantTotal)
	residualTenants, err := residualByColumn(env.DB, "tenants", "id")
	if err != nil {
		return err
	}
	addResidual(report, "tenants", residualTenants, tenantTotal, expected)

	tables, err := tenantScopedTables(env)
	if err != nil {
		return err
	}
	for _, table := range tables {
		total, err := countTable(env.DB, table)
		if err != nil {
			return err
		}
		var residual int64
		var residualErr error
		if table == "models" {
			residual, residualErr = countMigratableModelResidual(env)
		} else {
			residual, residualErr = residualByColumn(env.DB, table, "tenant_id")
		}
		if residualErr != nil {
			return residualErr
		}
		report.count(table+".total", total)
		report.count(table+".residual", residual)
		// models 残留同为「非保护空间残留」：delete-tenants 未完成时降 WARN；
		// T15 自己的源残留仍由 checkModelSourceResidual 单独 FAIL。
		addResidual(report, table, residual, total, expected)
	}
	return nil
}

// residualExcludedTables 是不参与「tenant_id 残留」口径的表：
//   - audit_logs 按计划保留原 tenant_id 语义（T17 OQ3）；
//   - users.tenant_id 是 home 指针，不是空间数据；跳过账号由 delete-tenants
//     的孤儿账号检查与 T17 账号检查单独核对，避免 accepted 孤儿让 verify 永远 FAIL。
var residualExcludedTables = []string{"audit_logs", "users"}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// tenantScopedTables 动态列出所有含 tenant_id 的业务表；audit_logs 按计划保留。
// 列名必须精确匹配：GORM 的 SQLite HasColumn 是子串匹配，会把
// source_tenant_id 误判成 tenant_id，因此这里按方言查系统目录。
func tenantScopedTables(env *Env) ([]string, error) {
	if env.Dialect == DialectPostgres {
		return postgresTenantTables(env.DB)
	}
	return sqliteTenantTables(env.DB)
}

func postgresTenantTables(db *gorm.DB) ([]string, error) {
	var names []string
	err := db.Table("information_schema.columns").
		Select("table_name").
		Where("table_schema = current_schema()").
		Where("column_name = ?", "tenant_id").
		Where("table_name NOT IN ?", residualExcludedTables).
		Pluck("table_name", &names).Error
	if err != nil {
		return nil, fmt.Errorf("枚举 PostgreSQL tenant_id 表失败：%w", err)
	}
	sort.Strings(names)
	return names, nil
}

func sqliteTenantTables(db *gorm.DB) ([]string, error) {
	tables, err := db.Migrator().GetTables()
	if err != nil {
		return nil, fmt.Errorf("枚举 SQLite 表失败：%w", err)
	}
	var out []string
	for _, table := range tables {
		if containsString(residualExcludedTables, table) || table == StepsTable {
			continue
		}
		var columns []string
		if err := db.Raw("SELECT name FROM pragma_table_info(?)", table).
			Scan(&columns).Error; err != nil {
			return nil, fmt.Errorf("读取 %s 列信息失败：%w", table, err)
		}
		for _, column := range columns {
			if column == "tenant_id" {
				out = append(out, table)
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func addResidual(report *preflightReport, table string, residual, total int64, expected bool) {
	status := checkPass
	detail := fmt.Sprintf("%d（总行数 %d）", residual, total)
	if residual > 0 {
		if expected {
			status = checkWarn
			detail = "delete-tenants 未完成，预期残留：" + detail
		} else {
			status = checkFail
		}
	}
	report.add("残留 "+table, status, detail)
}

func residualByColumn(db *gorm.DB, table, column string) (int64, error) {
	var n int64
	err := db.Table(table).Where(column+" NOT IN ?", ProtectedTenantIDs).Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 %s 残留失败：%w", table, err)
	}
	return n, nil
}

// checkParentScopedResidual 用父表反向判断：messages 的父是 sessions，
// embeddings 的父是 knowledges。父行被删后子行仍会被算作残留（F1）。
func checkParentScopedResidual(env *Env, report *preflightReport, expected bool) error {
	if err := checkMessagesResidual(env, report, expected); err != nil {
		return err
	}
	return checkEmbeddingsResidual(env.DB, report, expected)
}

func checkMessagesResidual(env *Env, report *preflightReport, expected bool) error {
	if !env.DB.Migrator().HasTable("messages") {
		status := checkFail
		if env.PreMigration {
			status = checkWarn
		}
		report.add("残留 messages", status, "messages 表不存在")
		return nil
	}
	parent := env.DB.Table("sessions").Select("1").
		Where("sessions.id = messages.session_id").
		Where("sessions.tenant_id IN ?", ProtectedTenantIDs)
	var n int64
	if err := env.DB.Table("messages").Where("NOT EXISTS (?)", parent).Count(&n).Error; err != nil {
		return fmt.Errorf("统计 messages 残留失败：%w", err)
	}
	report.count("messages.residual", n)
	status := checkPass
	detail := fmt.Sprintf("%d（父表 sessions 反查）", n)
	if n > 0 {
		if expected {
			status = checkWarn
			detail = "delete-tenants 未完成，预期残留：" + detail
		} else {
			status = checkFail
		}
	}
	report.add("残留 messages", status, detail)
	return nil
}

func checkEmbeddingsResidual(db *gorm.DB, report *preflightReport, expected bool) error {
	if !db.Migrator().HasTable("embeddings") {
		report.add("残留 embeddings", checkWarn, "embeddings 表不存在（skip_embedding）")
		return nil
	}
	parent := db.Table("knowledges").Select("1").
		Where("knowledges.id = embeddings.knowledge_id").
		Where("knowledges.tenant_id IN ?", ProtectedTenantIDs)
	var n int64
	if err := db.Table("embeddings").Where("NOT EXISTS (?)", parent).Count(&n).Error; err != nil {
		return fmt.Errorf("统计 embeddings 残留失败：%w", err)
	}
	report.count("embeddings.residual", n)
	status := checkPass
	detail := fmt.Sprintf("%d（父表 knowledges 反查）", n)
	if n > 0 {
		if expected {
			status = checkWarn
			detail = "delete-tenants 未完成，预期残留：" + detail
		} else {
			status = checkFail
		}
	}
	report.add("残留 embeddings", status, detail)
	return nil
}

// downgradeToWarnings 把迁移前的预期 FAIL 降为 WARN（F10）。
func downgradeToWarnings(report *preflightReport) {
	for index := range report.items {
		if report.items[index].status == checkFail {
			report.items[index].status = checkWarn
			report.items[index].detail = "迁移前预期：" + report.items[index].detail
		}
	}
}

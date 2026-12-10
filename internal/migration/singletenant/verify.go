package singletenant

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// residualSpec 描述一张业务表的残留判定列；列名是代码里的常量，不接受外部输入。
type residualSpec struct {
	Table  string
	Column string
}

// residualSpecs 是 verify 的残留清单（不含 audit_logs：审计按原 tenant_id 保留）。
var residualSpecs = []residualSpec{
	{Table: "tenants", Column: "id"},
	{Table: "users", Column: "tenant_id"},
	{Table: "tenant_members", Column: "tenant_id"},
	{Table: "tenant_invitations", Column: "tenant_id"},
	{Table: "knowledge_bases", Column: "tenant_id"},
	{Table: "knowledges", Column: "tenant_id"},
	{Table: "chunks", Column: "tenant_id"},
	{Table: "chunk_images", Column: "tenant_id"},
	{Table: "chunk_revisions", Column: "tenant_id"},
	{Table: "knowledge_tags", Column: "tenant_id"},
	{Table: "resources", Column: "tenant_id"},
	{Table: "resource_bindings", Column: "tenant_id"},
	{Table: "custom_agents", Column: "tenant_id"},
	{Table: "models", Column: "tenant_id"},
	{Table: "sessions", Column: "tenant_id"},
	{Table: "automations", Column: "tenant_id"},
	{Table: "automation_runs", Column: "tenant_id"},
	{Table: "storage_backends", Column: "tenant_id"},
	{Table: "mcp_services", Column: "tenant_id"},
	{Table: "tenant_skills", Column: "tenant_id"},
	{Table: "permission_groups", Column: "tenant_id"},
	{Table: "permission_group_members", Column: "tenant_id"},
	{Table: "permission_group_agents", Column: "tenant_id"},
	{Table: "permission_group_knowledge_bases", Column: "tenant_id"},
	{Table: "permission_user_grants", Column: "tenant_id"},
	{Table: "yunzhijia_employees", Column: "tenant_id"},
}

// RunVerify 输出残留检查（应为 0）、逐表计数与向量抽样。
// 任一残留或向量检查失败都返回错误，作为放开写之前的最后一道闸。
func RunVerify(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("verify 需要数据库连接")
	}
	report := &preflightReport{counts: map[string]int64{}}
	if err := checkProtectedTenants(env.DB, report); err != nil {
		return StepResult{}, err
	}
	checkResidualTables(env.DB, report)
	if err := checkMessagesResidual(env.DB, report); err != nil {
		return StepResult{}, err
	}
	checkVectors(ctx, env, report)
	printChecks(env, "verify", report)
	if report.failures() > 0 {
		return StepResult{Counts: report.counts},
			fmt.Errorf("verify 有 %d 项失败（残留或向量抽样不合规）", report.failures())
	}
	return StepResult{Counts: report.counts, Notes: []string{"verify 通过：残留为 0"}}, nil
}

func checkProtectedTenants(db *gorm.DB, report *preflightReport) error {
	var found int64
	if err := db.Table("tenants").Where("id IN ?", ProtectedTenantIDs).Count(&found).Error; err != nil {
		return fmt.Errorf("读取受保护空间失败：%w", err)
	}
	status := checkPass
	if found != int64(len(ProtectedTenantIDs)) {
		status = checkFail
	}
	report.add("受保护空间存在", status, fmt.Sprintf("找到 %d/%d", found, len(ProtectedTenantIDs)))
	return nil
}

func checkResidualTables(db *gorm.DB, report *preflightReport) {
	for _, spec := range residualSpecs {
		if !db.Migrator().HasTable(spec.Table) {
			report.add("残留 "+spec.Table, checkFail, "表不存在，schema 未到最新版本")
			continue
		}
		total, err := countTable(db, spec.Table)
		if err != nil {
			report.add("计数 "+spec.Table, checkFail, err.Error())
			continue
		}
		report.count(spec.Table+".total", total)
		residual, err := countResidual(db, spec.Table, spec.Column)
		if err != nil {
			report.add("残留 "+spec.Table, checkFail, err.Error())
			continue
		}
		report.count(spec.Table+".residual", residual)
		status := checkPass
		if residual > 0 {
			status = checkFail
		}
		report.add("残留 "+spec.Table, status, fmt.Sprintf("%d（总行数 %d）", residual, total))
	}
}

func countResidual(db *gorm.DB, table, column string) (int64, error) {
	var n int64
	err := db.Table(table).Where(column+" NOT IN ?", ProtectedTenantIDs).Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 %s 残留失败：%w", table, err)
	}
	return n, nil
}

// messages 没有 tenant_id，范围由 sessions 决定。
func checkMessagesResidual(db *gorm.DB, report *preflightReport) error {
	var n int64
	err := db.Table("messages").
		Where("session_id IN (?)", db.Table("sessions").Select("id").
			Where("tenant_id NOT IN ?", ProtectedTenantIDs)).
		Count(&n).Error
	if err != nil {
		return fmt.Errorf("统计 messages 残留失败：%w", err)
	}
	report.count("messages.residual", n)
	status := checkPass
	if n > 0 {
		status = checkFail
	}
	report.add("残留 messages", status, fmt.Sprintf("%d", n))
	return nil
}

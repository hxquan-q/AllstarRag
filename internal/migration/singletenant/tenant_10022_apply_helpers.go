package singletenant

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
)

func replacePath(value string, mapping map[string]string) string {
	rewritten, _ := rewritePaths(value, mapping)
	return rewritten
}

func updateSingle(tx *gorm.DB, table, column, value, where string, args ...any) error {
	result := tx.Table(table).Where(where, args...).UpdateColumn(column, value)
	return requireOne(result, table+"."+column, fmt.Sprint(args...))
}

func requireOne(result *gorm.DB, kind, id string) error {
	if result.Error != nil {
		return fmt.Errorf("迁移 %s %s 失败：%w", kind, id, result.Error)
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("迁移 %s %s 影响 %d 行（预期 1），已回滚", kind, id, result.RowsAffected)
	}
	return nil
}

func requireAtMostOne(result *gorm.DB, kind, id string) error {
	if result.Error != nil {
		return fmt.Errorf("迁移 %s %s 失败：%w", kind, id, result.Error)
	}
	if result.RowsAffected > 1 {
		return fmt.Errorf("迁移 %s %s 影响 %d 行（预期至多 1），已回滚", kind, id, result.RowsAffected)
	}
	return nil
}

func inList(ids []string) (string, []any) {
	if len(ids) == 0 {
		return "NULL", nil
	}
	parts := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "?")
		args = append(args, id)
	}
	return strings.Join(parts, ","), args
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func verifyPlanResidual(env *Env, plan *tenant10022Plan) error {
	for table, item := range plan.Tables {
		if !item.Exists {
			continue
		}
		var residual int64
		var err error
		switch table {
		case "custom_agents":
			residual, err = countNonBuiltinAgents(env, env.SourceSpaceTenantID)
		case "agent_shares":
			ids := make([]string, 0, len(plan.MigratedAgents))
			for _, row := range plan.MigratedAgents {
				ids = append(ids, row.ID)
			}
			residual, err = countAgentSharesBySource(env, ids, env.SourceSpaceTenantID)
		case "resources":
			residual, err = countMigratableResources(env)
		case "resource_bindings":
			residual, err = countResidualBindings(env, plan)
		default:
			residual, err = countKBScopedSourceResidual(env, table, plan.IDs)
		}
		if err != nil {
			return err
		}
		if residual != 0 {
			return fmt.Errorf("迁移后 %s 仍有 %d 行归属 %d，已停止", table, residual, env.SourceSpaceTenantID)
		}
	}
	return verifySourceYunzhijiaEmployeesResidual(env)
}

func countNonBuiltinAgents(env *Env, tenantID uint64) (int64, error) {
	exists, err := tableExists(env, "custom_agents")
	if err != nil || !exists {
		return 0, err
	}
	for _, column := range []string{"is_builtin", "deleted_at"} {
		ok, err := tableHasColumn(env, "custom_agents", column)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, fmt.Errorf("custom_agents 缺少 %s 列，无法统计自定义 agent", column)
		}
	}
	var n int64
	err = env.DB.Table("custom_agents").
		Where("tenant_id = ? AND is_builtin = ? AND deleted_at IS NULL", tenantID, false).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计自定义 agent 失败：%w", err)
	}
	return n, nil
}

func countSourceAgents(env *Env) (int64, error) {
	return countNonBuiltinAgents(env, env.SourceSpaceTenantID)
}

func countResidualBindings(env *Env, plan *tenant10022Plan) (int64, error) {
	if len(plan.ResourceIDs) == 0 {
		return 0, nil
	}
	var n int64
	err := env.DB.Table("resource_bindings").
		Where("tenant_id = ? AND resource_id IN ?", env.SourceSpaceTenantID, plan.ResourceIDs).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 resource_bindings 残留失败：%w", err)
	}
	return n, nil
}

// countSourceYunzhijiaEmployees 统计仍归属源空间的云之家员工行。
// 该表在 migrate-10022 前置检查中已确认存在。
func countSourceYunzhijiaEmployees(env *Env) (int64, error) {
	var n int64
	if err := env.DB.Table("yunzhijia_employees").
		Where("tenant_id = ?", env.SourceSpaceTenantID).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计源空间云之家员工失败：%w", err)
	}
	return n, nil
}

// verifySourceYunzhijiaEmployeesResidual 确认重归属后源空间不再有员工行。
func verifySourceYunzhijiaEmployeesResidual(env *Env) error {
	n, err := countSourceYunzhijiaEmployees(env)
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("迁移后 yunzhijia_employees 仍有 %d 行归属 %d，已停止",
			n, env.SourceSpaceTenantID)
	}
	return nil
}

func missingTenant10022Tables(env *Env) ([]string, error) {
	required := []string{
		"knowledge_bases", "knowledges", "chunks", "resources",
		"resource_bindings", "custom_agents", "yunzhijia_employees",
	}
	var missing []string
	for _, table := range required {
		exists, err := tableExists(env, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			missing = append(missing, table)
		}
	}
	for _, column := range []string{"is_builtin", "config", "name", "deleted_at"} {
		ok, err := tableHasColumn(env, "custom_agents", column)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, "custom_agents."+column)
		}
	}
	return missing, nil
}

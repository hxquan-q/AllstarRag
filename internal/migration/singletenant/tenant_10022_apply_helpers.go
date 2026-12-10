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
		case "resources", "resource_bindings":
			residual, _, err = countTableForTenant(env, table, env.SourceSpaceTenantID)
		default:
			residual, _, err = countKBScopedRows(env, table, env.SourceSpaceTenantID, plan.IDs)
		}
		if err != nil {
			return err
		}
		if residual != 0 {
			return fmt.Errorf("迁移后 %s 仍有 %d 行归属 %d，已停止", table, residual, env.SourceSpaceTenantID)
		}
	}
	return nil
}

func countNonBuiltinAgents(env *Env, tenantID uint64) (int64, error) {
	exists, err := tableExists(env, "custom_agents")
	if err != nil || !exists {
		return 0, err
	}
	query := env.DB.Table("custom_agents").Where("tenant_id = ?", tenantID)
	if hasBuiltin, err := tableHasColumn(env, "custom_agents", "is_builtin"); err != nil {
		return 0, err
	} else if hasBuiltin {
		query = query.Where("is_builtin = ?", false)
	}
	if hasDeleted, err := tableHasColumn(env, "custom_agents", "deleted_at"); err != nil {
		return 0, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计自定义 agent 失败：%w", err)
	}
	return n, nil
}

func countSourceAgents(env *Env) (int64, error) {
	return countNonBuiltinAgents(env, env.SourceSpaceTenantID)
}

func missingTenant10022Tables(env *Env) ([]string, error) {
	required := []string{
		"knowledge_bases", "knowledges", "chunks", "resources",
		"resource_bindings", "custom_agents",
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
	return missing, nil
}

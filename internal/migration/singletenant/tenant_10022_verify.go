package singletenant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// checkT16PathsAndVectors 校验 KB 计数、向量数与「仍引用 10022 前缀的路径数」。
func checkT16PathsAndVectors(
	ctx context.Context, env *Env, report *preflightReport,
	metadata map[string]int64, hasMetadata bool, kbIDs []string,
) error {
	if err := checkT16Counts(env, report, metadata, hasMetadata, kbIDs); err != nil {
		return err
	}
	pathReport, err := CountTenantPrefixReferences(
		ctx, env, env.SourceSpaceTenantID, []uint64{env.SourceModelTenantID, env.SourceSpaceTenantID})
	if err != nil {
		return err
	}
	report.count("t16_path_refs_total", pathReport.Total)
	report.count("t16_path_refs_retained", pathReport.Retained)
	report.count("t16_path_columns_scanned", int64(len(pathReport.Scanned)))
	for _, column := range pathReport.Columns {
		report.count(fmt.Sprintf("t16_path_%s_%s", column.Table, column.Column), column.Total)
	}
	status := checkPass
	detail := fmt.Sprintf("扫描 %d 列，非源空间行仍引用 10022 前缀 0；总计 %d（含 10022 自身行）",
		len(pathReport.Scanned), pathReport.Total)
	if pathReport.Retained > 0 {
		status = checkFail
		detail = fmt.Sprintf("扫描 %d 列，非源空间行仍引用 10022 前缀 %d；总计 %d（含 10022 自身行）",
			len(pathReport.Scanned), pathReport.Retained, pathReport.Total)
		detail += "：" + pathColumnSummary(pathReport.Columns)
	}
	report.add("T16 路径前缀", status, detail)
	if len(pathReport.Skipped) > 0 {
		report.add("T16 路径扫描说明", checkWarn,
			fmt.Sprintf("%d 个候选列不存在，已跳过（按真实 schema 扫描）", len(pathReport.Skipped)))
	}
	if strings.Contains(strings.ToLower(os.Getenv("RETRIEVE_DRIVER")), "qdrant") {
		report.add("T16 向量", checkWarn,
			"Qdrant payload 无 tenant、KB/文档 ID 不变，T16 不重写向量；在线抽样与恢复演练留给 T19")
	}
	report.add("T16 孤儿对象", checkWarn,
		"10024 前缀下未被 DB 引用的对象数本轮未统计：需要存储后端 List 接口，T18 按 T16-notes §6.1 检测后清理")
	return checkT16Vectors(env, report, metadata, hasMetadata, kbIDs)
}

func pathColumnSummary(columns []PathReferenceColumn) string {
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		if column.Total == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s.%s=%d", column.Table, column.Column, column.Total))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// checkT16Counts 用步骤 metadata 对账：目标行数 = 迁移前目标 + 源行数。
func checkT16Counts(
	env *Env, report *preflightReport, metadata map[string]int64,
	hasMetadata bool, kbIDs []string,
) error {
	if !hasMetadata {
		report.add("T16 计数对账", checkWarn, "缺少 migrate-10022 metadata，跳过逐表对账")
		return nil
	}
	for _, table := range append(append([]string{}, kbScopedTenantTables...),
		"resources", "resource_bindings") {
		source, ok := metadata["source_"+table]
		if !ok {
			continue
		}
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			report.add("T16 计数 "+table, checkWarn, "表在当前 schema 不存在，跳过")
			continue
		}
		before := metadata["target_before_"+table]
		var actual int64
		if table == "resources" || table == "resource_bindings" {
			actual, _, err = countTableForTenant(env, table, env.TargetTenantID)
		} else if len(kbIDs) > 0 {
			actual, _, err = countKBScopedTarget(env, table, env.TargetTenantID, kbIDs)
		} else {
			continue
		}
		if err != nil {
			return err
		}
		report.count("target_"+table, actual)
		status := checkPass
		if actual != before+source {
			status = checkFail
		}
		report.add("T16 计数 "+table, status,
			fmt.Sprintf("目标 %d，预期 %d（原 %d + 迁移 %d）", actual, before+source, before, source))
	}
	if len(kbIDs) > 0 {
		report.add("T16 KB ID 不变", checkPass,
			fmt.Sprintf("目标空间匹配到 %d 个迁移 KB；KB 子表均按原 knowledge_base_id 计数", len(kbIDs)))
	}
	return nil
}

func checkT16Vectors(
	env *Env, report *preflightReport, metadata map[string]int64,
	hasMetadata bool, kbIDs []string,
) error {
	exists, err := tableExists(env, "embeddings")
	if err != nil || !exists {
		report.add("T16 向量计数", checkWarn, "embeddings 表不存在（postgres 驱动可能未启用）")
		return err
	}
	total, err := countEmbeddings(env, "")
	if err != nil {
		return err
	}
	report.count("t16_embeddings_total", total)
	status := checkPass
	detail := fmt.Sprintf("当前 %d 条", total)
	if hasMetadata {
		if before, ok := metadata["embeddings_total"]; ok && total < before {
			status = checkFail
			detail += fmt.Sprintf("；迁移前 %d 条，出现减少", before)
		}
	}
	report.add("T16 向量计数", status, detail)
	if len(kbIDs) == 0 || !hasMetadata {
		return nil
	}
	current, err := embeddingCountForKBs(env, kbIDs)
	if err != nil {
		return err
	}
	report.count("t16_embeddings_migrated_kbs", current)
	expected := metadata["embeddings_kb"]
	status = checkPass
	detail = fmt.Sprintf("迁移 KB 向量 %d，迁移前 %d", current, expected)
	if current != expected {
		status = checkFail
		detail += "；向量数与迁移前不一致（ID 未变，不应重建）"
	}
	report.add("T16 迁移 KB 向量", status, detail)
	return nil
}

// checkAgentDangling 校验 10024 自定义 agent 的 KB/模型/MCP/skill/沙箱引用。
func checkAgentDangling(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "custom_agents")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T16 agent 依赖", checkWarn, "custom_agents 表不存在，跳过")
		return nil
	}
	hasConfig, err := tableHasColumn(env, "custom_agents", "config")
	if err != nil {
		return err
	}
	if !hasConfig {
		report.add("T16 agent 依赖", checkWarn, "custom_agents 缺少 config 列，跳过（schema 不完整）")
		return nil
	}
	rows, err := loadTargetAgentConfigs(env)
	if err != nil {
		return err
	}
	deps := parseAgentDependencies(rows)
	report.count("t16_agents", int64(len(rows)))
	report.count("t16_agent_invalid_json", deps.invalidJSON)
	if deps.invalidJSON > 0 {
		report.add("T16 agent 配置", checkFail,
			fmt.Sprintf("%d 个 agent config 不是合法 JSON，无法核对依赖", deps.invalidJSON))
	}
	missingKB, err := countMissingTarget(env, "knowledge_bases", deps.KBIDs)
	if err != nil {
		return err
	}
	missingSandbox, err := countMissingTarget(env, "tenant_sandbox_configs", deps.SandboxIDs)
	if err != nil {
		return err
	}
	missingMCP, err := countMissingTarget(env, "mcp_services", deps.MCPIDs)
	if err != nil {
		return err
	}
	missingSkills, err := countMissingSkills(env, rows, deps)
	if err != nil {
		return err
	}
	missingModels := int64(0)
	for _, id := range deps.ModelIDs {
		missing, err := modelRefMissing(env, id)
		if err != nil {
			return err
		}
		if missing {
			missingModels++
		}
	}
	report.count("t16_agent_missing_kbs", missingKB)
	report.count("t16_agent_missing_sandbox", missingSandbox)
	report.count("t16_agent_missing_mcp", missingMCP)
	report.count("t16_agent_missing_skills", missingSkills)
	report.count("t16_agent_missing_models", missingModels)
	total := missingKB + missingSandbox + missingMCP + missingSkills + missingModels
	status, detail := checkPass, "KB/MCP/skill/沙箱引用在 10024，模型引用在 10024 或 10000"
	if total > 0 {
		status = checkFail
		detail = fmt.Sprintf("悬空引用 %d（KB %d、模型 %d、MCP %d、skill %d、沙箱 %d）",
			total, missingKB, missingModels, missingMCP, missingSkills, missingSandbox)
	}
	report.add("T16 agent 依赖", status, detail)
	return checkAgentShareDangling(env, report)
}

type agentConfigRow struct {
	ID     string `gorm:"column:id"`
	Config string `gorm:"column:config"`
}

func loadTargetAgentConfigs(env *Env) ([]agentRow, error) {
	query := env.DB.Table("custom_agents").Select("id, config").
		Where("tenant_id = ?", env.TargetTenantID)
	if hasDeleted, err := tableHasColumn(env, "custom_agents", "deleted_at"); err != nil {
		return nil, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	if hasBuiltin, err := tableHasColumn(env, "custom_agents", "is_builtin"); err != nil {
		return nil, err
	} else if hasBuiltin {
		query = query.Where("is_builtin = ?", false)
	}
	var rows []agentConfigRow
	if err := query.Order("id").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("读取目标 agent 配置失败：%w", err)
	}
	out := make([]agentRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, agentRow{ID: row.ID, Config: row.Config})
	}
	return out, nil
}

func countMissingTarget(env *Env, table string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	exists, err := tableExists(env, table)
	if err != nil {
		return 0, err
	}
	if !exists {
		return int64(len(ids)), nil
	}
	var found int64
	err = env.DB.Table(table).
		Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL", env.TargetTenantID, ids).
		Count(&found).Error
	if err != nil {
		return 0, fmt.Errorf("检查 %s 引用失败：%w", table, err)
	}
	return int64(len(ids)) - found, nil
}

func countMissingSkills(env *Env, rows []agentRow, deps agentDependencies) (int64, error) {
	if len(deps.SkillNames) == 0 {
		return 0, nil
	}
	exists, err := tableExists(env, "tenant_skills")
	if err != nil {
		return 0, err
	}
	if !exists {
		return int64(len(deps.SkillNames)), nil
	}
	var missing int64
	for _, row := range rows {
		var config types.CustomAgentConfig
		if json.Unmarshal([]byte(row.Config), &config) != nil ||
			config.SkillsSelectionMode != "selected" || len(config.SelectedSkills) == 0 {
			continue
		}
		if strings.TrimSpace(config.SandboxConfigID) == "" {
			missing += int64(len(config.SelectedSkills))
			continue
		}
		var found int64
		err = env.DB.Table("tenant_skills").
			Where("tenant_id = ? AND sandbox_config_id = ? AND name IN ? AND deleted_at IS NULL",
				env.TargetTenantID, config.SandboxConfigID, config.SelectedSkills).Count(&found).Error
		if err != nil {
			return 0, fmt.Errorf("检查 skill 引用失败：%w", err)
		}
		missing += int64(len(config.SelectedSkills)) - found
	}
	return missing, nil
}

func checkAgentShareDangling(env *Env, report *preflightReport) error {
	exists, _ := tableExists(env, "agent_shares")
	if !exists {
		return nil
	}
	dangling := env.DB.Table("agent_shares AS s").
		Where("s.source_tenant_id = ?", env.TargetTenantID).
		Where("NOT EXISTS (SELECT 1 FROM custom_agents a WHERE a.id = s.agent_id AND a.tenant_id = s.source_tenant_id)")
	var n int64
	if err := dangling.Count(&n).Error; err != nil {
		return fmt.Errorf("检查 agent_shares 悬空失败：%w", err)
	}
	report.count("t16_agent_shares_dangling", n)
	status := checkPass
	if n > 0 {
		status = checkFail
	}
	report.add("T16 agent_shares", status, fmt.Sprintf("%d 行指向不存在的 10024 agent", n))
	return nil
}

func countTargetACLResources(env *Env) (int64, int64, error) {
	var kbs int64
	if err := env.DB.Table("knowledge_bases").
		Where("tenant_id = ? AND deleted_at IS NULL", env.TargetTenantID).Count(&kbs).Error; err != nil {
		return 0, 0, fmt.Errorf("统计目标 KB 失败：%w", err)
	}
	var agents int64
	exists, err := tableExists(env, "custom_agents")
	if err != nil {
		return 0, 0, err
	}
	if exists {
		query := env.DB.Table("custom_agents").Where("tenant_id = ?", env.TargetTenantID)
		hasDeleted, err := tableHasColumn(env, "custom_agents", "deleted_at")
		if err != nil {
			return 0, 0, err
		}
		if hasDeleted {
			query = query.Where("deleted_at IS NULL")
		}
		hasBuiltin, err := tableHasColumn(env, "custom_agents", "is_builtin")
		if err != nil {
			return 0, 0, err
		}
		if hasBuiltin {
			query = query.Where("is_builtin = ?", false)
		}
		if err := query.Count(&agents).Error; err != nil {
			return 0, 0, fmt.Errorf("统计目标 agent 失败：%w", err)
		}
	}
	return kbs, agents, nil
}

// checkBootstrapGroups 校验全员组存在、10024 KB 全部至少绑定一个权限组。
func checkBootstrapGroups(env *Env, report *preflightReport) error {
	for _, table := range []string{
		"permission_groups", "permission_group_knowledge_bases", "permission_group_agents",
	} {
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			report.add("权限组", checkWarn, table+" 不存在，跳过 bootstrap 检查")
			return nil
		}
	}
	groupID, err := findAllMembersGroup(env.DB, env.TargetTenantID)
	if err != nil {
		report.add("全员组", checkFail, err.Error())
		return nil
	}
	_, t16Done, err := completedStepCounts(env, "migrate-10022")
	if err != nil {
		return err
	}
	_, bootstrapDone, err := completedStepCounts(env, "bootstrap-groups")
	if err != nil {
		return err
	}
	if !t16Done && !bootstrapDone {
		report.add("权限组", checkWarn, "未执行 migrate-10022/bootstrap-groups，跳过全员组检查")
		return nil
	}
	kbCount, agentCount, err := countTargetACLResources(env)
	if err != nil {
		return err
	}
	if kbCount == 0 && agentCount == 0 {
		report.add("权限组", checkWarn, "10024 没有 KB/agent，跳过全员组绑定检查")
		return nil
	}
	status := checkPass
	detail := "已存在"
	if groupID == "" {
		report.add("全员组", checkFail, "10024 缺少 is_all_members=true 的全员组")
		return nil
	}
	report.add("全员组", status, detail)
	var unboundKB int64
	subquery := env.DB.Table("permission_group_knowledge_bases AS b").
		Select("1").Where("b.kb_id = knowledge_bases.id").Where("b.tenant_id = ?", env.TargetTenantID)
	if err := env.DB.Table("knowledge_bases").
		Where("tenant_id = ? AND deleted_at IS NULL", env.TargetTenantID).
		Where("NOT EXISTS (?)", subquery).Count(&unboundKB).Error; err != nil {
		return fmt.Errorf("统计未绑定 KB 失败：%w", err)
	}
	report.count("t16_unbound_kbs", unboundKB)
	status = checkPass
	if unboundKB > 0 {
		status = checkFail
	}
	report.add("KB 权限组绑定", status, fmt.Sprintf("10024 下未绑定任何权限组的 KB %d 个", unboundKB))
	if groupID != "" {
		metadata, hasMetadata, err := completedStepCounts(env, "migrate-10022")
		if err != nil {
			return err
		}
		if hasMetadata {
			migrated, err := matchMigratedKBs(env, metadata)
			if err != nil {
				return err
			}
			if len(migrated) > 0 {
				var bound int64
				if err := env.DB.Table("permission_group_knowledge_bases").
					Where("group_id = ? AND tenant_id = ? AND kb_id IN ?",
						groupID, env.TargetTenantID, migrated).Count(&bound).Error; err != nil {
					return err
				}
				report.count("t16_migrated_kb_in_all_group", bound)
				status = checkPass
				if bound != int64(len(migrated)) {
					status = checkFail
				}
				report.add("人力 KB 全员组", status,
					fmt.Sprintf("迁移 KB %d 个，全员组已绑定 %d 个", len(migrated), bound))
			}
		}
	}
	var boundAgents int64
	if err := env.DB.Table("permission_group_agents").
		Where("tenant_id = ?", env.TargetTenantID).Count(&boundAgents).Error; err != nil {
		return fmt.Errorf("统计 agent 绑定失败：%w", err)
	}
	report.count("t16_bound_agents", boundAgents)
	return nil
}

package singletenant

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const allMembersGroupName = "全员"

// RunBootstrapGroups 幂等创建 10024 的全员组，并把现有 KB/agent 与本票迁入的
// 人力 KB 绑定到全员组。只写绑定行，不写成员行，因此不会覆盖部门组的同步成员。
func RunBootstrapGroups(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("bootstrap-groups 需要数据库连接")
	}
	for _, table := range []string{
		"permission_groups", "permission_group_knowledge_bases", "permission_group_agents",
	} {
		exists, err := tableExists(env, table)
		if err != nil {
			return StepResult{}, err
		}
		if !exists {
			if env.DryRun {
				return StepResult{
					Counts: map[string]int64{"schema_missing_tables": 1},
					Notes:  []string{"权限组表不存在（schema 未到 139/000056），dry-run 跳过"},
				}, nil
			}
			return StepResult{}, fmt.Errorf("表 %s 不存在，无法执行 bootstrap-groups", table)
		}
	}
	kbIDs, agentIDs, bindNote, err := resolveBootstrapScope(env)
	if err != nil {
		return StepResult{}, err
	}
	groupID, err := findAllMembersGroup(env.DB, env.TargetTenantID)
	if err != nil {
		return StepResult{}, err
	}
	missingKB, err := missingBindings(
		env.DB, "permission_group_knowledge_bases", "kb_id", groupID, env.TargetTenantID, kbIDs)
	if err != nil {
		return StepResult{}, err
	}
	missingAgent, err := missingBindings(
		env.DB, "permission_group_agents", "agent_id", groupID, env.TargetTenantID, agentIDs)
	if err != nil {
		return StepResult{}, err
	}
	counts := map[string]int64{
		"target_kbs":          int64(len(kbIDs)),
		"target_agents":       int64(len(agentIDs)),
		"existing_group":      boolCount(groupID != ""),
		"planned_kb_bindings": int64(len(missingKB)),
		"planned_agent_binds": int64(len(missingAgent)),
	}
	if env.DryRun {
		notes := []string{
			"[plan] 全员组已存在则复用；只补缺失的 KB/agent 绑定，不写成员行",
		}
		if bindNote != "" {
			notes = append(notes, bindNote)
		}
		return StepResult{Counts: counts, Notes: notes}, nil
	}
	created := false
	if err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if groupID == "" {
			groupID = uuid.NewString()
			created = true
			if err := tx.Table("permission_groups").Create(map[string]any{
				"id": groupID, "tenant_id": env.TargetTenantID, "name": allMembersGroupName,
				"department_key": "", "is_all_members": true,
			}).Error; err != nil {
				return fmt.Errorf("创建全员组失败：%w", err)
			}
		}
		for _, kbID := range missingKB {
			if err := insertBinding(
				tx, "permission_group_knowledge_bases", groupID, "kb_id", kbID, env.TargetTenantID); err != nil {
				return err
			}
		}
		for _, agentID := range missingAgent {
			if err := insertBinding(
				tx, "permission_group_agents", groupID, "agent_id", agentID, env.TargetTenantID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return StepResult{}, err
	}
	counts["group_created"] = boolCount(created)
	counts["kb_bindings"] = int64(len(missingKB))
	counts["agent_bindings"] = int64(len(missingAgent))
	return StepResult{Counts: counts, Notes: []string{
		fmt.Sprintf("[done] 全员组 %s；新增 KB 绑定 %d、agent 绑定 %d",
			groupID, len(missingKB), len(missingAgent)),
	}}, nil
}

func listTargetIDs(env *Env, table string) ([]string, error) {
	var ids []string
	if err := env.DB.Table(table).Where("tenant_id = ? AND deleted_at IS NULL", env.TargetTenantID).
		Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("读取目标 %s 失败：%w", table, err)
	}
	return ids, nil
}

// resolveBootstrapScope 决定全员组要绑定的 KB/agent 集合（Q4）：
//   - KB = migrate-10022 首次 apply 前采集的 10024 baseline KB + 本次迁入的人力 KB；
//   - agent = baseline agent（迁入 agent 默认不进组）；
//   - 缺少 baseline 时 apply 直接 FAIL，dry-run 不绑 agent；
//   - --bind-all-agents 是显式逃生口，绑定当前 10024 全部 KB/自定义 agent。
//
// baseline 只在首次 apply 前采集一次；之后重跑/--rerun 复用已存 metadata，
// 不会把迁移后新建的私有 KB 当成 baseline 公开出去。
func resolveBootstrapScope(env *Env) ([]string, []string, string, error) {
	allKBs, err := listTargetIDs(env, "knowledge_bases")
	if err != nil {
		return nil, nil, "", err
	}
	allAgents, err := listCustomAgentIDs(env)
	if err != nil {
		return nil, nil, "", err
	}
	if env.BindAllAgents {
		return allKBs, allAgents,
			"[warn] --bind-all-agents：把 10024 全部 KB/自定义 agent（含迁入）绑入全员组", nil
	}
	baseline, hasBaseline, err := loadStepMetadata(env, t16BaselineStep)
	if err != nil {
		return nil, nil, "", err
	}
	if env.DryRun && len(env.T16Baseline) > 0 {
		baseline, hasBaseline = env.T16Baseline, true
	}
	metadata, hasMetadata, err := completedStepCounts(env, "migrate-10022")
	if err != nil {
		return nil, nil, "", err
	}
	if !env.DryRun && (!hasBaseline || !hasMetadata) {
		return nil, nil, "", fmt.Errorf(
			"bootstrap-groups 未找到已完成的 migrate-10022 metadata（baseline 缺失），" +
				"无法区分迁移前 KB/agent；请先执行 migrate-10022，或显式传 " +
				"--bind-all-agents（会绑定全部 10024 KB/agent）")
	}
	if !hasBaseline {
		return allKBs, nil,
			"[warn] 无 migrate-10022 metadata：dry-run 不绑定 agent；" +
				"apply 需先迁移或显式 --bind-all-agents", nil
	}
	scopeKBs := map[string]bool{}
	for _, id := range baselineIDs(baseline, "baseline_kb_") {
		scopeKBs[id] = true
	}
	if hasMetadata {
		for _, id := range baselineIDs(metadata, "kb_id_") {
			scopeKBs[id] = true
		}
	}
	scopeAgents := map[string]bool{}
	for _, id := range baselineIDs(baseline, "baseline_agent_") {
		scopeAgents[id] = true
	}
	kbIDs := filterExisting(allKBs, scopeKBs)
	agentIDs := filterExisting(allAgents, scopeAgents)
	return kbIDs, agentIDs, fmt.Sprintf(
		"[plan] baseline KB %d + 迁入 KB，共 %d；baseline agent %d（迁入 agent 不进组）",
		countPrefix(baseline, "baseline_kb_"), len(kbIDs), len(agentIDs)), nil
}

func filterExisting(all []string, allowed map[string]bool) []string {
	out := make([]string, 0, len(allowed))
	for _, id := range all {
		if allowed[id] {
			out = append(out, id)
		}
	}
	return out
}

func listCustomAgentIDs(env *Env) ([]string, error) {
	query := env.DB.Table("custom_agents").Where("tenant_id = ?", env.TargetTenantID)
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
	var ids []string
	if err := query.Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("读取目标自定义 agent 失败：%w", err)
	}
	return ids, nil
}

func findAllMembersGroup(db *gorm.DB, tenantID uint64) (string, error) {
	var ids []string
	err := db.Table("permission_groups").Where("tenant_id = ? AND is_all_members = ?", tenantID, true).
		Order("id").Pluck("id", &ids).Error
	if err != nil {
		return "", fmt.Errorf("读取全员组失败：%w", err)
	}
	if len(ids) > 1 {
		return "", fmt.Errorf("10024 存在 %d 个全员组（预期至多 1）", len(ids))
	}
	if len(ids) == 0 {
		return "", nil
	}
	return strings.TrimSpace(ids[0]), nil
}

func missingBindings(
	db *gorm.DB, table, idColumn, groupID string, tenantID uint64, ids []string,
) ([]string, error) {
	if groupID == "" {
		return ids, nil
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var existing []string
	query := db.Table(table).Where("tenant_id = ?", tenantID).Where("group_id = ?", groupID)
	if err := query.Pluck(idColumn, &existing).Error; err != nil {
		return nil, fmt.Errorf("读取 %s 绑定失败：%w", table, err)
	}
	bound := map[string]bool{}
	for _, id := range existing {
		bound[id] = true
	}
	var missing []string
	for _, id := range ids {
		if !bound[id] {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

func insertBinding(tx *gorm.DB, table, groupID, idColumn, id string, tenantID uint64) error {
	query := fmt.Sprintf("INSERT INTO %s (group_id, %s, tenant_id) VALUES (?, ?, ?) "+
		"ON CONFLICT DO NOTHING", table, idColumn)
	if err := tx.Exec(query, groupID, id, tenantID).Error; err != nil {
		return fmt.Errorf("写入 %s 绑定失败：%w", table, err)
	}
	return nil
}

func boolCount(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

// checkT16Migration 校验 T16 结果：源残留、KB 引用、路径前缀、向量、agent 依赖。
func checkT16Migration(ctx context.Context, env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "knowledge_bases")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T16 迁移", checkWarn, "knowledge_bases 表不存在，跳过 T16 检查")
		return nil
	}
	if err := requireT16AgentColumns(env); err != nil {
		report.add("T16 迁移", checkWarn, err.Error())
		return nil
	}
	metadata, hasMetadata, err := completedStepCounts(env, "migrate-10022")
	if err != nil {
		return err
	}
	kbIDs, err := matchMigratedKBs(env, metadata)
	if err != nil {
		return err
	}
	report.count("t16_migrated_kbs", int64(len(kbIDs)))
	if moved := metadata["kb_migrated"]; hasMetadata && moved > 0 && len(kbIDs) == 0 {
		report.add("T16 KB 匹配", checkFail,
			fmt.Sprintf("步骤记录迁移 %d 个 KB，但 metadata 中的 KB ID 在 10024 一个都找不到", moved))
	} else if hasMetadata {
		report.add("T16 KB 匹配", checkPass,
			fmt.Sprintf("metadata 记录 %d 个 KB，10024 找到 %d 个", metadata["kb_migrated"], len(kbIDs)))
	}
	if err := checkT16Residual(env, report, hasMetadata, kbIDs); err != nil {
		return err
	}
	if err := checkT16YunzhijiaEmployees(env, report); err != nil {
		return err
	}
	if err := checkAgentDangling(env, report); err != nil {
		return err
	}
	return checkT16PathsAndVectors(ctx, env, report, metadata, hasMetadata, kbIDs)
}

// checkT16YunzhijiaEmployees 校验 T16 重归属后不存在归属非保护空间的
// 云之家员工行（10022 及其他待删空间）。保护空间只认 10000/10024。
func checkT16YunzhijiaEmployees(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "yunzhijia_employees")
	if err != nil {
		return err
	}
	if !exists {
		report.add("T16 云之家员工残留", checkFail, "yunzhijia_employees 表不存在，无法确认员工归属")
		return nil
	}
	var n int64
	if err := env.DB.Table("yunzhijia_employees").
		Where("tenant_id NOT IN ?", ProtectedTenantIDs).Count(&n).Error; err != nil {
		return fmt.Errorf("统计云之家员工残留失败：%w", err)
	}
	report.count("t16_yunzhijia_employees_residual", n)
	status := checkPass
	detail := fmt.Sprintf("非保护空间的云之家员工 %d 行", n)
	if n > 0 {
		status = checkFail
		detail = fmt.Sprintf("云之家员工有 %d 行归属非保护空间；先跑 migrate-10022 重归属到 10024", n)
	}
	report.add("T16 云之家员工残留", status, detail)
	return nil
}

func checkT16Residual(env *Env, report *preflightReport, hasMetadata bool, kbIDs []string) error {
	residualResources, err := countMigratableResources(env)
	if err != nil {
		return err
	}
	report.count("source_resources", residualResources)
	status := checkPass
	if residualResources > 0 {
		status = checkFail
	}
	report.add("T16 残留 resources", status,
		fmt.Sprintf("%d 个活动可迁移资源仍归属 %d（会话附件/软删行不计）",
			residualResources, env.SourceSpaceTenantID))
	resourceIDs, err := migratableResourceIDs(env)
	if err != nil {
		return err
	}
	residualBindings, err := countResourceBindings(env, env.SourceSpaceTenantID, resourceIDs)
	if err != nil {
		return err
	}
	report.count("source_resource_bindings", residualBindings)
	status = checkPass
	if residualBindings > 0 {
		status = checkFail
	}
	report.add("T16 残留 resource_bindings", status,
		fmt.Sprintf("%d 行仍归属 %d", residualBindings, env.SourceSpaceTenantID))
	for _, table := range kbScopedTenantTables {
		exists, err := tableExists(env, table)
		if err != nil || !exists {
			continue
		}
		var n int64
		query := env.DB.Table(table).Where("tenant_id = ?", env.SourceSpaceTenantID)
		hasKB, err := tableHasColumn(env, table, "knowledge_base_id")
		if err != nil {
			return err
		}
		if hasKB && len(kbIDs) > 0 {
			query = query.Where("knowledge_base_id IN ?", kbIDs)
		}
		// 软删 knowledge/chunk/wiki 名下的子表行本来就不迁，不算残留（H1）。
		if hasKnowledge, err := tableHasColumn(env, table, "knowledge_id"); err != nil {
			return err
		} else if hasKnowledge {
			query = query.Where("knowledge_id NOT IN (?)", env.DB.Table("knowledges").
				Select("id").Where("deleted_at IS NOT NULL"))
		}
		if hasChunk, err := tableHasColumn(env, table, "chunk_id"); err != nil {
			return err
		} else if hasChunk {
			query = query.Where("chunk_id NOT IN (?)", env.DB.Table("chunks").
				Select("id").Where("deleted_at IS NOT NULL"))
		}
		if table == "wiki_page_revisions" {
			query = query.Where("page_id NOT IN (?)", env.DB.Table("wiki_pages").
				Select("id").Where("deleted_at IS NOT NULL"))
		}
		hasDeleted, err := tableHasColumn(env, table, "deleted_at")
		if err != nil {
			return err
		}
		if hasDeleted {
			query = query.Where("deleted_at IS NULL")
		}
		if err := query.Count(&n).Error; err != nil {
			return fmt.Errorf("统计 %s 残留失败：%w", table, err)
		}
		report.count("source_"+table, n)
		status := checkPass
		if n > 0 {
			status = checkFail
		}
		report.add("T16 残留 "+table, status, fmt.Sprintf("%d 行仍归属 %d", n, env.SourceSpaceTenantID))
	}
	agents, err := countSourceAgents(env)
	if err != nil {
		return err
	}
	report.count("source_custom_agents_nonbuiltin", agents)
	status = checkPass
	if agents > 0 {
		status = checkFail
	}
	report.add("T16 残留 custom_agents", status, fmt.Sprintf("非内置 %d 行仍归属 %d（内置行跳过）",
		agents, env.SourceSpaceTenantID))
	if !hasMetadata && agents == 0 {
		report.add("T16 步骤记录", checkWarn, "未找到已完成的 migrate-10022 metadata；按源残留为空降级")
	}
	return nil
}

func requireT16AgentColumns(env *Env) error {
	exists, err := tableExists(env, "custom_agents")
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("custom_agents 表不存在，跳过 T16 检查")
	}
	for _, column := range []string{"is_builtin", "deleted_at", "config"} {
		ok, err := tableHasColumn(env, "custom_agents", column)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("custom_agents 缺少 %s 列，schema 不完整，跳过 T16 检查", column)
		}
	}
	return nil
}

// matchMigratedKBs 用 metadata 里的 kb_id_<id> 字段定位 10024 的迁移 KB；
// 不依赖名称，改名后仍能对账。找不到返回空。
func matchMigratedKBs(env *Env, metadata map[string]int64) ([]string, error) {
	if len(metadata) == 0 {
		return nil, nil
	}
	rows, err := loadTargetKBNames(env)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, row := range rows {
		if metadata["kb_id_"+row.ID] == 1 {
			ids = append(ids, row.ID)
		}
	}
	return ids, nil
}

type kbNameRow struct {
	ID   string `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

func loadTargetKBNames(env *Env) ([]kbNameRow, error) {
	var rows []kbNameRow
	err := env.DB.Table("knowledge_bases").Select("id, name").
		Where("tenant_id = ? AND deleted_at IS NULL", env.TargetTenantID).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取目标 KB 失败：%w", err)
	}
	return rows, nil
}

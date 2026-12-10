package singletenant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// modelReference 描述一处可能引用 models.id 的列或 JSON 字段。
type modelReference struct {
	table    string
	column   string
	jsonPath string
}

// modelReferences 覆盖 KB、会话、agent、automation 与空间默认设置的已知模型引用。
// 列不存在时按方言精确探测后跳过。
var modelReferences = []modelReference{
	{table: "knowledge_bases", column: "embedding_model_id"},
	{table: "knowledge_bases", column: "summary_model_id"},
	{table: "knowledge_bases", column: "rerank_model_id"},
	{table: "knowledge_bases", column: "vlm_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "image_processing_config", jsonPath: "model_id"},
	{table: "knowledges", column: "embedding_model_id"},
	{table: "sessions", column: "embedding_model_id"},
	{table: "sessions", column: "summary_model_id"},
	{table: "sessions", column: "rerank_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "model_id"},
	{table: "custom_agents", column: "config", jsonPath: "rerank_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "vlm_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "asr_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "query_understand_model_id"},
	{table: "automations", column: "model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "chat_model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "utility_model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "embedding_model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "rerank_model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "vlm_model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "asr_model_id"},
	{table: "tenants", column: "chat_history_config", jsonPath: "embedding_model_id"},
}

// checkModelMigration 校验 T15 结果：源残留、目标计数、默认唯一、重名策略与悬空引用。
func checkModelMigration(env *Env, report *preflightReport) error {
	exists, err := tableExists(env, "models")
	if err != nil {
		return err
	}
	if !exists {
		report.add("模型迁移", checkWarn, "models 表不存在，跳过模型迁移检查")
		return nil
	}
	metadata, hasMetadata, err := completedStepCounts(env, "migrate-models")
	if err != nil {
		return err
	}
	if err := checkModelSourceResidual(env, report, metadata, hasMetadata); err != nil {
		return err
	}
	if err := checkModelTargetCount(env, report, metadata, hasMetadata); err != nil {
		return err
	}
	if err := checkModelDefaults(env, report); err != nil {
		return err
	}
	checkModelNamePolicy(report, metadata, hasMetadata)
	return checkDanglingModelRefs(env, report)
}

// completedStepCounts 读取已完成迁移步骤的 metadata 计数 JSON。
// 步骤表不存在、步骤未完成或没有元数据时返回 hasMetadata=false。
func completedStepCounts(env *Env, step string) (map[string]int64, bool, error) {
	if env.DB == nil || !env.StepsTableExists() {
		return nil, false, nil
	}
	record, err := env.loadStep(step)
	if err != nil {
		return nil, false, err
	}
	if record == nil || record.Status != StepStatusCompleted {
		return nil, false, nil
	}
	counts := map[string]int64{}
	if strings.TrimSpace(record.Metadata) != "" {
		if err := json.Unmarshal([]byte(record.Metadata), &counts); err != nil {
			return nil, false, fmt.Errorf("解析步骤 %s metadata 失败：%w", step, err)
		}
	}
	return counts, true, nil
}

func checkModelSourceResidual(
	env *Env, report *preflightReport, metadata map[string]int64, hasMetadata bool,
) error {
	var total int64
	for _, source := range env.sourceTenantIDs() {
		n, err := countEffectiveModels(env.DB, source)
		if err != nil {
			return err
		}
		report.count(fmt.Sprintf("source_%d_models", source), n)
		total += n
	}
	status := checkPass
	detail := "0 个未删除模型"
	if total > 0 {
		status = checkFail
		detail = fmt.Sprintf("%d 个未删除模型", total)
		if hasMetadata {
			skipped := metadata["skipped_builtin"] + metadata["skipped_managed"]
			if skipped > 0 {
				detail += fmt.Sprintf("（migrate-models 记录跳过 builtin=%d managed=%d）",
					metadata["skipped_builtin"], metadata["skipped_managed"])
			}
		}
	}
	report.add("模型源空间残留", status, detail)
	return nil
}

func checkModelTargetCount(
	env *Env, report *preflightReport, metadata map[string]int64, hasMetadata bool,
) error {
	actual, err := countEffectiveModels(env.DB, env.TargetTenantID)
	if err != nil {
		return err
	}
	report.count("target_models", actual)
	if !hasMetadata {
		report.add("目标模型计数", checkWarn, fmt.Sprintf(
			"目标空间 %d 个模型；未找到已完成的 migrate-models 步骤记录，无法核对", actual))
		return nil
	}
	expected := metadata["target_before"] + metadata["migrated"]
	status := checkPass
	detail := fmt.Sprintf("实际 %d，预期 %d（原 %d + 迁移 %d）",
		actual, expected, metadata["target_before"], metadata["migrated"])
	if actual != expected {
		status = checkFail
	} else if after, ok := metadata["target_after"]; ok && after != actual {
		status = checkFail
		detail += fmt.Sprintf("；步骤记录 target_after=%d", after)
	}
	report.add("目标模型计数", status, detail)
	return nil
}

func checkModelDefaults(env *Env, report *preflightReport) error {
	hasType, err := tableHasColumn(env, "models", "type")
	if err != nil {
		return err
	}
	hasDefault, err := tableHasColumn(env, "models", "is_default")
	if err != nil {
		return err
	}
	if !hasType || !hasDefault {
		report.add("模型默认唯一", checkWarn, "models 缺少 type/is_default 列，跳过")
		return nil
	}
	query := env.DB.Table("models").
		Where("tenant_id = ? AND is_default = ?", env.TargetTenantID, true)
	hasDeletedAt, err := tableHasColumn(env, "models", "deleted_at")
	if err != nil {
		return err
	}
	if hasDeletedAt {
		query = query.Where("deleted_at IS NULL")
	}
	var defaultTotal int64
	if err := query.Count(&defaultTotal).Error; err != nil {
		return fmt.Errorf("统计目标默认模型失败：%w", err)
	}
	report.count("target_default_models", defaultTotal)

	type typeCount struct {
		Type  string `gorm:"column:type"`
		Count int64  `gorm:"column:cnt"`
	}
	var duplicates []typeCount
	dupQuery := env.DB.Table("models").
		Select("type, COUNT(*) AS cnt").
		Where("tenant_id = ? AND is_default = ?", env.TargetTenantID, true)
	if hasDeletedAt {
		dupQuery = dupQuery.Where("deleted_at IS NULL")
	}
	if err := dupQuery.Group("type").Having("COUNT(*) > 1").Scan(&duplicates).Error; err != nil {
		return fmt.Errorf("检查默认模型唯一性失败：%w", err)
	}
	status, detail := checkPass, "每个 type 至多 1 个默认"
	if len(duplicates) > 0 {
		status = checkFail
		names := make([]string, 0, len(duplicates))
		for _, item := range duplicates {
			names = append(names, fmt.Sprintf("%s=%d", item.Type, item.Count))
		}
		sort.Strings(names)
		detail = "多个 type 存在重复默认：" + strings.Join(names, ", ")
	}
	report.add("模型默认唯一", status, detail)
	return nil
}

func checkModelNamePolicy(
	report *preflightReport, metadata map[string]int64, hasMetadata bool,
) {
	if !hasMetadata {
		report.add("重名策略执行", checkWarn, "无 migrate-models 步骤记录，无法核对")
		return
	}
	switch {
	case metadata["policy_suffix"] == 1:
		status := checkPass
		detail := fmt.Sprintf("suffix：重名 %d，改名 %d",
			metadata["name_conflicts"], metadata["renamed"])
		if metadata["renamed"] != metadata["name_conflicts"] {
			status = checkFail
		}
		report.add("重名策略执行", status, detail)
	case metadata["policy_keep"] == 1:
		status := checkPass
		detail := fmt.Sprintf("keep：重名 %d，改名 %d",
			metadata["name_conflicts"], metadata["renamed"])
		if metadata["renamed"] != 0 {
			status = checkFail
		}
		report.add("重名策略执行", status, detail)
	default:
		report.add("重名策略执行", checkWarn, "步骤记录缺少重名策略")
	}
}

func checkDanglingModelRefs(env *Env, report *preflightReport) error {
	modelsHasDeletedAt, err := tableHasColumn(env, "models", "deleted_at")
	if err != nil {
		return err
	}
	var total, checked int64
	var failing []string
	for _, ref := range modelReferences {
		exists, err := tableExists(env, ref.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		columnExists, err := tableHasColumn(env, ref.table, ref.column)
		if err != nil {
			return err
		}
		if !columnExists {
			continue
		}
		n, err := countDanglingModelRefs(env, ref, modelsHasDeletedAt)
		if err != nil {
			return err
		}
		report.count("dangling_"+ref.countKey(), n)
		checked++
		total += n
		if n > 0 {
			failing = append(failing, fmt.Sprintf("%s=%d", ref.countKey(), n))
		}
	}
	status, detail := checkPass, fmt.Sprintf("检查 %d 组模型引用，无悬空", checked)
	if total > 0 {
		status = checkFail
		sort.Strings(failing)
		detail = fmt.Sprintf("%d 处悬空（%s）", total, strings.Join(failing, ", "))
	}
	report.add("模型引用悬空", status, detail)
	return nil
}

func countDanglingModelRefs(env *Env, ref modelReference, modelsHasDeletedAt bool) (int64, error) {
	expression := modelRefExpression(env, ref)
	conditions := []string{expression + " IS NOT NULL", expression + " <> ''"}
	hasDeletedAt, err := tableHasColumn(env, ref.table, "deleted_at")
	if err != nil {
		return 0, err
	}
	if hasDeletedAt {
		conditions = append(conditions, ref.table+".deleted_at IS NULL")
	}
	subquery := "SELECT 1 FROM models AS m WHERE m.id = " + expression
	if modelsHasDeletedAt {
		subquery += " AND m.deleted_at IS NULL"
	}
	statement := fmt.Sprintf(
		"SELECT COUNT(*) FROM %s WHERE %s AND NOT EXISTS (%s)",
		ref.table, strings.Join(conditions, " AND "), subquery)
	var n int64
	if err := env.DB.Raw(statement).Scan(&n).Error; err != nil {
		return 0, fmt.Errorf("检查 %s 模型引用失败：%w", ref.countKey(), err)
	}
	return n, nil
}

func modelRefExpression(env *Env, ref modelReference) string {
	base := ref.table + "." + ref.column
	if ref.jsonPath == "" {
		return base
	}
	if env.Dialect == DialectSQLite {
		// SQLite 的 JSON 列是 TEXT，历史行可能是空串/非 JSON；json_valid 先挡住。
		return fmt.Sprintf(
			"CASE WHEN json_valid(%s) THEN json_extract(%s, '$.%s') END",
			base, base, ref.jsonPath)
	}
	return fmt.Sprintf("(%s->>'%s')", base, ref.jsonPath)
}

func (r modelReference) countKey() string {
	if r.jsonPath == "" {
		return r.table + "_" + r.column
	}
	return r.table + "_" + r.column + "_" + r.jsonPath
}

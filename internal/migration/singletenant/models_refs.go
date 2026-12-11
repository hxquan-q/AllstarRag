package singletenant

import (
	"fmt"
	"sort"
	"strings"
)

// modelReference 描述一处可能引用 models.id 的列或 JSON 字段。
// tenantColumn 为空表示资源归属列为 tenant_id；tenants 表用 id。
type modelReference struct {
	table        string
	column       string
	jsonPath     string
	tenantColumn string
}

// modelReferences 覆盖 KB、会话、agent、automation、记忆向量与空间默认设置的已知模型引用。
// 列不存在时按方言精确探测后跳过。
var modelReferences = []modelReference{
	{table: "knowledge_bases", column: "embedding_model_id"},
	{table: "knowledge_bases", column: "summary_model_id"},
	{table: "knowledge_bases", column: "rerank_model_id"},
	{table: "knowledge_bases", column: "asr_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "auto_tag_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "profile_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "vlm_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "image_processing_config", jsonPath: "model_id"},
	{table: "knowledge_bases", column: "wiki_config", jsonPath: "synthesis_model_id"},
	{table: "knowledges", column: "embedding_model_id"},
	{table: "sessions", column: "embedding_model_id"},
	{table: "sessions", column: "summary_model_id"},
	{table: "sessions", column: "rerank_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "model_id"},
	{table: "custom_agents", column: "config", jsonPath: "rerank_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "vlm_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "asr_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "query_understand_model_id"},
	{table: "custom_agents", column: "config", jsonPath: "question_suggestions.follow_ups.model_id"},
	{table: "automations", column: "model_id"},
	{table: "memory_item_embeddings", column: "model_id"},
	{table: "tenants", column: "default_settings", jsonPath: "chat_model_id", tenantColumn: "id"},
	{table: "tenants", column: "default_settings", jsonPath: "utility_model_id", tenantColumn: "id"},
	{table: "tenants", column: "default_settings", jsonPath: "embedding_model_id", tenantColumn: "id"},
	{table: "tenants", column: "default_settings", jsonPath: "rerank_model_id", tenantColumn: "id"},
	{table: "tenants", column: "default_settings", jsonPath: "vlm_model_id", tenantColumn: "id"},
	{table: "tenants", column: "default_settings", jsonPath: "asr_model_id", tenantColumn: "id"},
	{table: "tenants", column: "chat_history_config", jsonPath: "embedding_model_id", tenantColumn: "id"},
	{table: "tenants", column: "retrieval_config", jsonPath: "rerank_model_id", tenantColumn: "id"},
	{table: "tenants", column: "memory_config", jsonPath: "extract_model_id", tenantColumn: "id"},
	{table: "tenants", column: "memory_config", jsonPath: "embedding_model_id", tenantColumn: "id"},
	{table: "tenants", column: "web_search_config", jsonPath: "embedding_model_id", tenantColumn: "id"},
	{table: "tenants", column: "web_search_config", jsonPath: "rerank_model_id", tenantColumn: "id"},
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
	// 悬空检查只要求「模型存在」：各租户自己的行引用自己空间/10000 非内置模型
	// 在运行时合法；Q2 的租户口径只用于已限定 10024 的租户一致检查（H-C）。
	missing := "SELECT 1 FROM models AS m WHERE m.id = " + expression
	if modelsHasDeletedAt {
		missing += " AND m.deleted_at IS NULL"
	}
	predicate, predicateArgs := allowedModelPredicate(env)
	notAllowed := "SELECT 1 FROM models AS m WHERE m.id = " + expression
	if modelsHasDeletedAt {
		notAllowed += " AND m.deleted_at IS NULL"
	}
	notAllowed += " AND " + predicate
	// 悬空 = 模型不存在；或引用行属于 10024 且模型不在 10024/10000 内置范围。
	// Q2 只对已归一到 10024 的行生效，不误伤 10000/待删空间自己的引用（H-C）。
	statement := fmt.Sprintf(
		"SELECT COUNT(*) FROM %s WHERE %s AND (NOT EXISTS (%s) OR (%s.%s = ? AND NOT EXISTS (%s)))",
		ref.table, strings.Join(conditions, " AND "), missing,
		ref.table, ref.tenantColumnName(), notAllowed)
	args := []any{env.TargetTenantID}
	args = append(args, predicateArgs...)
	var n int64
	if err := env.DB.Raw(statement, args...).Scan(&n).Error; err != nil {
		return 0, fmt.Errorf("检查 %s 模型引用失败：%w", ref.countKey(), err)
	}
	return n, nil
}

// allowedModelPredicate 是运行时真正认可的模型范围：本空间模型，或 10000 的
// is_builtin 模型。10000 的非内置模型运行时会报“模型不存在”，门禁必须一致（Q2）。
func allowedModelPredicate(env *Env) (string, []any) {
	hasBuiltin, err := tableHasColumn(env, "models", "is_builtin")
	if err != nil || !hasBuiltin {
		return "m.tenant_id = ?", []any{env.TargetTenantID}
	}
	return "(m.tenant_id = ? OR (m.tenant_id = ? AND m.is_builtin = ?))",
		[]any{env.TargetTenantID, ProtectedTenantIDPlatform, true}
}

func modelRefExpression(env *Env, ref modelReference) string {
	base := ref.table + "." + ref.column
	if ref.jsonPath == "" {
		return base
	}
	parts := strings.Split(ref.jsonPath, ".")
	if env.Dialect == DialectSQLite {
		// SQLite 的 JSON 列是 TEXT，历史行可能是空串/非 JSON；json_valid 先挡住。
		return fmt.Sprintf(
			"CASE WHEN json_valid(%s) THEN json_extract(%s, '$.%s') END",
			base, base, strings.Join(parts, "."))
	}
	expression := base
	for index, part := range parts {
		if index == len(parts)-1 {
			expression += fmt.Sprintf("->>'%s'", part)
			continue
		}
		expression = fmt.Sprintf("(%s->'%s')", expression, part)
	}
	return expression
}

// checkModelTenantConsistency 要求 10024 资源引用的模型属于 10024 或 10000（平台内置）。
// 引用源空间未迁移模型时 FAIL，避免 T16 迁入/后续使用才暴露悬空。
func checkModelTenantConsistency(env *Env, report *preflightReport) error {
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
		n, err := countForeignModelRefs(env, ref, modelsHasDeletedAt)
		if err != nil {
			return err
		}
		report.count("foreign_"+ref.countKey(), n)
		checked++
		total += n
		if n > 0 {
			failing = append(failing, fmt.Sprintf("%s=%d", ref.countKey(), n))
		}
	}
	status, detail := checkPass,
		fmt.Sprintf("检查 %d 组 10024 资源引用，模型均属 10024/10000", checked)
	if total > 0 {
		status = checkFail
		sort.Strings(failing)
		detail = fmt.Sprintf("%d 处引用了非 10024/10000 模型（%s）",
			total, strings.Join(failing, ", "))
	}
	report.add("模型引用租户一致", status, detail)
	return nil
}

func countForeignModelRefs(
	env *Env, ref modelReference, modelsHasDeletedAt bool,
) (int64, error) {
	expression := modelRefExpression(env, ref)
	conditions := []string{
		ref.table + "." + ref.tenantColumnName() + " = ?",
		expression + " IS NOT NULL",
		expression + " <> ''",
	}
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
	predicate, predicateArgs := allowedModelPredicate(env)
	// 悬空之外还有一类要 FAIL：模型存在，但属于 10000 且非 is_builtin。
	subquery += " AND NOT " + predicate
	statement := fmt.Sprintf(
		"SELECT COUNT(*) FROM %s WHERE %s AND EXISTS (%s)",
		ref.table, strings.Join(conditions, " AND "), subquery)
	args := []any{env.TargetTenantID}
	args = append(args, predicateArgs...)
	var n int64
	if err := env.DB.Raw(statement, args...).Scan(&n).Error; err != nil {
		return 0, fmt.Errorf("检查 %s 模型租户一致性失败：%w", ref.countKey(), err)
	}
	return n, nil
}

// annotateSkippedReferences 在 dry-run/apply 计划里标出：被跳过但仍有引用的模型。
func annotateSkippedReferences(env *Env, plan *modelPlan) error {
	if len(plan.skipped) == 0 {
		return nil
	}
	ids := make([]string, 0, len(plan.skipped))
	for _, skipped := range plan.skipped {
		ids = append(ids, skipped.row.ID)
	}
	counts, err := countReferencesByModelID(env, ids)
	if err != nil {
		return err
	}
	for _, skipped := range plan.skipped {
		n := counts[skipped.row.ID]
		if n == 0 {
			continue
		}
		plan.skippedReferenced++
		plan.notes = append(plan.notes, fmt.Sprintf(
			"[ref] %d/%s %q（跳过：%s）仍被 %d 处引用；迁移或改引用后再删源空间",
			skipped.row.TenantID, skipped.row.ID, skipped.row.Name, skipped.reason, n))
	}
	return nil
}

// countReferencesByModelID 按已知引用面统计每个模型 ID 被引用次数（只读）。
func countReferencesByModelID(env *Env, ids []string) (map[string]int64, error) {
	counts := map[string]int64{}
	if len(ids) == 0 {
		return counts, nil
	}
	for _, ref := range modelReferences {
		exists, err := tableExists(env, ref.table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		columnExists, err := tableHasColumn(env, ref.table, ref.column)
		if err != nil {
			return nil, err
		}
		if !columnExists {
			continue
		}
		expression := modelRefExpression(env, ref)
		query := env.DB.Table(ref.table).
			Select(expression+" AS model_id, COUNT(*) AS cnt").
			Where(expression+" IN ?", ids).
			Group(expression)
		hasDeletedAt, err := tableHasColumn(env, ref.table, "deleted_at")
		if err != nil {
			return nil, err
		}
		if hasDeletedAt {
			query = query.Where(ref.table + ".deleted_at IS NULL")
		}
		var rows []struct {
			ModelID string `gorm:"column:model_id"`
			Count   int64  `gorm:"column:cnt"`
		}
		if err := query.Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("统计 %s 模型引用失败：%w", ref.countKey(), err)
		}
		for _, row := range rows {
			counts[row.ModelID] += row.Count
		}
	}
	return counts, nil
}

func (r modelReference) tenantColumnName() string {
	if r.tenantColumn != "" {
		return r.tenantColumn
	}
	return "tenant_id"
}

func (r modelReference) countKey() string {
	if r.jsonPath == "" {
		return r.table + "_" + r.column
	}
	return r.table + "_" + r.column + "_" + r.jsonPath
}

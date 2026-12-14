package singletenant

import (
	"context"
	"fmt"
	"strings"
)

// tenant10022Plan 汇总 dry-run 与 apply 共用的迁移计划。
type tenant10022Plan struct {
	KBs             []kbRow
	IDs             []string
	MigratedAgents  []agentRow
	BuiltinSkipped  int64
	Tables          map[string]tablePlan
	Moves           []objectMove
	KnowledgeRows   []knowledgePathRow
	ResourceRows    []resourcePathRow
	ResourceIDs     []string
	ExcludedRes     int64
	SoftDeletedK    int64
	SoftDeletedR    int64
	ChunkRows       []chunkPathRow
	ChunkImageRows  []chunkImagePathRow
	ChunkRevision   []contentPathRow
	WikiRows        []wikiPathRow
	WikiRevision    []contentPathRow
	KBConfigRows    []kbConfigPathRow
	TargetBackendID string
	VectorRemap     map[string]string
	VectorStoreMove []string
	EmbeddingsKB    int64
	SharedRes       int64
	SessionsRefs    int64
	OtherRefs       map[string]int64
	Deps            agentDependencies
	SandboxMoves    []string
	MCPMoves        []string
	SkillMoves      []skillRow
	ShareCount      int64
	// YzjEmployees 是源空间待重归属的云之家员工行数（T25）。
	YzjEmployees int64
	// YzjEmployeesMigrated 是 apply 事务内实际重归属的行数（T25）。
	YzjEmployeesMigrated int64
	Notes                []string
}

type tablePlan struct {
	Source       int64
	TargetBefore int64
	Exists       bool
}

// RunMigrate10022 把 10022 的 KB/文档/切片/资源/自定义 agent 原地改归属到 10024。
// 物理对象先复制并回读校验，再在单事务内切换 DB 路径；旧对象留待 T18 清理。
func RunMigrate10022(ctx context.Context, env *Env) (StepResult, error) {
	if env.DB == nil {
		return StepResult{}, fmt.Errorf("migrate-10022 需要数据库连接")
	}
	if IsProtectedTenant(env.SourceSpaceTenantID) {
		return StepResult{}, fmt.Errorf("源空间 %d 受硬保护，拒绝迁移", env.SourceSpaceTenantID)
	}
	if env.TargetTenantID == ProtectedTenantIDPlatform {
		return StepResult{}, fmt.Errorf("目标空间 10000 受硬保护，拒绝写入")
	}
	if env.SourceSpaceTenantID == env.TargetTenantID {
		return StepResult{}, fmt.Errorf("源空间与目标空间相同（%d），无需迁移", env.SourceSpaceTenantID)
	}
	missing, err := missingTenant10022Tables(env)
	if err != nil {
		return StepResult{}, err
	}
	if len(missing) > 0 {
		if env.DryRun {
			return StepResult{
				Counts: map[string]int64{"schema_missing_tables": int64(len(missing))},
				Notes:  []string{"schema 缺少 " + strings.Join(missing, ",") + "，dry-run 只记录"},
			}, nil
		}
		return StepResult{}, fmt.Errorf("表 %s 不存在，无法执行 migrate-10022",
			strings.Join(missing, ", "))
	}
	plan, err := buildTenant10022Plan(env)
	if err != nil {
		return StepResult{}, err
	}
	baseline, planMeta, metaNotes, err := prepareT16Metadata(env, plan)
	if err != nil {
		return StepResult{}, err
	}
	plan.Notes = append(plan.Notes, metaNotes...)
	// dry-run 只构造描述，不创建存储服务：上游 MinIO 构造会在桶不存在时建桶。
	mover, err := newStorageFileMover(env, false)
	if err != nil {
		return StepResult{}, err
	}
	plan.Notes = append(plan.Notes, storeDescriptionNotes(mover)...)
	if env.DryRun {
		env.T16Baseline = baseline
		counts := map[string]int64{}
		mergeCounts(counts, planMeta)
		mergeCounts(counts, baseline)
		return StepResult{Counts: counts, Notes: plan.Notes}, nil
	}
	if err := confirmStorageTarget(env, mover); err != nil {
		return StepResult{}, err
	}
	if err := mover.connect(); err != nil {
		return StepResult{}, err
	}
	result, err := applyTenant10022(ctx, env, plan, mover)
	if err != nil {
		return StepResult{}, err
	}
	// 计划计数以首次 apply 前写入的 plan 子步骤为准，覆盖重跑时的空计划计数（N-H1）。
	mergePlanCounts(result.Counts, planMeta)
	mergeCounts(result.Counts, baseline)
	return result, nil
}

func buildTenant10022Plan(env *Env) (*tenant10022Plan, error) {
	plan := &tenant10022Plan{
		Tables:      map[string]tablePlan{},
		VectorRemap: map[string]string{},
		OtherRefs:   map[string]int64{},
	}
	kbs, err := loadSourceKBs(env)
	if err != nil {
		return nil, err
	}
	plan.KBs, plan.IDs = kbs, kbIDs(kbs)
	if len(kbs) == 0 {
		plan.Notes = append(plan.Notes, "[kb] 源空间没有未删除 KB；KB 子表将按 0 行处理")
	} else if len(kbs) > 1 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[warn] 源空间有 %d 个未删除 KB（票面预期 1），将全部迁移", len(kbs)))
	}
	for _, table := range append(append([]string{}, kbScopedTenantTables...),
		"resources", "resource_bindings", "custom_agents", "agent_shares") {
		item, err := buildTablePlan(env, table, plan.IDs)
		if err != nil {
			return nil, err
		}
		plan.Tables[table] = item
	}
	employees, err := countSourceYunzhijiaEmployees(env)
	if err != nil {
		return nil, err
	}
	plan.YzjEmployees = employees
	if err := collectPathRows(env, plan); err != nil {
		return nil, err
	}
	if err := collectAgents(env, plan); err != nil {
		return nil, err
	}
	if err := collectReferences(env, plan); err != nil {
		return nil, err
	}
	if err := collectVectors(env, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func buildTablePlan(env *Env, table string, ids []string) (tablePlan, error) {
	item := tablePlan{}
	var err error
	switch table {
	case "resources":
		item.Source, err = countMigratableResources(env)
		item.Exists = true
	case "resource_bindings", "custom_agents":
		item.Source, item.Exists, err = countTableForTenant(env, table, env.SourceSpaceTenantID)
	case "agent_shares":
		// 由 collectAgents 计数；这里只标记表是否存在。
		item.Exists, err = tableExists(env, table)
	default:
		item.Source, item.Exists, err = countKBScopedRows(env, table, env.SourceSpaceTenantID, ids)
	}
	if err != nil {
		return item, err
	}
	if !item.Exists {
		return item, nil
	}
	if table == "agent_shares" {
		return item, nil
	}
	switch table {
	case "resources":
		item.TargetBefore, err = countActiveResourcesForTenant(env, env.TargetTenantID)
	case "resource_bindings", "custom_agents":
		item.TargetBefore, _, err = countTableForTenant(env, table, env.TargetTenantID)
	default:
		item.TargetBefore, _, err = countKBScopedTarget(env, table, env.TargetTenantID, ids)
	}
	return item, err
}

// countKBScopedTarget 只统计目标空间里与待迁 KB 相同 ID 的行；KB ID 迁移后不变。
// 有 deleted_at 的表排除软删行：软删子表行不迁、不计数（H1）。
func countKBScopedTarget(env *Env, table string, tenantID uint64, ids []string) (int64, bool, error) {
	if len(ids) == 0 {
		return 0, true, nil
	}
	query := env.DB.Table(table).Where("tenant_id = ? AND knowledge_base_id IN ?", tenantID, ids)
	if hasDeleted, err := tableHasColumn(env, table, "deleted_at"); err != nil {
		return 0, true, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	if table == "wiki_page_revisions" {
		activePages := env.DB.Table("wiki_pages").Select("id").
			Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL", tenantID, ids)
		query = query.Where("page_id IN (?)", activePages)
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, true, fmt.Errorf("统计目标 %s 失败：%w", table, err)
	}
	return n, true, nil
}

// countActiveResourcesForTenant 统计目标空间的活动资源（排除软删）。
func countActiveResourcesForTenant(env *Env, tenantID uint64) (int64, error) {
	var n int64
	query := env.DB.Table("resources").Where("tenant_id = ?", tenantID)
	if hasDeleted, err := tableHasColumn(env, "resources", "deleted_at"); err != nil {
		return 0, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计目标 resources 失败：%w", err)
	}
	return n, nil
}

func collectPathRows(env *Env, plan *tenant10022Plan) error {
	var err error
	if plan.KnowledgeRows, err = loadKnowledgePaths(env, plan.IDs); err != nil {
		return err
	}
	if plan.ResourceRows, err = loadResourcePaths(env); err != nil {
		return err
	}
	for _, row := range plan.ResourceRows {
		plan.ResourceIDs = append(plan.ResourceIDs, row.ID)
	}
	totalResources, _, err := countTableForTenant(env, "resources", env.SourceSpaceTenantID)
	if err != nil {
		return err
	}
	plan.SoftDeletedK, err = countSoftDeleted(env, "knowledges", "knowledge_base_id IN ?", plan.IDs)
	if err != nil {
		return err
	}
	plan.SoftDeletedR, _, err = countTableDeleted(env, "resources")
	if err != nil {
		return err
	}
	plan.ExcludedRes = totalResources - int64(len(plan.ResourceRows)) - plan.SoftDeletedR
	if plan.ExcludedRes > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[skip] %d 个会话附件/临时文档资源及 binding 留在 10022，随 T18 删除", plan.ExcludedRes))
	}
	if plan.SoftDeletedK+plan.SoftDeletedR > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[skip] 软删 knowledge %d、resource %d 不迁、不复制，留在 10022 随 T18 删除",
			plan.SoftDeletedK, plan.SoftDeletedR))
	}
	sourceBindings, err := countResourceBindings(env, env.SourceSpaceTenantID, plan.ResourceIDs)
	if err != nil {
		return err
	}
	item := plan.Tables["resource_bindings"]
	item.Source = sourceBindings
	plan.Tables["resource_bindings"] = item
	if plan.ChunkRows, err = loadChunkPaths(env, plan.IDs); err != nil {
		return err
	}
	if plan.ChunkImageRows, err = loadChunkImagePaths(env, plan.IDs); err != nil {
		return err
	}
	if plan.ChunkRevision, err = loadChunkRevisions(env, plan.IDs); err != nil {
		return err
	}
	if plan.WikiRows, err = loadWikiPages(env, plan.IDs); err != nil {
		return err
	}
	if plan.WikiRevision, err = loadWikiRevisions(env, plan.IDs); err != nil {
		return err
	}
	if plan.KBConfigRows, err = loadKBConfigPaths(env, plan.IDs); err != nil {
		return err
	}
	if plan.SharedRes, err = countSharedAttachmentResources(env, plan.IDs); err != nil {
		return err
	}
	if plan.SharedRes > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[files] %d 个资源同时挂 message/temporary_document 与 knowledge binding，按 H5 随 KB 迁移", plan.SharedRes))
	}
	plan.Moves = collectObjectMoves(env, plan)
	plan.Notes = append(plan.Notes, fmt.Sprintf("[files] 待复制对象 %d 个（去重后），字节数只在 apply 时统计",
		int64(len(dedupeMoves(plan.Moves)))))
	return nil
}

func collectObjectMoves(env *Env, plan *tenant10022Plan) []objectMove {
	var moves []objectMove
	add := func(value, segment string) {
		for _, path := range ExtractTenantPaths(value, env.SourceSpaceTenantID) {
			moves = append(moves, objectMove{Source: path, Segment: segment})
		}
	}
	for _, row := range plan.KnowledgeRows {
		if !row.Deleted {
			add(row.Path, row.ID)
		}
	}
	for _, row := range plan.ResourceRows {
		if !row.Deleted {
			add(row.Path, "resources")
		}
	}
	for _, row := range plan.ChunkRows {
		if row.Deleted {
			continue
		}
		segment := row.KnowledgeID
		if segment == "" {
			segment = "images"
		}
		add(row.Content, segment)
		add(row.ImageInfo, segment)
	}
	for _, row := range plan.ChunkImageRows {
		segment := row.KnowledgeID
		if segment == "" {
			segment = "images"
		}
		add(row.URL, segment)
		add(row.OriginalURL, segment)
	}
	for _, row := range plan.WikiRows {
		add(row.Content, "wiki")
		add(row.Summary, "wiki")
	}
	for _, row := range plan.WikiRevision {
		add(row.Content, "wiki")
	}
	for _, row := range plan.KBConfigRows {
		add(stringOrEmpty(row.WikiConfig), "kb")
		add(stringOrEmpty(row.Extract), "kb")
	}
	return moves
}

func collectAgents(env *Env, plan *tenant10022Plan) error {
	rows, err := loadSourceAgents(env)
	if err != nil {
		return err
	}
	for _, row := range rows {
		switch {
		case row.Deleted:
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[skip] agent %s 已软删，留给 T18", row.ID))
		case row.IsBuiltin:
			plan.BuiltinSkipped++
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[skip] 内置 agent %s：10024 已有内置行，不复制", row.ID))
		default:
			plan.MigratedAgents = append(plan.MigratedAgents, row)
		}
	}
	agentIDs := make([]string, 0, len(plan.MigratedAgents))
	for _, row := range plan.MigratedAgents {
		agentIDs = append(agentIDs, row.ID)
	}
	if plan.ShareCount, err = countAgentSharesBySource(env, agentIDs, env.SourceSpaceTenantID); err != nil {
		return err
	}
	plan.Tables["agent_shares"] = tablePlan{
		Source:       plan.ShareCount,
		TargetBefore: 0,
		Exists:       plan.Tables["agent_shares"].Exists,
	}
	plan.Deps = parseAgentDependencies(plan.MigratedAgents)
	if plan.Deps.invalidJSON > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[warn] %d 个 agent config 不是合法 JSON；apply 会按原文保留并仅在 verify 报错",
			plan.Deps.invalidJSON))
	}
	if err := collectAgentDependencies(env, plan); err != nil {
		return err
	}
	if err := checkTargetAgentCollisions(env, plan); err != nil {
		return err
	}
	return nil
}

func tenant10022PlanCounts(_ *Env, plan *tenant10022Plan) map[string]int64 {
	counts := map[string]int64{
		"source_kbs":       int64(len(plan.IDs)),
		"planned_objects":  int64(len(dedupeMoves(plan.Moves))),
		"planned_agents":   int64(len(plan.MigratedAgents)),
		"skipped_builtin":  plan.BuiltinSkipped,
		"agent_shares":     plan.ShareCount,
		"sandbox_moves":    int64(len(plan.SandboxMoves)),
		"mcp_moves":        int64(len(plan.MCPMoves)),
		"skill_moves":      int64(len(plan.SkillMoves)),
		"sessions_refs":    plan.SessionsRefs,
		"embeddings_kb":    plan.EmbeddingsKB,
		"shared_resources": plan.SharedRes,
	}
	// T25：10022 重归属前先报告待迁移的云之家员工行数，apply 后报告实际迁移数。
	counts["source_yunzhijia_employees"] = plan.YzjEmployees
	counts["yunzhijia_employees_migrated"] = plan.YzjEmployeesMigrated
	for table, item := range plan.Tables {
		counts["source_"+table] = item.Source
		counts["target_before_"+table] = item.TargetBefore
	}
	for _, kb := range plan.KBs {
		counts["kb_id_"+kb.ID] = 1
	}
	for _, agent := range plan.MigratedAgents {
		counts["agent_id_"+agent.ID] = 1
	}
	counts["excluded_attachments"] = plan.ExcludedRes
	counts["excluded_soft_deleted_knowledges"] = plan.SoftDeletedK
	counts["excluded_soft_deleted_resources"] = plan.SoftDeletedR
	return counts
}

// modelRefMissing 检查 agent config 引用的模型是否已在 10024/10000。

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
	Agents          []agentRow
	MigratedAgents  []agentRow
	BuiltinSkipped  int64
	Tables          map[string]tablePlan
	Moves           []objectMove
	KnowledgeRows   []knowledgePathRow
	ResourceRows    []resourcePathRow
	ChunkRows       []chunkPathRow
	ChunkImageRows  []chunkImagePathRow
	ChunkRevision   []contentPathRow
	WikiRows        []wikiPathRow
	WikiRevision    []contentPathRow
	KBConfigRows    []kbConfigPathRow
	TargetBackendID string
	VectorRemap     map[string]string
	EmbeddingsKB    int64
	EmbeddingsTotal int64
	SessionsRefs    int64
	OtherRefs       map[string]int64
	Deps            agentDependencies
	SandboxMoves    []string
	MCPMoves        []string
	SkillMoves      []skillRow
	ShareCount      int64
	Notes           []string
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
	if env.DryRun {
		counts := tenant10022PlanCounts(env, plan)
		counts["planned_objects"] = int64(len(dedupeMoves(plan.Moves)))
		counts["planned_agents"] = int64(len(plan.MigratedAgents))
		return StepResult{Counts: counts, Notes: plan.Notes}, nil
	}
	return applyTenant10022(ctx, env, plan)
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
	case "resources", "resource_bindings", "custom_agents":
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
	if table == "resources" || table == "resource_bindings" || table == "custom_agents" {
		item.TargetBefore, _, err = countTableForTenant(env, table, env.TargetTenantID)
	} else {
		item.TargetBefore, _, err = countKBScopedTarget(env, table, env.TargetTenantID, ids)
	}
	return item, err
}

// countKBScopedTarget 只统计目标空间里与待迁 KB 相同 ID 的行；KB ID 迁移后不变。
func countKBScopedTarget(env *Env, table string, tenantID uint64, ids []string) (int64, bool, error) {
	if len(ids) == 0 {
		return 0, true, nil
	}
	query := env.DB.Table(table).Where("tenant_id = ? AND knowledge_base_id IN ?", tenantID, ids)
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, true, fmt.Errorf("统计目标 %s 失败：%w", table, err)
	}
	return n, true, nil
}

func collectPathRows(env *Env, plan *tenant10022Plan) error {
	var err error
	if plan.KnowledgeRows, err = loadKnowledgePaths(env, plan.IDs); err != nil {
		return err
	}
	if plan.ResourceRows, err = loadResourcePaths(env); err != nil {
		return err
	}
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
	plan.Moves = collectObjectMoves(plan)
	plan.Notes = append(plan.Notes, fmt.Sprintf("[files] 待复制对象 %d 个（去重后），字节数只在 apply 时统计",
		int64(len(dedupeMoves(plan.Moves)))))
	return nil
}

func collectObjectMoves(plan *tenant10022Plan) []objectMove {
	var moves []objectMove
	add := func(value, segment string) {
		for _, path := range ExtractTenantPaths(value, DefaultSourceSpaceTenantID) {
			moves = append(moves, objectMove{Source: path, Segment: segment})
		}
	}
	for _, row := range plan.KnowledgeRows {
		add(row.Path, row.ID)
	}
	for _, row := range plan.ResourceRows {
		add(row.Path, "resources")
	}
	for _, row := range plan.ChunkRows {
		segment := row.KnowledgeID
		if segment == "" {
			segment = "images"
		}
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
			plan.Agents = append(plan.Agents, row)
			plan.MigratedAgents = append(plan.MigratedAgents, row)
		}
	}
	agentIDs := make([]string, 0, len(plan.MigratedAgents))
	for _, row := range plan.MigratedAgents {
		agentIDs = append(agentIDs, row.ID)
	}
	if plan.ShareCount, err = countAgentShares(env, agentIDs); err != nil {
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

func checkTargetAgentCollisions(env *Env, plan *tenant10022Plan) error {
	for _, row := range plan.MigratedAgents {
		var n int64
		if err := env.DB.Table("custom_agents").
			Where("id = ? AND tenant_id = ?", row.ID, env.TargetTenantID).Count(&n).Error; err != nil {
			return fmt.Errorf("检查 agent 冲突失败：%w", err)
		}
		if n > 0 && !env.DryRun {
			return fmt.Errorf("agent %s 在 10024 已存在（复合主键冲突），拒绝覆盖", row.ID)
		}
	}
	return nil
}

// collectAgentDependencies 找出 agent 引用的 10022 MCP/sandbox/skill 行；
// 这些行随 agent 一起重归属，保证迁移后引用不悬空。
func collectAgentDependencies(env *Env, plan *tenant10022Plan) error {
	for _, id := range plan.Deps.SandboxIDs {
		moved, err := dependencyInSource(env, "tenant_sandbox_configs", id)
		if err != nil {
			return err
		}
		if moved {
			plan.SandboxMoves = append(plan.SandboxMoves, id)
		} else if !dependencyInTarget(env, "tenant_sandbox_configs", id) {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[warn] agent 引用的 sandbox_config_id=%s 在 10022/10024 都不存在", id))
		}
	}
	for _, id := range plan.Deps.MCPIDs {
		moved, err := dependencyInSource(env, "mcp_services", id)
		if err != nil {
			return err
		}
		if moved {
			plan.MCPMoves = append(plan.MCPMoves, id)
		} else if !dependencyInTarget(env, "mcp_services", id) {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[warn] agent 引用的 mcp_service_id=%s 在 10022/10024 都不存在", id))
		}
	}
	skills, err := loadSkillsForConfigs(env, plan.SandboxMoves)
	if err != nil {
		return err
	}
	for _, skill := range skills {
		if !skill.Deleted {
			plan.SkillMoves = append(plan.SkillMoves, skill)
		}
	}
	plan.Notes = append(plan.Notes, fmt.Sprintf(
		"[agent] 自定义 agent %d 个；沙箱 %d、MCP %d、skill %d 随迁；内置跳过 %d",
		len(plan.MigratedAgents), len(plan.SandboxMoves), len(plan.MCPMoves),
		len(plan.SkillMoves), plan.BuiltinSkipped))
	return nil
}

func dependencyInSource(env *Env, table, id string) (bool, error) {
	exists, err := tableExists(env, table)
	if err != nil || !exists {
		return false, err
	}
	var n int64
	err = env.DB.Table(table).
		Where("id = ? AND tenant_id = ?", id, env.SourceSpaceTenantID).Count(&n).Error
	return n > 0, err
}

func dependencyInTarget(env *Env, table, id string) bool {
	exists, err := tableExists(env, table)
	if err != nil || !exists {
		return false
	}
	var n int64
	err = env.DB.Table(table).
		Where("id = ? AND tenant_id = ?", id, env.TargetTenantID).Count(&n).Error
	return err == nil && n > 0
}

func collectReferences(env *Env, plan *tenant10022Plan) error {
	if len(plan.IDs) == 0 {
		return nil
	}
	for _, table := range kbReferencingNonMigratedTables {
		exists, err := tableExists(env, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		hasKB, err := tableHasColumn(env, table, "knowledge_base_id")
		if err != nil {
			return err
		}
		if !hasKB {
			continue
		}
		query := env.DB.Table(table).
			Where("knowledge_base_id IN ?", plan.IDs)
		if hasTenant, _ := tableHasColumn(env, table, "tenant_id"); hasTenant {
			query = query.Where("tenant_id = ?", env.SourceSpaceTenantID)
		}
		var n int64
		if err := query.Count(&n).Error; err != nil {
			return fmt.Errorf("统计 %s 引用失败：%w", table, err)
		}
		if n > 0 {
			plan.OtherRefs[table] = n
		}
		if table == "sessions" {
			plan.SessionsRefs = n
			continue
		}
		if n > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[warn] 非迁移表 %s 仍引用待迁 KB %d 行；T17/T18 前请人工确认", table, n))
		}
	}
	// agent 引用的 KB 必须在本票迁移集合或已在 10024。
	allowed := map[string]bool{}
	for _, id := range plan.IDs {
		allowed[id] = true
	}
	for _, id := range plan.Deps.KBIDs {
		if allowed[id] {
			continue
		}
		var n int64
		if err := env.DB.Table("knowledge_bases").
			Where("id = ? AND tenant_id = ?", id, env.TargetTenantID).Count(&n).Error; err != nil {
			return fmt.Errorf("检查 agent KB 引用失败：%w", err)
		}
		if n == 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"[warn] agent 引用的 KB %s 不在迁移范围且不在 10024；verify 将 FAIL", id))
		}
	}
	if plan.SessionsRefs > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"[warn] sessions 仍引用待迁 KB %d 行；会话按票面留在 10022，随 T18 删除", plan.SessionsRefs))
	}
	return nil
}

func collectVectors(env *Env, plan *tenant10022Plan) error {
	count, err := embeddingCountForKBs(env, plan.IDs)
	if err != nil {
		return err
	}
	plan.EmbeddingsKB = count
	total, err := countEmbeddings(env, "")
	if err == nil {
		plan.EmbeddingsTotal = total
	}
	for _, kb := range plan.KBs {
		newID, note, err := remapVectorStore(env, kb)
		if err != nil {
			if env.DryRun {
				plan.Notes = append(plan.Notes, "[warn] vector store："+err.Error())
				continue
			}
			return err
		}
		plan.VectorRemap[kb.ID] = newID
		if note != "" {
			plan.Notes = append(plan.Notes, fmt.Sprintf("[vector] KB %s：%s", kb.ID, note))
		}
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
		"embeddings_total": plan.EmbeddingsTotal,
		"embeddings_kb":    plan.EmbeddingsKB,
	}
	for table, item := range plan.Tables {
		counts["source_"+table] = item.Source
		counts["target_before_"+table] = item.TargetBefore
	}
	for _, kb := range plan.KBs {
		counts[kbNameHashKey(kb.Name)] = 1
	}
	return counts
}

// modelRefMissing 检查 agent config 引用的模型是否已在 10024/10000。
func modelRefMissing(env *Env, modelID string) (bool, error) {
	if strings.TrimSpace(modelID) == "" {
		return false, nil
	}
	var n int64
	err := env.DB.Table("models").Where("id = ? AND tenant_id IN ? AND deleted_at IS NULL",
		modelID, ProtectedTenantIDs).Count(&n).Error
	if err != nil {
		return false, fmt.Errorf("检查模型引用失败：%w", err)
	}
	return n == 0, nil
}

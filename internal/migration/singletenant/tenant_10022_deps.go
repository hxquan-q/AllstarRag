package singletenant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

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
	// 只记录迁移 KB 的 embeddings 数，按 kb_id 对账；不再比较「全库 embeddings
	// 总数」——T18 删除其他空间会合法减少总数，那样最终 verify 必然 FAIL（H2）。
	count, err := embeddingCountForKBs(env, plan.IDs)
	if err != nil {
		return err
	}
	plan.EmbeddingsKB = count
	for _, kb := range plan.KBs {
		newID, note, move, err := remapVectorStore(env, kb)
		if err != nil {
			if env.DryRun {
				plan.Notes = append(plan.Notes, "[warn] vector store："+err.Error())
				continue
			}
			return err
		}
		plan.VectorRemap[kb.ID] = newID
		if move {
			plan.VectorStoreMove = append(plan.VectorStoreMove, newID)
		}
		if note != "" {
			plan.Notes = append(plan.Notes, fmt.Sprintf("[vector] KB %s：%s", kb.ID, note))
		}
	}
	return nil
}

func modelRefMissing(env *Env, modelID string) (bool, error) {
	if strings.TrimSpace(modelID) == "" {
		return false, nil
	}
	hasBuiltin, err := tableHasColumn(env, "models", "is_builtin")
	if err != nil {
		return false, err
	}
	query := env.DB.Table("models").Where("id = ? AND deleted_at IS NULL", modelID)
	if hasBuiltin {
		// 运行时只认「本空间模型 OR 10000 的 is_builtin 模型」（Q2）。
		query = query.Where("tenant_id = ? OR (tenant_id = ? AND is_builtin = ?)",
			env.TargetTenantID, ProtectedTenantIDPlatform, true)
	} else {
		query = query.Where("tenant_id = ?", env.TargetTenantID)
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return false, fmt.Errorf("检查模型引用失败：%w", err)
	}
	return n == 0, nil
}

func parseAgentDependencies(rows []agentRow) agentDependencies {
	deps := agentDependencies{}
	seen := map[string]map[string]bool{
		"kb": {}, "model": {}, "mcp": {}, "sandbox": {}, "skill": {},
	}
	add := func(kind, value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[kind][value] {
			return
		}
		seen[kind][value] = true
		switch kind {
		case "kb":
			deps.KBIDs = append(deps.KBIDs, value)
		case "model":
			deps.ModelIDs = append(deps.ModelIDs, value)
		case "mcp":
			deps.MCPIDs = append(deps.MCPIDs, value)
		case "sandbox":
			deps.SandboxIDs = append(deps.SandboxIDs, value)
		case "skill":
			deps.SkillNames = append(deps.SkillNames, value)
		}
	}
	for _, row := range rows {
		var config types.CustomAgentConfig
		if strings.TrimSpace(row.Config) != "" {
			if err := json.Unmarshal([]byte(row.Config), &config); err != nil {
				deps.invalidJSON++
				continue
			}
		}
		for _, id := range config.KnowledgeBases {
			add("kb", id)
		}
		for _, id := range []string{
			config.ModelID, config.RerankModelID, config.VLMModelID, config.ASRModelID,
			config.QueryUnderstandModelID,
		} {
			add("model", id)
		}
		if config.QuestionSuggestions != nil {
			add("model", config.QuestionSuggestions.FollowUps.ModelID)
		}
		if config.MCPSelectionMode == "selected" {
			for _, id := range config.MCPServices {
				add("mcp", id)
			}
		}
		if config.SkillsSelectionMode == "selected" {
			for _, name := range config.SelectedSkills {
				add("skill", name)
			}
		}
		add("sandbox", config.SandboxConfigID)
	}
	sort.Strings(deps.KBIDs)
	sort.Strings(deps.ModelIDs)
	sort.Strings(deps.MCPIDs)
	sort.Strings(deps.SandboxIDs)
	sort.Strings(deps.SkillNames)
	return deps
}

// remapVectorStore 把 10022 KB 的 vector_store_id 映射到 10024 的等价实例。
// 只接受同名或连接配置一致的实例；10022 自有实例改归属，10000 平台实例不动。
// 返回 move=true 表示该实例行需要改 tenant_id。
func remapVectorStore(env *Env, kb kbRow) (newID, note string, move bool, err error) {
	if kb.VectorStore == nil || strings.TrimSpace(*kb.VectorStore) == "" {
		return "", "env store（无 DB 绑定）", false, nil
	}
	sourceID := strings.TrimSpace(*kb.VectorStore)
	var source types.VectorStore
	if err := env.DB.Table("vector_stores").Where("id = ?", sourceID).Take(&source).Error; err != nil {
		return "", "", false, fmt.Errorf("KB %s 的 vector_store_id %s 不存在", kb.ID, sourceID)
	}
	if source.TenantID == ProtectedTenantIDPlatform {
		return source.ID, "引用 10000 平台实例，保持不动", false, nil
	}
	var candidates []types.VectorStore
	if err := env.DB.Table("vector_stores").
		Where("tenant_id = ? AND engine_type = ? AND deleted_at IS NULL",
			env.TargetTenantID, source.EngineType).
		Order("id").Find(&candidates).Error; err != nil {
		return "", "", false, fmt.Errorf("读取目标空间 vector_stores 失败：%w", err)
	}
	for _, candidate := range candidates {
		if candidate.Name == source.Name {
			return candidate.ID, "按同名映射到 10024", false, nil
		}
		sourceKey := vectorStoreConnectionKey(source)
		candidateKey := vectorStoreConnectionKey(candidate)
		if sourceKey != "" && sourceKey == candidateKey {
			return candidate.ID, "按连接配置一致映射到 10024", false, nil
		}
	}
	if source.TenantID == env.SourceSpaceTenantID {
		return source.ID, "10022 自有实例改归属到 10024", true, nil
	}
	return "", "", false, fmt.Errorf(
		"KB %s 绑定 vector_store_id=%s（引擎 %s，租户 %d），10024 无同名/同连接配置实例，拒绝静默改指向",
		kb.ID, sourceID, source.EngineType, source.TenantID)
}

// vectorStoreConnectionKey 只用可比较的连接字段，忽略凭据/版本；零值配置返回
// 空字符串，避免两个空配置被误判为同一实例。
func vectorStoreConnectionKey(store types.VectorStore) string {
	config := store.ConnectionConfig
	endpoint := config.GetEndpoint()
	if endpoint == "" && config.GrpcAddress == "" && !config.UseDefaultConnection {
		return ""
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%t|%d",
		store.EngineType, endpoint, config.Database, config.GrpcAddress, config.Scheme,
		config.UseDefaultConnection, config.HTTPPort)
}

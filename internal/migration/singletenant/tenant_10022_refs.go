package singletenant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// 10022 资源迁移涉及的 KB 子表。只更新 tenant_id 与路径列，不动业务主键。
var kbScopedTenantTables = []string{
	"knowledges", "chunks", "chunk_revisions", "chunk_images",
	"knowledge_tags", "wiki_pages", "wiki_folders", "wiki_page_issues",
	"wiki_page_revisions",
}

// 可能引用 KB 但 T16 不迁移的表；verify 输出计数供 T17/T18 人工确认。
var kbReferencingNonMigratedTables = []string{"sessions", "data_sources", "im_channels", "tenant_api_keys"}

type kbRow struct {
	ID          string  `gorm:"column:id"`
	Name        string  `gorm:"column:name"`
	StorageID   *string `gorm:"column:storage_backend_id"`
	VectorStore *string `gorm:"column:vector_store_id"`
	Deleted     bool    `gorm:"column:deleted"`
}

type agentRow struct {
	ID        string `gorm:"column:id"`
	Name      string `gorm:"column:name"`
	Config    string `gorm:"column:config"`
	IsBuiltin bool   `gorm:"column:is_builtin"`
	Deleted   bool   `gorm:"column:deleted"`
}

type knowledgePathRow struct {
	ID      string `gorm:"column:id"`
	KBID    string `gorm:"column:knowledge_base_id"`
	Path    string `gorm:"column:file_path"`
	Deleted bool   `gorm:"column:deleted"`
}

type resourcePathRow struct {
	ID        string  `gorm:"column:id"`
	BackendID *string `gorm:"column:storage_backend_id"`
	Provider  string  `gorm:"column:provider"`
	Path      string  `gorm:"column:physical_path"`
	Location  string  `gorm:"column:location_hash"`
	Size      int64   `gorm:"column:size"`
	Deleted   bool    `gorm:"column:deleted"`
}

type chunkPathRow struct {
	ID          string `gorm:"column:id"`
	KnowledgeID string `gorm:"column:knowledge_id"`
	ImageInfo   string `gorm:"column:image_info"`
}

type contentPathRow struct {
	ID      string `gorm:"column:id"`
	Content string `gorm:"column:content"`
}

type chunkImagePathRow struct {
	ChunkID     string `gorm:"column:chunk_id"`
	ImageIndex  int    `gorm:"column:image_index"`
	KnowledgeID string `gorm:"column:knowledge_id"`
	URL         string `gorm:"column:url"`
	OriginalURL string `gorm:"column:original_url"`
	ImageKey    string `gorm:"column:image_key"`
}

type wikiPathRow struct {
	ID      string `gorm:"column:id"`
	Content string `gorm:"column:content"`
	Summary string `gorm:"column:summary"`
}

type kbConfigPathRow struct {
	ID         string  `gorm:"column:id"`
	WikiConfig *string `gorm:"column:wiki_config"`
	Extract    *string `gorm:"column:extract_config"`
}

type skillRow struct {
	ID       string `gorm:"column:id"`
	ConfigID string `gorm:"column:sandbox_config_id"`
	Name     string `gorm:"column:name"`
	TenantID uint64 `gorm:"column:tenant_id"`
	Deleted  bool   `gorm:"column:deleted"`
}

// loadSourceKBs 读取 10022 未删除的 KB。软删 KB 不迁移，留给 T18。
func loadSourceKBs(env *Env) ([]kbRow, error) {
	var rows []kbRow
	err := env.DB.Table("knowledge_bases").
		Select("id, name, storage_backend_id, vector_store_id, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ?", env.SourceSpaceTenantID).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取源空间 KB 失败：%w", err)
	}
	out := rows[:0]
	for _, row := range rows {
		if !row.Deleted {
			out = append(out, row)
		}
	}
	return out, nil
}

func kbIDs(rows []kbRow) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

// countTableForTenant 统计某表 tenant_id=? 的行数；表不存在时返回 ok=false。
func countTableForTenant(env *Env, table string, tenantID uint64) (int64, bool, error) {
	exists, err := tableExists(env, table)
	if err != nil {
		return 0, false, err
	}
	if !exists {
		return 0, false, nil
	}
	hasTenant, err := tableHasColumn(env, table, "tenant_id")
	if err != nil {
		return 0, false, err
	}
	if !hasTenant {
		return 0, false, nil
	}
	query := env.DB.Table(table).Where("tenant_id = ?", tenantID)
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, true, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, true, nil
}

// countKBScopedRows 统计某 KB 子表在源空间的待迁行数。
func countKBScopedRows(env *Env, table string, tenantID uint64, ids []string) (int64, bool, error) {
	exists, err := tableExists(env, table)
	if err != nil {
		return 0, false, err
	}
	if !exists {
		return 0, false, nil
	}
	hasKB, err := tableHasColumn(env, table, "knowledge_base_id")
	if err != nil {
		return 0, false, err
	}
	if !hasKB {
		return 0, false, nil
	}
	query := env.DB.Table(table).Where("tenant_id = ?", tenantID)
	if len(ids) > 0 {
		query = query.Where("knowledge_base_id IN ?", ids)
	} else {
		query = query.Where("1 = 0")
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, true, fmt.Errorf("统计 %s 失败：%w", table, err)
	}
	return n, true, nil
}

func loadKnowledgePaths(env *Env, ids []string) ([]knowledgePathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []knowledgePathRow
	err := env.DB.Table("knowledges").
		Select("id, knowledge_base_id, file_path, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 knowledges 路径失败：%w", err)
	}
	return rows, nil
}

func loadResourcePaths(env *Env) ([]resourcePathRow, error) {
	var rows []resourcePathRow
	err := env.DB.Table("resources").
		Select("id, storage_backend_id, provider, physical_path, location_hash, size, "+
			"(deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ?", env.SourceSpaceTenantID).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 resources 路径失败：%w", err)
	}
	return rows, nil
}

func loadChunkPaths(env *Env, ids []string) ([]chunkPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []chunkPathRow
	err := env.DB.Table("chunks").
		Select("id, knowledge_id, image_info").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 chunks 图片路径失败：%w", err)
	}
	return rows, nil
}

func loadChunkImagePaths(env *Env, ids []string) ([]chunkImagePathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []chunkImagePathRow
	err := env.DB.Table("chunk_images").
		Select("chunk_id, image_index, knowledge_id, url, original_url, image_key").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("chunk_id, image_index").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 chunk_images 路径失败：%w", err)
	}
	return rows, nil
}

func loadChunkRevisions(env *Env, ids []string) ([]contentPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []contentPathRow
	err := env.DB.Table("chunk_revisions").
		Select("id, content").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 chunk_revisions 失败：%w", err)
	}
	return rows, nil
}

func loadWikiPages(env *Env, ids []string) ([]wikiPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ok, err := tableReady(env, "wiki_pages", "id", "content", "summary", "knowledge_base_id")
	if err != nil || !ok {
		return nil, err
	}
	var rows []wikiPathRow
	err = env.DB.Table("wiki_pages").
		Select("id, content, summary").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 wiki_pages 失败：%w", err)
	}
	return rows, nil
}

func loadWikiRevisions(env *Env, ids []string) ([]contentPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ok, err := tableReady(env, "wiki_page_revisions", "id", "content", "knowledge_base_id")
	if err != nil || !ok {
		return nil, err
	}
	var rows []contentPathRow
	err = env.DB.Table("wiki_page_revisions").
		Select("id, content").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 wiki_page_revisions 失败：%w", err)
	}
	return rows, nil
}

func loadKBConfigPaths(env *Env, ids []string) ([]kbConfigPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ok, err := tableReady(env, "knowledge_bases", "id", "wiki_config", "extract_config")
	if err != nil || !ok {
		return nil, err
	}
	var rows []kbConfigPathRow
	err = env.DB.Table("knowledge_bases").
		Select("id, wiki_config, extract_config").
		Where("tenant_id = ? AND id IN ?", env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 KB 配置失败：%w", err)
	}
	return rows, nil
}

func loadSourceAgents(env *Env) ([]agentRow, error) {
	hasBuiltin, err := tableHasColumn(env, "custom_agents", "is_builtin")
	if err != nil {
		return nil, err
	}
	hasDeleted, err := tableHasColumn(env, "custom_agents", "deleted_at")
	if err != nil {
		return nil, err
	}
	hasName, err := tableHasColumn(env, "custom_agents", "name")
	if err != nil {
		return nil, err
	}
	hasConfig, err := tableHasColumn(env, "custom_agents", "config")
	if err != nil {
		return nil, err
	}
	builtinExpr, deletedExpr, nameExpr, configExpr := "0", "0", "''", "'{}'"
	if hasBuiltin {
		builtinExpr = "is_builtin"
	}
	if hasDeleted {
		deletedExpr = "(deleted_at IS NOT NULL)"
	}
	if hasName {
		nameExpr = "name"
	}
	if hasConfig {
		configExpr = "config"
	}
	var rows []agentRow
	err = env.DB.Table("custom_agents").
		Select("id, "+nameExpr+" AS name, "+configExpr+" AS config, "+
			builtinExpr+" AS is_builtin, "+deletedExpr+" AS deleted").
		Where("tenant_id = ?", env.SourceSpaceTenantID).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 custom_agents 失败：%w", err)
	}
	return rows, nil
}

func countAgentShares(env *Env, agentIDs []string) (int64, error) {
	return countAgentSharesBySource(env, agentIDs, 0)
}

func countAgentSharesBySource(env *Env, agentIDs []string, sourceTenant uint64) (int64, error) {
	if len(agentIDs) == 0 {
		return 0, nil
	}
	exists, err := tableExists(env, "agent_shares")
	if err != nil || !exists {
		return 0, err
	}
	query := env.DB.Table("agent_shares").Where("agent_id IN ?", agentIDs)
	if sourceTenant != 0 {
		query = query.Where("source_tenant_id = ?", sourceTenant)
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 agent_shares 失败：%w", err)
	}
	return n, nil
}

func loadSkillsForConfigs(env *Env, configIDs []string) ([]skillRow, error) {
	if len(configIDs) == 0 {
		return nil, nil
	}
	exists, err := tableExists(env, "tenant_skills")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	var rows []skillRow
	err = env.DB.Table("tenant_skills").
		Select("id, sandbox_config_id, name, tenant_id, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ? AND sandbox_config_id IN ?", env.SourceSpaceTenantID, configIDs).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 tenant_skills 失败：%w", err)
	}
	return rows, nil
}

// agentDependencies 汇总 agent config 里的 KB/模型/MCP/skill/sandbox 引用。
type agentDependencies struct {
	KBIDs       []string
	ModelIDs    []string
	MCPIDs      []string
	SandboxIDs  []string
	SkillNames  []string
	invalidJSON int64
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
// 空值保留（走 RETRIEVE_DRIVER 的 env store）；找不到等价实例时返回错误。
func remapVectorStore(env *Env, kb kbRow) (newID string, note string, err error) {
	if kb.VectorStore == nil || strings.TrimSpace(*kb.VectorStore) == "" {
		return "", "env store（无 DB 绑定）", nil
	}
	sourceID := strings.TrimSpace(*kb.VectorStore)
	var source types.VectorStore
	if err := env.DB.Table("vector_stores").Where("id = ?", sourceID).Take(&source).Error; err != nil {
		return "", "", fmt.Errorf("KB %s 的 vector_store_id %s 不存在", kb.ID, sourceID)
	}
	var candidates []types.VectorStore
	if err := env.DB.Table("vector_stores").
		Where("tenant_id = ? AND engine_type = ? AND deleted_at IS NULL",
			env.TargetTenantID, source.EngineType).
		Order("id").Find(&candidates).Error; err != nil {
		return "", "", fmt.Errorf("读取目标空间 vector_stores 失败：%w", err)
	}
	for _, candidate := range candidates {
		if candidate.Name == source.Name {
			return candidate.ID, "按同名映射到 10024", nil
		}
	}
	if len(candidates) == 1 {
		return candidates[0].ID, "按唯一同引擎实例映射到 10024", nil
	}
	return "", "", fmt.Errorf(
		"KB %s 绑定 vector_store_id=%s（引擎 %s），10024 没有同名或唯一等价实例，拒绝静默改指向",
		kb.ID, sourceID, source.EngineType)
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

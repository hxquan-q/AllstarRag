package singletenant

import (
	"fmt"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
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
	Path    string `gorm:"column:file_path"`
	Source  string `gorm:"column:source"`
	Deleted bool   `gorm:"column:deleted"`
}

type resourcePathRow struct {
	ID      string `gorm:"column:id"`
	Path    string `gorm:"column:physical_path"`
	Size    int64  `gorm:"column:size"`
	Deleted bool   `gorm:"column:deleted"`
}

type chunkPathRow struct {
	ID          string `gorm:"column:id"`
	KnowledgeID string `gorm:"column:knowledge_id"`
	Content     string `gorm:"column:content"`
	ImageInfo   string `gorm:"column:image_info"`
	Deleted     bool   `gorm:"column:deleted"`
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

// countKBScopedSourceResidual 统计迁移后仍留在源空间的 KB 子表行。
// 与迁移前计数不同：这里不能再用「源空间活动 knowledge」子查询（提交后父行
// 已改归属，会恒为空），而是排除软删父行后统计源 tenant 的实际残留（M-6）。
func countKBScopedSourceResidual(env *Env, table string, ids []string) (int64, error) {
	query := env.DB.Table(table).Where("tenant_id = ?", env.SourceSpaceTenantID)
	if len(ids) > 0 {
		query = query.Where("knowledge_base_id IN ?", ids)
	} else {
		query = query.Where("1 = 0")
	}
	if hasDeleted, err := tableHasColumn(env, table, "deleted_at"); err != nil {
		return 0, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
	}
	if hasKnowledge, err := tableHasColumn(env, table, "knowledge_id"); err != nil {
		return 0, err
	} else if hasKnowledge {
		query = query.Where("knowledge_id NOT IN (?)", env.DB.Table("knowledges").
			Select("id").Where("deleted_at IS NOT NULL"))
	}
	if hasChunk, err := tableHasColumn(env, table, "chunk_id"); err != nil {
		return 0, err
	} else if hasChunk {
		query = query.Where("chunk_id NOT IN (?)", env.DB.Table("chunks").
			Select("id").Where("deleted_at IS NOT NULL"))
	}
	if table == "wiki_page_revisions" {
		query = query.Where("page_id NOT IN (?)", env.DB.Table("wiki_pages").
			Select("id").Where("deleted_at IS NOT NULL"))
	}
	var n int64
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 残留失败：%w", table, err)
	}
	return n, nil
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
		if hasKnowledge, err := tableHasColumn(env, table, "knowledge_id"); err != nil {
			return 0, true, err
		} else if hasKnowledge {
			// 软删 knowledge 名下的子表行不迁、不计数（H1）。
			query = query.Where("knowledge_id IN (?)", activeKnowledgeSubquery(env, ids))
		}
		if hasChunk, err := tableHasColumn(env, table, "chunk_id"); err != nil {
			return 0, true, err
		} else if hasChunk {
			query = query.Where("chunk_id IN (?)", activeChunkSubquery(env, ids))
		}
		if table == "wiki_page_revisions" {
			activePages := env.DB.Table("wiki_pages").Select("id").
				Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
					tenantID, ids)
			query = query.Where("page_id IN (?)", activePages)
		}
	} else {
		query = query.Where("1 = 0")
	}
	if hasDeleted, err := tableHasColumn(env, table, "deleted_at"); err != nil {
		return 0, true, err
	} else if hasDeleted {
		query = query.Where("deleted_at IS NULL")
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
		Select("id, knowledge_base_id, file_path, source, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 knowledges 路径失败：%w", err)
	}
	return rows, nil
}

// activeKnowledgeSubquery 限定「未软删且属于待迁 KB」的 knowledge 行。
// 软删 knowledge 名下的 chunk/chunk_image/revision 不迁，留在 10022 随 T18 删除。
func activeKnowledgeSubquery(env *Env, ids []string) *gorm.DB {
	return env.DB.Table("knowledges").Select("id").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids)
}

// activeChunkSubquery 限定未软删的 chunk 行：软删 chunk 的图片/修订不迁。
func activeChunkSubquery(env *Env, ids []string) *gorm.DB {
	return env.DB.Table("chunks").Select("id").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids)
}

// resourceAttachmentExclusion 只排除「没有任何 knowledge binding」的会话附件/
// 临时文档资源：同时挂 knowledge + message binding 的资源必须随 KB 迁移，
// 否则 T18 删除会话后人力 KB 里的文件会断链（H5）。
func resourceAttachmentExclusion(env *Env) *gorm.DB {
	knowledgeBinding := env.DB.Table("resource_bindings").Select("1").
		Where("resource_bindings.resource_id = resources.id").
		Where("owner_type = ?", types.ResourceOwnerKnowledge)
	return env.DB.Table("resource_bindings").Select("1").
		Where("resource_bindings.resource_id = resources.id").
		Where("owner_type IN ?", []string{
			types.ResourceOwnerMessage, types.ResourceOwnerTemporaryDocument,
		}).
		Where("NOT EXISTS (?)", knowledgeBinding)
}

func loadResourcePaths(env *Env) ([]resourcePathRow, error) {
	var rows []resourcePathRow
	err := env.DB.Table("resources").
		Select("id, physical_path, size, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ? AND deleted_at IS NULL", env.SourceSpaceTenantID).
		Where("NOT EXISTS (?)", resourceAttachmentExclusion(env)).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 resources 路径失败：%w", err)
	}
	return rows, nil
}

func migratableResourceIDs(env *Env) ([]string, error) {
	var ids []string
	err := env.DB.Table("resources").
		Where("tenant_id = ? AND deleted_at IS NULL", env.SourceSpaceTenantID).
		Where("NOT EXISTS (?)", resourceAttachmentExclusion(env)).
		Order("id").Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("读取可迁移资源失败：%w", err)
	}
	return ids, nil
}

// countSharedAttachmentResources 统计「同时挂 message/temporary_document 与
// knowledge binding」的资源数（新规则下它们会迁移；dry-run 用于人工核对）。
func countSharedAttachmentResources(env *Env, ids []string) (int64, error) {
	messageBinding := env.DB.Table("resource_bindings").Select("1").
		Where("resource_bindings.resource_id = resources.id").
		Where("owner_type IN ?", []string{
			types.ResourceOwnerMessage, types.ResourceOwnerTemporaryDocument,
		})
	knowledgeBinding := env.DB.Table("resource_bindings AS k").Select("1").
		Joins("JOIN knowledges kn ON kn.id = k.owner_id").
		Where("k.resource_id = resources.id").
		Where("k.owner_type = ?", types.ResourceOwnerKnowledge).
		Where("kn.tenant_id = ? AND kn.knowledge_base_id IN ? AND kn.deleted_at IS NULL",
			env.SourceSpaceTenantID, ids)
	var n int64
	err := env.DB.Table("resources").
		Where("tenant_id = ? AND deleted_at IS NULL", env.SourceSpaceTenantID).
		Where("EXISTS (?)", messageBinding).
		Where("EXISTS (?)", knowledgeBinding).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计共享附件资源失败：%w", err)
	}
	return n, nil
}

func countResourceBindings(env *Env, tenantID uint64, resourceIDs []string) (int64, error) {
	if len(resourceIDs) == 0 {
		return 0, nil
	}
	var n int64
	err := env.DB.Table("resource_bindings").
		Where("tenant_id = ? AND resource_id IN ?", tenantID, resourceIDs).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 resource_bindings 失败：%w", err)
	}
	return n, nil
}

// countMigratableResources 只统计会迁入 10024 的活动资源；没有任何 knowledge
// binding 的会话附件/临时文档随 10022 会话留给 T18。
func countMigratableResources(env *Env) (int64, error) {
	var n int64
	err := env.DB.Table("resources").
		Where("tenant_id = ? AND deleted_at IS NULL", env.SourceSpaceTenantID).
		Where("NOT EXISTS (?)", resourceAttachmentExclusion(env)).Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计可迁移资源失败：%w", err)
	}
	return n, nil
}

func loadChunkPaths(env *Env, ids []string) ([]chunkPathRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []chunkPathRow
	err := env.DB.Table("chunks").
		Select("id, knowledge_id, content, image_info, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids).
		Where("knowledge_id IN (?)", activeKnowledgeSubquery(env, ids)).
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
		Where("knowledge_id IN (?)", activeKnowledgeSubquery(env, ids)).
		Where("chunk_id IN (?)", activeChunkSubquery(env, ids)).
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
		Where("knowledge_id IN (?)", activeKnowledgeSubquery(env, ids)).
		Where("chunk_id IN (?)", activeChunkSubquery(env, ids)).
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
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids).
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
	ok, err := tableReady(env, "wiki_page_revisions", "id", "content", "knowledge_base_id", "page_id")
	if err != nil || !ok {
		return nil, err
	}
	activePages := env.DB.Table("wiki_pages").Select("id").
		Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL",
			env.SourceSpaceTenantID, ids)
	var rows []contentPathRow
	err = env.DB.Table("wiki_page_revisions").
		Select("id, content").
		Where("tenant_id = ? AND knowledge_base_id IN ?", env.SourceSpaceTenantID, ids).
		Where("page_id IN (?)", activePages).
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
	var rows []agentRow
	err := env.DB.Table("custom_agents").
		Select("id, name, config, is_builtin, (deleted_at IS NOT NULL) AS deleted").
		Where("tenant_id = ?", env.SourceSpaceTenantID).
		Order("id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取 custom_agents 失败：%w", err)
	}
	return rows, nil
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

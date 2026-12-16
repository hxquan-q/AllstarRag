package singletenant

import (
	"fmt"

	"gorm.io/gorm"
)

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

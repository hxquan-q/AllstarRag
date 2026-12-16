package singletenant

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// resourceLocationHash 与 internal/application/service.resourceLocationHash
// 使用同一算法（sha256 → 64 位十六进制），保证 location_hash 可重算。
func resourceLocationHash(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}

// embeddingCountForKBs 只统计活动 knowledge 的 embeddings：软删 knowledge 名下
// 的向量随 T18 删除，不能进入 T16 基线/对账（M-2）。
func embeddingCountForKBs(env *Env, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	exists, err := tableExists(env, "embeddings")
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var n int64
	err = env.DB.Table("embeddings AS e").
		Joins("JOIN knowledges AS k ON k.id = e.knowledge_id AND k.deleted_at IS NULL").
		Where("e.knowledge_base_id IN ?", ids).Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计 embeddings 失败：%w", err)
	}
	return n, nil
}

// tableReady 报告表存在且所需列齐全；用于 schema 较老的环境跳过可选路径表。
func tableReady(env *Env, table string, columns ...string) (bool, error) {
	exists, err := tableExists(env, table)
	if err != nil || !exists {
		return false, err
	}
	for _, column := range columns {
		ok, err := tableHasColumn(env, table, column)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func countSoftDeleted(env *Env, table, where string, args ...any) (int64, error) {
	var n int64
	query := env.DB.Table(table).Where("tenant_id = ? AND deleted_at IS NOT NULL",
		env.SourceSpaceTenantID)
	if where != "" {
		query = query.Where(where, args...)
	}
	if err := query.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 %s 软删行失败：%w", table, err)
	}
	return n, nil
}

func countTableDeleted(env *Env, table string) (int64, bool, error) {
	exists, err := tableExists(env, table)
	if err != nil || !exists {
		return 0, false, err
	}
	n, err := countSoftDeleted(env, table, "")
	return n, true, err
}

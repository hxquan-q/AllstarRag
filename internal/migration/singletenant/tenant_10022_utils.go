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

// kbNameHashKey 把 KB 名映射成 metadata 里的稳定计数字段，避免在步骤表
// 存字符串 ID；verify 用它确认目标空间存在同名 KB。
func kbNameHashKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "kb_" + hex.EncodeToString(sum[:])[:12]
}

func countEmbeddings(env *Env, query string, args ...any) (int64, error) {
	exists, err := tableExists(env, "embeddings")
	if err != nil || !exists {
		return 0, err
	}
	var n int64
	db := env.DB.Table("embeddings")
	if query != "" {
		db = db.Where(query, args...)
	}
	if err := db.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("统计 embeddings 失败：%w", err)
	}
	return n, nil
}

func embeddingCountForKBs(env *Env, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	return countEmbeddings(env, "knowledge_base_id IN ?", ids)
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

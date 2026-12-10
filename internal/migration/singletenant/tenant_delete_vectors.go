package singletenant

import (
	"context"
	"fmt"

	"github.com/qdrant/go-client/qdrant"
)

// loadTargetKnowledgeBaseIDs 在删除前收集目标空间全部 KB ID（含软删），
// 供 Qdrant 按 ID 列表删点；禁止使用「不属于保护 KB」的宽过滤。
func loadTargetKnowledgeBaseIDs(env *Env, tenantID uint64) ([]string, error) {
	exists, err := tableExists(env, "knowledge_bases")
	if err != nil || !exists {
		return nil, err
	}
	var ids []string
	if err := env.DB.Table("knowledge_bases").Unscoped().
		Where("tenant_id = ?", tenantID).Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("读取空间 %d 的 KB ID 失败：%w", tenantID, err)
	}
	return ids, nil
}

// purgeTargetVectors 只按删除前收集的 KB ID 列表删除 Qdrant 点；PG 向量
// 随 knowledges 行删除，不需要额外动作。
func purgeTargetVectors(
	ctx context.Context, env *Env, kbIDs []string,
) (map[string]int64, error) {
	counts := map[string]int64{}
	if len(kbIDs) == 0 || !retrieveDrivers()["qdrant"] {
		return counts, nil
	}
	client, store, err := newQdrantClientFromEnv()
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	collections, err := client.ListCollections(ctx)
	if err != nil {
		return nil, fmt.Errorf("列出 Qdrant collection 失败：%w", err)
	}
	matched := matchQdrantCollections(qdrantCollectionPrefix(store), collections)
	counts["qdrant_collections"] = int64(len(matched))
	filter := qdrantKBsFilter(kbIDs)
	for _, name := range matched {
		before, err := countQdrantWithFilter(ctx, client, name, filter)
		if err != nil {
			return nil, err
		}
		wait := true
		if _, err := client.Delete(ctx, &qdrant.DeletePoints{
			CollectionName: name,
			Wait:           &wait,
			Points:         qdrant.NewPointsSelectorFilter(filter),
		}); err != nil {
			return nil, fmt.Errorf("删除 collection %s 的向量失败：%w", name, err)
		}
		after, err := countQdrantWithFilter(ctx, client, name, filter)
		if err != nil {
			return nil, err
		}
		counts["qdrant_vectors_before"] += before
		counts["qdrant_vectors_deleted"] += before - after
		counts["qdrant_residual"] += after
		if after > 0 {
			return nil, fmt.Errorf("collection %s 删除后仍有 %d 个目标 KB 向量残留", name, after)
		}
	}
	return counts, nil
}

// qdrantKBsFilter 只匹配给定的 KB ID 列表，不包含保护空间宽过滤。
func qdrantKBsFilter(kbIDs []string) *qdrant.Filter {
	return &qdrant.Filter{
		Must: []*qdrant.Condition{qdrant.NewMatchKeywords("knowledge_base_id", kbIDs...)},
	}
}

func countQdrantWithFilter(
	ctx context.Context, client *qdrant.Client, collection string, filter *qdrant.Filter,
) (int64, error) {
	exact := true
	count, err := client.Count(ctx, &qdrant.CountPoints{
		CollectionName: collection,
		Filter:         filter,
		Exact:          &exact,
	})
	if err != nil {
		return 0, fmt.Errorf("统计 collection %s 向量失败：%w", collection, err)
	}
	return int64(count), nil
}

package singletenant

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/qdrant/go-client/qdrant"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	defaultQdrantCollection = "weknora_embeddings"
	qdrantSampleLimit       = 5
	// qdrantMaxCollections 是每批检查的 collection 数；超过会继续下一批，不截断。
	qdrantMaxCollections = 20
)

// checkVectors 按 RETRIEVE_DRIVER 做向量检查：postgres 抽样查库，
// qdrant 用现有客户端按 collection 统计非保留 KB 的残留。
func checkVectors(ctx context.Context, env *Env, report *preflightReport) {
	drivers := retrieveDrivers()
	if drivers["postgres"] {
		checkPostgresVectors(env, report)
	}
	if drivers["qdrant"] {
		checkQdrantVectors(ctx, env, report)
	}
	if !drivers["postgres"] && !drivers["qdrant"] {
		report.add("向量抽样", checkWarn, "RETRIEVE_DRIVER 未包含 postgres/qdrant，跳过")
	}
}

func checkPostgresVectors(env *Env, report *preflightReport) {
	if !env.DB.Migrator().HasTable("embeddings") {
		report.add("向量抽样", checkWarn, "embeddings 表不存在（skip_embedding 可能为 true）")
		return
	}
	total, err := countTable(env.DB, "embeddings")
	if err != nil {
		report.add("向量抽样", checkFail, err.Error())
		return
	}
	report.count("embeddings_total", total)
	var rows []embeddingSample
	err = env.DB.Table("embeddings").
		Select("source_id, knowledge_id, knowledge_base_id, dimension").
		Order("id").Limit(qdrantSampleLimit).Scan(&rows).Error
	if err != nil {
		report.add("向量抽样", checkFail, fmt.Sprintf("抽样查询失败：%v", err))
		return
	}
	report.add("向量抽样", checkPass,
		fmt.Sprintf("抽样 %d 条，dimension 示例 %s", len(rows), dimensions(rows)))
}

// embeddingSample 是 embeddings 抽样行的最小字段集，不读取正文。
type embeddingSample struct {
	SourceID        string `gorm:"column:source_id"`
	KnowledgeID     string `gorm:"column:knowledge_id"`
	KnowledgeBaseID string `gorm:"column:knowledge_base_id"`
	Dimension       int    `gorm:"column:dimension"`
}

func dimensions(rows []embeddingSample) []string {
	seen := map[int]bool{}
	var out []string
	for _, row := range rows {
		if !seen[row.Dimension] {
			seen[row.Dimension] = true
			out = append(out, strconv.Itoa(row.Dimension))
		}
	}
	sort.Strings(out)
	return out
}

func checkQdrantVectors(ctx context.Context, env *Env, report *preflightReport) {
	client, store, err := newQdrantClientFromEnv()
	if err != nil {
		report.add("Qdrant 残留", checkFail, err.Error())
		return
	}
	defer func() { _ = client.Close() }()
	collections, err := client.ListCollections(ctx)
	if err != nil {
		report.add("Qdrant 残留", checkFail, fmt.Sprintf("列出 collection 失败：%v", err))
		return
	}
	prefix := qdrantCollectionPrefix(store)
	matched := matchQdrantCollections(prefix, collections)
	report.count("qdrant_collections", int64(len(matched)))
	if len(matched) == 0 {
		report.add("Qdrant 残留", checkWarn,
			fmt.Sprintf("没有匹配 %s_<dimension> 的 collection", prefix))
		return
	}
	kbIDs, err := protectedKnowledgeBaseIDs(env)
	if err != nil {
		report.add("Qdrant 残留", checkFail, err.Error())
		return
	}
	filter := residualQdrantFilter(kbIDs)
	totalResidual := int64(0)
	for start := 0; start < len(matched); start += qdrantMaxCollections {
		end := start + qdrantMaxCollections
		if end > len(matched) {
			end = len(matched)
		}
		for _, name := range matched[start:end] {
			residual, err := countQdrantResidual(ctx, client, name, filter)
			if err != nil {
				report.add("Qdrant 残留 "+name, checkFail, err.Error())
				continue
			}
			totalResidual += residual
			status := checkPass
			if residual > 0 {
				status = checkFail
			}
			report.add("Qdrant 残留 "+name, status, fmt.Sprintf("%d 个非保留 KB 向量", residual))
		}
	}
	report.count("qdrant_residual", totalResidual)
}

// protectedKnowledgeBaseIDs 返回保留空间下的 KB id；非保留 KB 的向量视为残留。
func protectedKnowledgeBaseIDs(env *Env) ([]string, error) {
	var ids []string
	err := env.DB.Table("knowledge_bases").
		Where("tenant_id IN ?", ProtectedTenantIDs).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("读取保留空间 KB 失败：%w", err)
	}
	return ids, nil
}

func residualQdrantFilter(kbIDs []string) *qdrant.Filter {
	if len(kbIDs) == 0 {
		return nil
	}
	return &qdrant.Filter{
		MustNot: []*qdrant.Condition{qdrant.NewMatchKeywords("knowledge_base_id", kbIDs...)},
	}
}

func countQdrantResidual(
	ctx context.Context, client *qdrant.Client, collection string, filter *qdrant.Filter,
) (int64, error) {
	exact := true
	count, err := client.Count(ctx, &qdrant.CountPoints{
		CollectionName: collection,
		Filter:         filter,
		Exact:          &exact,
	})
	if err != nil {
		return 0, fmt.Errorf("统计 collection %s 失败：%w", collection, err)
	}
	return int64(count), nil
}

func newQdrantClientFromEnv() (*qdrant.Client, *types.VectorStore, error) {
	stores := types.BuildEnvVectorStores(os.Getenv("RETRIEVE_DRIVER"), os.Getenv)
	for index := range stores {
		if stores[index].EngineType != types.QdrantRetrieverEngineType {
			continue
		}
		cfg := stores[index].ConnectionConfig
		client, err := qdrant.NewClient(&qdrant.Config{
			Host:   cfg.Host,
			Port:   cfg.Port,
			APIKey: cfg.APIKey,
			UseTLS: cfg.UseTLS,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("创建 Qdrant 客户端失败：%w", err)
		}
		return client, &stores[index], nil
	}
	return nil, nil, fmt.Errorf("RETRIEVE_DRIVER 含 qdrant，但环境变量里没有可用的 Qdrant 配置")
}

func qdrantCollectionPrefix(store *types.VectorStore) string {
	if store != nil && store.IndexConfig.CollectionPrefix != "" {
		return store.IndexConfig.CollectionPrefix
	}
	if prefix := strings.TrimSpace(os.Getenv("QDRANT_COLLECTION")); prefix != "" {
		return prefix
	}
	return defaultQdrantCollection
}

func matchQdrantCollections(prefix string, collections []string) []string {
	var matched []string
	for _, name := range collections {
		suffix, ok := strings.CutPrefix(name, prefix+"_")
		if !ok || suffix == "" {
			continue
		}
		if _, err := strconv.Atoi(suffix); err != nil {
			continue
		}
		matched = append(matched, name)
	}
	sort.Strings(matched)
	return matched
}

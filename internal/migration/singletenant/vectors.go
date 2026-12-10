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
	qdrantMaxCollections    = 20
)

type qdrantSample struct {
	SampledPoints          int64
	DistinctKnowledgeBases int64
	MissingKnowledgeBase   int64
	MissingPayload         int64
}

// checkVectors 按 RETRIEVE_DRIVER 做向量抽样：postgres 直接查库，qdrant 用现有客户端。
func checkVectors(ctx context.Context, env *Env, report *preflightReport) {
	drivers := retrieveDrivers()
	if drivers["postgres"] {
		checkPostgresVectors(env, report)
	}
	if drivers["qdrant"] {
		checkQdrantVectors(ctx, report)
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
	residual, err := residualEmbeddings(env)
	if err != nil {
		report.add("向量残留", checkFail, err.Error())
		return
	}
	report.count("embeddings_residual", residual)
	status := checkPass
	if residual > 0 {
		status = checkFail
	}
	report.add("向量残留", status,
		fmt.Sprintf("embeddings=%d（按未保留空间的 knowledge_id 统计）", residual))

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

func residualEmbeddings(env *Env) (int64, error) {
	var n int64
	err := env.DB.Table("embeddings").
		Where("knowledge_id IN (?)", env.DB.Table("knowledges").Select("id").
			Where("tenant_id NOT IN ?", ProtectedTenantIDs)).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("统计向量残留失败：%w", err)
	}
	return n, nil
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

func checkQdrantVectors(ctx context.Context, report *preflightReport) {
	client, store, err := newQdrantClientFromEnv()
	if err != nil {
		report.add("Qdrant 抽样", checkFail, err.Error())
		return
	}
	defer func() { _ = client.Close() }()
	collections, err := client.ListCollections(ctx)
	if err != nil {
		report.add("Qdrant 抽样", checkFail, fmt.Sprintf("列出 collection 失败：%v", err))
		return
	}
	prefix := qdrantCollectionPrefix(store)
	matched := matchQdrantCollections(prefix, collections)
	report.count("qdrant_collections", int64(len(matched)))
	if len(matched) == 0 {
		report.add("Qdrant 抽样", checkWarn,
			fmt.Sprintf("没有匹配 %s_<dimension> 的 collection", prefix))
		return
	}
	report.add("Qdrant 抽样", checkPass,
		fmt.Sprintf("%d 个 collection：%s", len(matched), strings.Join(matched, ", ")))
	for index, name := range matched {
		if index >= qdrantMaxCollections {
			break
		}
		sample, err := sampleQdrantCollectionWithClient(ctx, client, name, qdrantSampleLimit)
		if err != nil {
			report.add("Qdrant 抽样 "+name, checkFail, err.Error())
			continue
		}
		report.add("Qdrant 抽样 "+name, checkPass, fmt.Sprintf(
			"抽样 %d 点，KB %d 个，缺 knowledge_base_id %d 点",
			sample.SampledPoints, sample.DistinctKnowledgeBases, sample.MissingKnowledgeBase))
	}
}

// sampleQdrantCollection 供 snapshot-check 单独使用：连库后抽样指定 collection。
func sampleQdrantCollection(ctx context.Context, collection string, limit uint32) (qdrantSample, error) {
	client, _, err := newQdrantClientFromEnv()
	if err != nil {
		return qdrantSample{}, err
	}
	defer func() { _ = client.Close() }()
	return sampleQdrantCollectionWithClient(ctx, client, collection, limit)
}

func sampleQdrantCollectionWithClient(
	ctx context.Context, client *qdrant.Client, collection string, limit uint32,
) (qdrantSample, error) {
	points, err := client.Scroll(ctx, &qdrant.ScrollPoints{
		CollectionName: collection,
		Limit:          &limit,
		WithPayload:    qdrant.NewWithPayload(true),
	})
	if err != nil {
		return qdrantSample{}, fmt.Errorf("读取 collection %s 失败：%w", collection, err)
	}
	sample := qdrantSample{SampledPoints: int64(len(points))}
	bases := map[string]bool{}
	for _, point := range points {
		if len(point.Payload) == 0 {
			sample.MissingPayload++
			continue
		}
		value, ok := point.Payload["knowledge_base_id"]
		if !ok || value == nil || value.GetStringValue() == "" {
			sample.MissingKnowledgeBase++
			continue
		}
		bases[value.GetStringValue()] = true
	}
	sample.DistinctKnowledgeBases = int64(len(bases))
	return sample, nil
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

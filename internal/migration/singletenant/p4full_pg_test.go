package singletenant

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const p4FullDSNEnv = "WEKNORA_P4_FULL_DSN"

func requireP4FullDSN(t *testing.T) string {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv(p4FullDSNEnv))
	if dsn == "" {
		t.Skip("未设置 WEKNORA_P4_FULL_DSN；跳过 P4 gated PG 用例")
	}
	lower := strings.ToLower(dsn)
	require.NotContains(t, lower, "weknora_p4_rehearsal", "禁止直接复用演练库；必须从快照恢复到独立临时库")
	require.Contains(t, lower, "weknora_p4_full", "临时库名必须带 weknora_p4_full 前缀")
	return dsn
}

// H2 gated：其他空间 embeddings 被 T18 删除后，T16 向量对账只比迁移 KB，
// 不因全库总数下降 FAIL。
func TestP4H2EmbeddingsOtherSpacesPG(t *testing.T) {
	dsn := requireP4FullDSN(t)
	db, dialect, err := openPostgresDSN(dsn)
	require.NoError(t, err)
	require.Equal(t, DialectPostgres, dialect)
	env := &Env{
		DB: db, Dialect: dialect, TargetTenantID: ProtectedTenantIDMain,
		SourceModelTenantID: DefaultSourceModelTenantID, SourceSpaceTenantID: DefaultSourceSpaceTenantID,
	}
	var kbID string
	require.NoError(t, db.Raw(
		"SELECT id FROM knowledge_bases WHERE tenant_id = ? AND deleted_at IS NULL LIMIT 1",
		DefaultSourceSpaceTenantID).Scan(&kbID).Error)
	require.NotEmpty(t, kbID, "恢复库必须有 10022 KB")

	expected, err := embeddingCountForKBs(env, []string{kbID})
	require.NoError(t, err)
	require.Positive(t, expected, "恢复库迁移 KB 应有 embeddings")
	// 造一条其他空间（10001）的 knowledge + embedding，模拟 T18 删除其他空间。
	require.NoError(t, db.Exec(
		"INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, source) "+
			"VALUES ('p4-other-k', 10001, 'p4-other-kb', 'document', 'x', 'manual')").Error)
	require.NoError(t, db.Exec(
		"INSERT INTO embeddings (source_id, source_type, knowledge_id, knowledge_base_id, dimension) "+
			"VALUES ('p4-other-src', 0, 'p4-other-k', 'p4-other-kb', 8)").Error)
	var totalBefore int64
	require.NoError(t, db.Table("embeddings").Count(&totalBefore).Error)

	// 只删 10000/10022/10024 之外的 embeddings，保留 10022 迁移 KB。
	require.NoError(t, db.Exec(
		"DELETE FROM embeddings WHERE knowledge_id IN "+
			"(SELECT id FROM knowledges WHERE tenant_id NOT IN (10000, 10022, 10024))").Error)
	var totalAfter int64
	require.NoError(t, db.Table("embeddings").Count(&totalAfter).Error)
	require.Less(t, totalAfter, totalBefore, "其他空间 embeddings 应已减少全库总数")
	current, err := embeddingCountForKBs(env, []string{kbID})
	require.NoError(t, err)
	require.Equal(t, expected, current, "迁移 KB embeddings 不得被其他空间删除影响")

	report := &preflightReport{}
	require.NoError(t, checkT16Vectors(env, report, map[string]int64{"embeddings_kb": expected}, true, []string{kbID}))
	require.Zero(t, report.failures(), "H2：不得因全库总数下降 FAIL")
	require.Contains(t, report.items[len(report.items)-1].detail, "迁移 KB 向量")
}

// M1 gated：PG 只读会话下 dry-run 零写；不做 MinIO 连接/建桶；不持 advisory lock。
func TestP4M1DryRunZeroWritePG(t *testing.T) {
	dsn := requireP4FullDSN(t)
	db, dialect, err := openPostgresDSN(dsn)
	require.NoError(t, err)
	require.Equal(t, DialectPostgres, dialect)
	// 只读会话：任何误写都会被 PG 拒绝。
	require.NoError(t, db.Exec("SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY").Error)

	env := &Env{
		DB: db, Dialect: dialect, DryRun: true,
		TargetTenantID: ProtectedTenantIDMain, SourceModelTenantID: DefaultSourceModelTenantID,
		SourceSpaceTenantID: DefaultSourceSpaceTenantID,
		T16Baseline:         map[string]int64{"baseline_kb_kbT": 1},
	}
	// 指向不可达 MinIO + 唯一 bucket：若 dry-run 构造存储客户端/建桶会失败或挂起。
	t.Setenv("STORAGE_TYPE", "minio")
	t.Setenv("MINIO_ENDPOINT", "203.0.113.1:9000")
	t.Setenv("MINIO_BUCKET_NAME", "p4-full-never-created")
	t.Setenv("MINIO_ACCESS_KEY_ID", "x")
	t.Setenv("MINIO_SECRET_ACCESS_KEY", "x")
	t.Setenv("RETRIEVE_DRIVER", "postgres")

	var stepsBefore, tenantsBefore int64
	if tableExistsOn(db, StepsTable) {
		require.NoError(t, db.Table(StepsTable).Count(&stepsBefore).Error)
	}
	require.NoError(t, db.Table("tenants").Count(&tenantsBefore).Error)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = RunMigrate10022(ctx, env)
	require.NoError(t, err, "PG 只读会话 dry-run 必须成功且不写库")

	var stepsAfter, tenantsAfter int64
	if tableExistsOn(db, StepsTable) {
		require.NoError(t, db.Table(StepsTable).Count(&stepsAfter).Error)
	}
	require.NoError(t, db.Table("tenants").Count(&tenantsAfter).Error)
	require.Equal(t, stepsBefore, stepsAfter, "dry-run 不得写步骤表")
	require.Equal(t, tenantsBefore, tenantsAfter, "dry-run 不得改业务表")

	var advisory int64
	require.NoError(t, db.Raw(
		"SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory'").Scan(&advisory).Error)
	require.Zero(t, advisory, "dry-run 不得持有 advisory lock")
}

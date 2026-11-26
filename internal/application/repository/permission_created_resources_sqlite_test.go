package repository

// REVIEW-FIX M3：D13「创建者可见」的生产查询路径原先零测试覆盖。
// 这里用 SQLite 真实仓储（真实列与 GORM 软删除语义）验证
// ListKnowledgeBaseIDsByCreator / ListAgentIDsByCreator 的租户、
// 创建者、软删除与临时库过滤。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// creatorListerAgentsTestDDL 只包含 ListAgentIDsByCreator 触及的列，
// 足以验证 tenant_id / created_by / deleted_at 三个过滤维度。
const creatorListerAgentsTestDDL = `
CREATE TABLE IF NOT EXISTS custom_agents (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    tenant_id  INTEGER NOT NULL,
    created_by TEXT,
    deleted_at DATETIME
);
`

func newCreatorTestKB(id string, tenantID uint64, creatorID string, temporary bool) *types.KnowledgeBase {
	return &types.KnowledgeBase{
		ID:               id,
		Name:             "kb-" + id,
		TenantID:         tenantID,
		CreatorID:        creatorID,
		IsTemporary:      temporary,
		EmbeddingModelID: "test-embed",
		SummaryModelID:   "test-summary",
	}
}

func TestCreatorListersRealRepositorySemantics(t *testing.T) {
	db := setupKBTestDB(t)
	require.NoError(t, db.Exec(creatorListerAgentsTestDDL).Error)

	kbRepo := &knowledgeBaseRepository{db: db}
	agentRepo := &customAgentRepository{db: db}
	ctx := context.Background()

	const tenantA = uint64(10024)
	const tenantB = uint64(20001)

	// 知识库：活跃 / 已软删 / 临时库 / 同租户他人 / 他租户同创建者。
	for _, kb := range []*types.KnowledgeBase{
		newCreatorTestKB("kb-active", tenantA, "u-1", false),
		newCreatorTestKB("kb-deleted", tenantA, "u-1", false),
		newCreatorTestKB("kb-temp", tenantA, "u-1", true),
		newCreatorTestKB("kb-other-creator", tenantA, "u-2", false),
		newCreatorTestKB("kb-foreign", tenantB, "u-1", false),
	} {
		require.NoError(t, db.Create(kb).Error)
	}
	require.NoError(t, kbRepo.DeleteKnowledgeBase(ctx, "kb-deleted"))

	ids, err := kbRepo.ListKnowledgeBaseIDsByCreator(ctx, tenantA, "u-1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"kb-active"}, ids,
		"只返回同租户、同创建者、未软删且非临时库的知识库")

	ids, err = kbRepo.ListKnowledgeBaseIDsByCreator(ctx, tenantB, "u-1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"kb-foreign"}, ids, "租户维度必须独立")

	ids, err = kbRepo.ListKnowledgeBaseIDsByCreator(ctx, tenantA, "u-2")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"kb-other-creator"}, ids, "创建者维度必须独立")

	ids, err = kbRepo.ListKnowledgeBaseIDsByCreator(ctx, tenantA, "")
	require.NoError(t, err)
	assert.Empty(t, ids)

	// 自定义 agent：活跃 / 已软删 / 同租户他人 / 他租户同创建者。
	for _, row := range []struct {
		id, creator string
		tenant      uint64
	}{
		{"agent-active", "u-1", tenantA},
		{"agent-deleted", "u-1", tenantA},
		{"agent-other-creator", "u-2", tenantA},
		{"agent-foreign", "u-1", tenantB},
	} {
		require.NoError(t, db.Exec(
			`INSERT INTO custom_agents (id, name, tenant_id, created_by) VALUES (?, ?, ?, ?)`,
			row.id, row.id, row.tenant, row.creator).Error)
	}
	require.NoError(t, agentRepo.DeleteAgent(ctx, "agent-deleted", tenantA))

	agentIDs, err := agentRepo.ListAgentIDsByCreator(ctx, tenantA, "u-1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"agent-active"}, agentIDs,
		"只返回同租户、同创建者、未软删的自定义 agent")

	agentIDs, err = agentRepo.ListAgentIDsByCreator(ctx, tenantB, "u-1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"agent-foreign"}, agentIDs)

	agentIDs, err = agentRepo.ListAgentIDsByCreator(ctx, tenantA, "")
	require.NoError(t, err)
	assert.Empty(t, agentIDs)
}

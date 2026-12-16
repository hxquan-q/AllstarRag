package repository

// REVIEW-FIX 第二轮 M3/M4：个人例外表在真实 SQLite DDL 下以
// (tenant_id, user_id, resource_type, resource_id) 为主键；ReplaceUserGrants
// 是「先清后设」而不是 DoNothing；存在性查询严格按租户与活动状态过滤。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPermissionGroupAdminRepositoryUserGrantsPrimaryKeyIsTenantScoped 覆盖 M3：
// 同一用户同一资源给两个租户分别授权时互不冲突，且各自可读回。
func TestPermissionGroupAdminRepositoryUserGrantsPrimaryKeyIsTenantScoped(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()
	grants := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-1"},
	}

	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u-shared", grants))
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10022, "u-shared", grants),
		"跨租户同主键不得被唯一约束吞掉")
	assert.EqualValues(t, 2, countAdminRows(t, db, &types.PermissionUserGrant{},
		"user_id = ?", "u-shared"))

	own, err := repo.ListUserGrants(ctx, 10024, "u-shared")
	require.NoError(t, err)
	assert.Equal(t, grants, own)

	// 删除一个租户的授权不得影响另一个租户。
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u-shared", nil))
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionUserGrant{},
		"user_id = ?", "u-shared"))
	other, err := repo.ListUserGrants(ctx, 10022, "u-shared")
	require.NoError(t, err)
	assert.Equal(t, grants, other, "另一租户的个人例外必须保留")
}

// TestPermissionGroupAdminRepositoryReplaceUserGrantsOverwrites 覆盖 M3：
// 覆盖写入必须真实生效（不是 ON CONFLICT DO NOTHING），返回库内当前集合。
func TestPermissionGroupAdminRepositoryReplaceUserGrantsOverwrites(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	first := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-old"},
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-old"},
	}
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", first))

	second := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-new"},
	}
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", second))
	got, err := repo.ListUserGrants(ctx, 10024, "u1")
	require.NoError(t, err)
	assert.Equal(t, second, got, "第二次覆盖必须替换旧授权")
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionUserGrant{},
		"tenant_id = ? AND user_id = ?", 10024, "u1"))

	// 重复写同一集合仍幂等。
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", second))
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionUserGrant{},
		"tenant_id = ? AND user_id = ?", 10024, "u1"))
}

// TestPermissionGroupAdminRepositoryExistenceIsTenantAndStatusScoped 覆盖 M4：
// 用户以 tenant_members 活动成员为准（不看 users.tenant_id）；agent/KB 按
// id+tenant_id 过滤，软删行属不存在。
func TestPermissionGroupAdminRepositoryExistenceIsTenantAndStatusScoped(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	require.NoError(t, db.Exec(`
CREATE TABLE IF NOT EXISTS tenant_members (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id VARCHAR(36) NOT NULL,
    tenant_id INTEGER NOT NULL,
    role VARCHAR(20) NOT NULL DEFAULT 'contributor',
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    deleted_at DATETIME
);`).Error)
	require.NoError(t, db.Exec(`
CREATE TABLE IF NOT EXISTS custom_agents (
    id TEXT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    deleted_at DATETIME
);`).Error)
	require.NoError(t, db.Exec(`
CREATE TABLE IF NOT EXISTS knowledge_bases (
    id TEXT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    is_temporary BOOLEAN NOT NULL DEFAULT 0,
    deleted_at DATETIME
);`).Error)

	require.NoError(t, db.Exec(`
INSERT INTO tenant_members (user_id, tenant_id, status, deleted_at) VALUES
  ('u-active', 10024, 'active', NULL),
  ('u-other', 10022, 'active', NULL),
  ('u-suspended', 10024, 'suspended', NULL),
  ('u-deleted', 10024, 'active', '2026-01-01 00:00:00');`).Error)

	users, err := repo.ListExistingUserIDs(ctx, 10024,
		[]string{"u-active", "u-other", "u-suspended", "u-deleted", "u-missing"})
	require.NoError(t, err)
	assert.Equal(t, []string{"u-active"}, users,
		"只认当前租户的活动成员：跨租户、停用、已删、不存在都不算")

	require.NoError(t, db.Exec(`
INSERT INTO custom_agents (id, tenant_id, deleted_at) VALUES
  ('agent-active', 10024, NULL),
  ('agent-other', 10022, NULL),
  ('agent-deleted', 10024, '2026-01-01 00:00:00');
INSERT INTO knowledge_bases (id, tenant_id, is_temporary, deleted_at) VALUES
  ('kb-active', 10024, 0, NULL),
  ('kb-other', 10022, 0, NULL),
  ('kb-deleted', 10024, 0, '2026-01-01 00:00:00'),
  ('kb-temp', 10024, 1, NULL);`).Error)

	agents, err := repo.ListExistingAgentIDs(ctx, 10024,
		[]string{"agent-active", "agent-other", "agent-deleted", "agent-missing"})
	require.NoError(t, err)
	assert.Equal(t, []string{"agent-active"}, agents)

	kbs, err := repo.ListExistingKnowledgeBaseIDs(ctx, 10024,
		[]string{"kb-active", "kb-other", "kb-deleted", "kb-temp", "kb-missing"})
	require.NoError(t, err)
	assert.Equal(t, []string{"kb-active"}, kbs,
		"聊天记录临时库（is_temporary=true）也不得算作可绑定 KB（F6）")

	// 空输入不查库（返回 nil 且无错误）。
	empty, err := repo.ListExistingUserIDs(ctx, 10024, nil)
	require.NoError(t, err)
	assert.Nil(t, empty)
}

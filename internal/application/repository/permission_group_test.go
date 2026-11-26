package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// permissionGroupsTestDDL mirrors migrations/sqlite/000056_single_tenant_permissions.up.sql.
// 用真实 DDL（含部分唯一索引）而不是 AutoMigrate，才能验证 T02 AC-1/AC-2 的
// 「同 department_key 幂等 / 每租户唯一全员组」。
const permissionGroupsTestDDL = `
CREATE TABLE IF NOT EXISTS permission_groups (
    id              TEXT PRIMARY KEY,
    tenant_id       BIGINT NOT NULL,
    name            VARCHAR(255) NOT NULL,
    department_key  VARCHAR(500) NOT NULL DEFAULT '',
    is_all_members  BOOLEAN NOT NULL DEFAULT 0,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_permission_groups_dept
    ON permission_groups (tenant_id, department_key)
    WHERE department_key <> '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_permission_groups_all
    ON permission_groups (tenant_id)
    WHERE is_all_members = 1;
CREATE TABLE IF NOT EXISTS permission_group_members (
    group_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    tenant_id  BIGINT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (group_id, user_id)
);
CREATE TABLE IF NOT EXISTS permission_group_agents (
    group_id  TEXT NOT NULL,
    agent_id  TEXT NOT NULL,
    tenant_id BIGINT NOT NULL,
    PRIMARY KEY (group_id, agent_id)
);
CREATE TABLE IF NOT EXISTS permission_group_knowledge_bases (
    group_id TEXT NOT NULL,
    kb_id    TEXT NOT NULL,
    tenant_id BIGINT NOT NULL,
    PRIMARY KEY (group_id, kb_id)
);
CREATE TABLE IF NOT EXISTS permission_user_grants (
    user_id       TEXT NOT NULL,
    tenant_id     BIGINT NOT NULL,
    resource_type VARCHAR(16) NOT NULL,
    resource_id   TEXT NOT NULL,
    PRIMARY KEY (user_id, resource_type, resource_id)
);
`

func setupPermissionGroupRepoTest(t *testing.T) (interfaces.PermissionGroupRepository, *gorm.DB) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(permissionGroupsTestDDL).Error)
	t.Cleanup(func() {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	})
	return NewPermissionGroupRepository(db), db
}

func countPermissionGroups(t *testing.T, db *gorm.DB, tenantID uint64) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Model(&types.PermissionGroup{}).Where("tenant_id = ?", tenantID).Count(&count).Error)
	return count
}

// TestPermissionGroupRepository_EnsureDepartmentGroupIsIdempotent 覆盖 T02 AC-1：
// 同一 department_key 重复建组只产生一行，重复调用返回已有组；department_key 先 trim。
func TestPermissionGroupRepository_EnsureDepartmentGroupIsIdempotent(t *testing.T) {
	repo, db := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	first, err := repo.EnsureDepartmentGroup(ctx, 10024, "人力部", "人力部")
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.False(t, first.IsAllMembers)
	assert.Equal(t, "人力部", first.DepartmentKey)
	assert.Equal(t, uint64(10024), first.TenantID)

	second, err := repo.EnsureDepartmentGroup(ctx, 10024, "  人力部  ", "人力部")
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID, "同一 department_key 必须返回已有组，不得新建")
	assert.EqualValues(t, 1, countPermissionGroups(t, db, 10024))

	otherTenant, err := repo.EnsureDepartmentGroup(ctx, 10022, "人力部", "人力部")
	require.NoError(t, err)
	require.NotNil(t, otherTenant)
	assert.NotEqual(t, first.ID, otherTenant.ID, "不同租户的相同部门必须是不同的组")
}

// TestPermissionGroupRepository_EnsureDepartmentGroupRejectsEmptyKey 覆盖 T02 AC-2 的
// 边界：空部门不是部门组（空部门员工只属于全员组），必须显式报错而不是写入一行。
func TestPermissionGroupRepository_EnsureDepartmentGroupRejectsEmptyKey(t *testing.T) {
	repo, db := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	_, err := repo.EnsureDepartmentGroup(ctx, 10024, "   ", "空部门")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDepartmentKeyRequired), "空 department_key 必须返回 ErrDepartmentKeyRequired")
	assert.EqualValues(t, 0, countPermissionGroups(t, db, 10024))
}

// TestPermissionGroupRepository_EnsureAllMembersGroupIsUniquePerTenant 覆盖 T02 AC-2：
// 全员组每租户最多一个；重复调用返回同一行；成员行不写入（动态展开）。
func TestPermissionGroupRepository_EnsureAllMembersGroupIsUniquePerTenant(t *testing.T) {
	repo, db := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	first, err := repo.EnsureAllMembersGroup(ctx, 10024, "全员")
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.True(t, first.IsAllMembers)
	assert.Equal(t, "", first.DepartmentKey)

	second, err := repo.EnsureAllMembersGroup(ctx, 10024, "全员")
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.EqualValues(t, 1, countPermissionGroups(t, db, 10024))

	groups, err := repo.ListAllMembersGroups(ctx, 10024)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, first.ID, groups[0].ID)

	otherTenant, err := repo.EnsureAllMembersGroup(ctx, 10022, "全员")
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, otherTenant.ID)

	var memberCount int64
	require.NoError(t, db.Model(&types.PermissionGroupMember{}).Count(&memberCount).Error)
	assert.EqualValues(t, 0, memberCount, "全员组不写成员行（动态展开）")
}

// TestPermissionGroupRepository_MembersAndBindingsRoundTrip 覆盖 T02 AC-3/AC-7：
// 显式成员、KB/agent 绑定读写往返，重复写幂等，解绑生效。
func TestPermissionGroupRepository_MembersAndBindingsRoundTrip(t *testing.T) {
	repo, _ := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	group, err := repo.EnsureDepartmentGroup(ctx, 10024, "研发部", "研发部")
	require.NoError(t, err)

	require.NoError(t, repo.AddMember(ctx, 10024, group.ID, "user-1"))
	require.NoError(t, repo.AddMember(ctx, 10024, group.ID, "user-1"), "重复加成员必须幂等")

	groups, err := repo.ListGroupsByMember(ctx, 10024, "user-1")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, group.ID, groups[0].ID)

	require.NoError(t, repo.BindKnowledgeBase(ctx, 10024, group.ID, "kb-1"))
	require.NoError(t, repo.BindKnowledgeBase(ctx, 10024, group.ID, "kb-1"), "重复绑定 KB 必须幂等")
	require.NoError(t, repo.BindAgent(ctx, 10024, group.ID, "agent-1"))
	require.NoError(t, repo.BindAgent(ctx, 10024, group.ID, "agent-1"), "重复绑定 agent 必须幂等")

	kbIDs, err := repo.ListKnowledgeBaseIDsByGroups(ctx, 10024, []string{group.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"kb-1"}, kbIDs)

	agentIDs, err := repo.ListAgentIDsByGroups(ctx, 10024, []string{group.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"agent-1"}, agentIDs)

	require.NoError(t, repo.UnbindKnowledgeBase(ctx, 10024, group.ID, "kb-1"))
	require.NoError(t, repo.UnbindAgent(ctx, 10024, group.ID, "agent-1"))
	require.NoError(t, repo.RemoveMember(ctx, 10024, group.ID, "user-1"))

	kbIDs, err = repo.ListKnowledgeBaseIDsByGroups(ctx, 10024, []string{group.ID})
	require.NoError(t, err)
	assert.Empty(t, kbIDs)
	agentIDs, err = repo.ListAgentIDsByGroups(ctx, 10024, []string{group.ID})
	require.NoError(t, err)
	assert.Empty(t, agentIDs)
	groups, err = repo.ListGroupsByMember(ctx, 10024, "user-1")
	require.NoError(t, err)
	assert.Empty(t, groups)
}

// TestPermissionGroupRepository_UserGrantAllowOnly 覆盖 T02 AC-5 / M4：
// 个人例外只有 allow（无 effect/deny 列），重复写幂等，非法资源类型被拒绝。
func TestPermissionGroupRepository_UserGrantAllowOnly(t *testing.T) {
	repo, db := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	require.NoError(t, repo.AddUserGrant(ctx, 10024, "user-1", types.PermissionResourceKB, "kb-1"))
	require.NoError(t, repo.AddUserGrant(ctx, 10024, "user-1", types.PermissionResourceKB, "kb-1"))
	require.NoError(t, repo.AddUserGrant(ctx, 10024, "user-2", types.PermissionResourceAgent, "agent-1"))

	kbIDs, err := repo.ListUserGrantIDs(ctx, 10024, "user-1", types.PermissionResourceKB)
	require.NoError(t, err)
	assert.Equal(t, []string{"kb-1"}, kbIDs)

	agentIDs, err := repo.ListUserGrantIDs(ctx, 10024, "user-2", types.PermissionResourceAgent)
	require.NoError(t, err)
	assert.Equal(t, []string{"agent-1"}, agentIDs)

	err = repo.AddUserGrant(ctx, 10024, "user-1", "deny", "kb-2")
	require.Error(t, err, "非法资源类型（如 deny）不得写入个人例外")

	var grantCount int64
	require.NoError(t, db.Model(&types.PermissionUserGrant{}).Count(&grantCount).Error)
	assert.EqualValues(t, 2, grantCount)

	type columnInfo struct {
		Name string
	}
	var columns []columnInfo
	require.NoError(t, db.Raw("PRAGMA table_info(permission_user_grants)").Scan(&columns).Error)
	for _, column := range columns {
		assert.NotEqual(t, "effect", strings.ToLower(column.Name), "个人例外表不得有 effect 列")
		assert.NotEqual(t, "deny", strings.ToLower(column.Name), "个人例外表不得有 deny 列")
	}
}

// TestPermissionGroupRepository_TenantIsolation 覆盖 T02 的租户隔离：
// 跨租户查询不得返回别租户的组、绑定或例外。
func TestPermissionGroupRepository_TenantIsolation(t *testing.T) {
	repo, _ := setupPermissionGroupRepoTest(t)
	ctx := context.Background()

	groupA, err := repo.EnsureDepartmentGroup(ctx, 10024, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, repo.AddMember(ctx, 10024, groupA.ID, "user-1"))
	require.NoError(t, repo.BindKnowledgeBase(ctx, 10024, groupA.ID, "kb-1"))
	require.NoError(t, repo.BindAgent(ctx, 10024, groupA.ID, "agent-1"))
	require.NoError(t, repo.AddUserGrant(ctx, 10024, "user-1", types.PermissionResourceKB, "grant-kb"))

	groups, err := repo.ListGroupsByMember(ctx, 10022, "user-1")
	require.NoError(t, err)
	assert.Empty(t, groups, "其他租户不得看到该成员关系")

	kbIDs, err := repo.ListKnowledgeBaseIDsByGroups(ctx, 10022, []string{groupA.ID})
	require.NoError(t, err)
	assert.Empty(t, kbIDs, "其他租户不得看到该组绑定的 KB")

	agentIDs, err := repo.ListAgentIDsByGroups(ctx, 10022, []string{groupA.ID})
	require.NoError(t, err)
	assert.Empty(t, agentIDs, "其他租户不得看到该组绑定的 agent")

	grantIDs, err := repo.ListUserGrantIDs(ctx, 10022, "user-1", types.PermissionResourceKB)
	require.NoError(t, err)
	assert.Empty(t, grantIDs, "其他租户不得看到个人例外")
}

// TestPermissionGroupRepository_ConcurrentEnsure 是并发唯一性的骨架。
// SQLite 单测无法模拟真实 PostgreSQL 并发事务语义，交由 T06 在真实 schema 验证。
func TestPermissionGroupRepository_ConcurrentEnsure(t *testing.T) {
	t.Skip("并发唯一性依赖 PostgreSQL 部分唯一索引 + 事务重试语义；待 T06 在真实 schema 验证")
}

package repository

// T05 票级测试：管理端仓储在真实 SQLite DDL 下的租户隔离与幂等覆盖。
// 事务内二次校验、先清后设不产生重复行、删除组不误删用户级个人例外。

import (
	"context"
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

func setupAdminPermissionGroupRepoTest(
	t *testing.T,
) (interfaces.PermissionGroupAdminRepository, *gorm.DB) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace("admin_" + t.Name())
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(permissionGroupsTestDDL).Error)
	t.Cleanup(func() {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	})
	return NewPermissionGroupAdminRepository(db), db
}

func countAdminRows(t *testing.T, db *gorm.DB, model any, where string, args ...any) int64 {
	t.Helper()
	var count int64
	query := db.Model(model)
	if where != "" {
		query = query.Where(where, args...)
	}
	require.NoError(t, query.Count(&count).Error)
	return count
}

// TestPermissionGroupAdminRepositoryCrossTenantIsRejectedInTransaction 覆盖
// AC-8.5 的仓储兜底：ID 来自外部，事务内必须再校验 id+tenant。
func TestPermissionGroupAdminRepositoryCrossTenantIsRejectedInTransaction(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	group, err := repo.CreateDepartmentGroup(ctx, 10024, "人力部", "dept-hr")
	require.NoError(t, err)
	require.NoError(t, repo.ReplaceMembers(ctx, 10024, group.ID, []string{"u1"}))
	require.NoError(t, repo.ReplaceAgents(ctx, 10024, group.ID, []string{"agent-a"}))
	require.NoError(t, repo.ReplaceKnowledgeBases(ctx, 10024, group.ID, []string{"kb-a"}))

	// 他租户调用所有写方法都必须失败，不得静默改数据。
	require.ErrorIs(t, repo.RenameGroup(ctx, 10022, group.ID, "被改名"),
		ErrPermissionGroupNotFound)
	require.ErrorIs(t, repo.DeleteGroup(ctx, 10022, group.ID), ErrPermissionGroupNotFound)
	require.ErrorIs(t, repo.ReplaceMembers(ctx, 10022, group.ID, []string{"u-evil"}),
		ErrPermissionGroupNotFound)
	require.ErrorIs(t, repo.ReplaceAgents(ctx, 10022, group.ID, []string{"agent-evil"}),
		ErrPermissionGroupNotFound)
	require.ErrorIs(t, repo.ReplaceKnowledgeBases(ctx, 10022, group.ID, []string{"kb-evil"}),
		ErrPermissionGroupNotFound)

	reloaded, err := repo.GetGroupByID(ctx, group.ID)
	require.NoError(t, err)
	assert.Equal(t, "人力部", reloaded.Name)
	assert.Equal(t, "dept-hr", reloaded.DepartmentKey, "PATCH 之外的字段不得被改")
	assert.False(t, reloaded.IsAllMembers)

	members, err := repo.ListMemberIDs(ctx, 10024, group.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"u1"}, members)
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionGroup{},
		"tenant_id = ? AND id = ?", 10024, group.ID))

	// 带 tenant 的读方法对他租户返回空集，不泄露行。
	leaked, err := repo.ListMemberIDs(ctx, 10022, group.ID)
	require.NoError(t, err)
	assert.Empty(t, leaked)
}

// TestPermissionGroupAdminRepositoryReplaceIsIdempotent 覆盖 AC-8.3：
// 同一集合连续覆盖两次不产生重复行；换成新集合会移除旧项。
func TestPermissionGroupAdminRepositoryReplaceIsIdempotent(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	group, err := repo.CreateDepartmentGroup(ctx, 10024, "部门", "dept-a")
	require.NoError(t, err)

	members := []string{"u1", "u2"}
	require.NoError(t, repo.ReplaceMembers(ctx, 10024, group.ID, members))
	require.NoError(t, repo.ReplaceMembers(ctx, 10024, group.ID, members))
	assert.EqualValues(t, 2, countAdminRows(t, db, &types.PermissionGroupMember{},
		"group_id = ?", group.ID))

	agents := []string{"agent-a", "agent-b"}
	require.NoError(t, repo.ReplaceAgents(ctx, 10024, group.ID, agents))
	require.NoError(t, repo.ReplaceAgents(ctx, 10024, group.ID, agents))
	assert.EqualValues(t, 2, countAdminRows(t, db, &types.PermissionGroupAgent{},
		"group_id = ?", group.ID))

	kbs := []string{"kb-a", "kb-b"}
	require.NoError(t, repo.ReplaceKnowledgeBases(ctx, 10024, group.ID, kbs))
	require.NoError(t, repo.ReplaceKnowledgeBases(ctx, 10024, group.ID, kbs))
	assert.EqualValues(t, 2, countAdminRows(t, db, &types.PermissionGroupKnowledgeBase{},
		"group_id = ?", group.ID))

	grants := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-a"},
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
	}
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", grants))
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", grants))
	assert.EqualValues(t, 2, countAdminRows(t, db, &types.PermissionUserGrant{},
		"tenant_id = ? AND user_id = ?", 10024, "u1"))

	// 新集合生效后旧项消失。
	require.NoError(t, repo.ReplaceMembers(ctx, 10024, group.ID, []string{"u3"}))
	members, err = repo.ListMemberIDs(ctx, 10024, group.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"u3"}, members)
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionGroupMember{},
		"group_id = ?", group.ID))
}

// TestPermissionGroupAdminRepositoryDeleteKeepsUserGrants 覆盖删除语义：
// 删除组清空成员/绑定，但个人例外是用户级数据，不能删。
func TestPermissionGroupAdminRepositoryDeleteKeepsUserGrants(t *testing.T) {
	repo, db := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	group, err := repo.CreateDepartmentGroup(ctx, 10024, "部门", "dept-del")
	require.NoError(t, err)
	require.NoError(t, repo.ReplaceMembers(ctx, 10024, group.ID, []string{"u1"}))
	require.NoError(t, repo.ReplaceAgents(ctx, 10024, group.ID, []string{"agent-a"}))
	require.NoError(t, repo.ReplaceKnowledgeBases(ctx, 10024, group.ID, []string{"kb-a"}))
	require.NoError(t, repo.ReplaceUserGrants(ctx, 10024, "u1", []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-personal"},
	}))

	require.NoError(t, repo.DeleteGroup(ctx, 10024, group.ID))

	assert.EqualValues(t, 0, countAdminRows(t, db, &types.PermissionGroup{}, "id = ?", group.ID))
	assert.EqualValues(t, 0, countAdminRows(t, db, &types.PermissionGroupMember{}, "group_id = ?", group.ID))
	assert.EqualValues(t, 0, countAdminRows(t, db, &types.PermissionGroupAgent{}, "group_id = ?", group.ID))
	assert.EqualValues(t, 0, countAdminRows(t, db, &types.PermissionGroupKnowledgeBase{},
		"group_id = ?", group.ID))
	assert.EqualValues(t, 1, countAdminRows(t, db, &types.PermissionUserGrant{},
		"tenant_id = ? AND user_id = ?", 10024, "u1"))
}

// TestPermissionGroupAdminRepositoryListGroupsScopedByTenant 覆盖列表租户隔离。
func TestPermissionGroupAdminRepositoryListGroupsScopedByTenant(t *testing.T) {
	repo, _ := setupAdminPermissionGroupRepoTest(t)
	ctx := context.Background()

	own, err := repo.CreateDepartmentGroup(ctx, 10024, "本租户", "dept-own")
	require.NoError(t, err)
	foreign, err := repo.CreateDepartmentGroup(ctx, 10022, "他租户", "dept-foreign")
	require.NoError(t, err)
	all, err := repo.CreateAllMembersGroup(ctx, 10024, "全员")
	require.NoError(t, err)

	groups, err := repo.ListGroups(ctx, 10024)
	require.NoError(t, err)
	ids := make([]string, 0, len(groups))
	for _, group := range groups {
		ids = append(ids, group.ID)
	}
	assert.ElementsMatch(t, []string{own.ID, all.ID}, ids)
	assert.NotContains(t, ids, foreign.ID)
}

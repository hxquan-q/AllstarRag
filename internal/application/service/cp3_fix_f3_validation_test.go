package service

// CP3 修复红阶段 F3（N-M1）：批量覆盖只校验「相对现有集合新增」的 ID；
// 移除/撤权不校验存在性；grants 为空时跳过用户存在性校验。
// 基线：ReplaceMembers/ReplaceAgents/ReplaceKnowledgeBases 校验整份新集合，
// ReplaceUserGrants 无条件校验用户与全部 grant 资源。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCP3F3ReplaceUserGrantsEmptySkipsUserExistence(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-gone"] = struct{}{}

	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-gone", nil)
	require.NoError(t, err, "显式清空 grants 时不得因用户不存在被挡住（撤权路径）")
	assert.Empty(t, grants)
	assert.Empty(t, repo.grants[repo.grantKey(adminTestTenantID, "u-gone")])
}

func TestCP3F3ReplaceMembersSkipsHistoricalResidual(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")

	// u-deleted 是历史成员，现已不存在；本次集合保留它并新增 u-new。
	repo.members[group.ID] = toSet([]string{"u-keep", "u-deleted"})
	repo.missingUsers["u-deleted"] = struct{}{}

	detail, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID,
		[]string{"u-keep", "u-deleted", "u-new"})
	require.NoError(t, err, "历史残留成员不得阻塞新增（只校验新增 u-new）")
	assert.ElementsMatch(t, []string{"u-deleted", "u-keep", "u-new"}, detail.MemberIDs)
}

func TestCP3F3ReplaceAgentsSkipsHistoricalResidual(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")

	repo.agents[group.ID] = toSet([]string{"agent-keep", "agent-gone"})
	repo.missingAgents["agent-gone"] = struct{}{}

	detail, err := svc.ReplaceAgents(ctx, adminTestTenantID, group.ID,
		[]string{"agent-keep", "agent-gone", "agent-new"})
	require.NoError(t, err, "历史残留 agent 不得阻塞新增")
	assert.ElementsMatch(t, []string{"agent-gone", "agent-keep", "agent-new"}, detail.AgentIDs)
}

func TestCP3F3ReplaceKnowledgeBasesSkipsHistoricalResidual(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")

	repo.kbs[group.ID] = toSet([]string{"kb-keep", "kb-gone"})
	repo.missingKBs["kb-gone"] = struct{}{}

	detail, err := svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID,
		[]string{"kb-keep", "kb-gone", "kb-new"})
	require.NoError(t, err, "历史残留 KB 不得阻塞新增")
	assert.ElementsMatch(t, []string{"kb-gone", "kb-keep", "kb-new"}, detail.KnowledgeBaseIDs)
}

func TestCP3F3ReplaceUserGrantsSkipsHistoricalGrants(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")

	// 历史 grant 指向已删除资源；本次集合保留它并新增 kb-new。
	repo.grants[repo.grantKey(adminTestTenantID, "u-keep")] = toSet([]string{"kb:kb-gone"})
	repo.missingKBs["kb-gone"] = struct{}{}

	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-keep",
		[]types.PermissionGrantRef{
			{ResourceType: types.PermissionResourceKB, ResourceID: "kb-gone"},
			{ResourceType: types.PermissionResourceKB, ResourceID: "kb-new"},
		})
	require.NoError(t, err, "历史残留 grant 不得阻塞新增 grant")
	assert.ElementsMatch(t, []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-gone"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-new"},
	}, grants)
}

// 防过拦：真正新增但不存在/跨租户的 ID 仍必须 400。
func TestCP3F3StillRejectsNewMissingIDs(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-new-missing"] = struct{}{}
	repo.missingKBs["kb-new-missing"] = struct{}{}

	_, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u-new-missing"})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	_, err = svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID,
		[]string{"kb-new-missing"})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)
}

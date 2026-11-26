package service

// REVIEW-FIX 第二轮 M4/M8：管理端写接口的外部 ID 存在性校验，以及审计依赖
// 不再被静默跳过。存在性由每个 ID 一次 IN 查询完成，不存在/跨租户统一按
// 请求不合法（400）处理；内置 agent 不在库中，按 ACL 口径恒可见，因此跳过查询。

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAdminServiceWithGroup(t *testing.T) (*PermissionGroupAdminService, *adminFakeRepo, *types.PermissionGroup) {
	t.Helper()
	svc, repo, _ := newAdminTestService(t)
	group := repo.seedGroup(adminTestTenantID, "人力部", "dept-hr", false)
	repo.members[group.ID] = toSet([]string{"u-keep"})
	repo.agents[group.ID] = toSet([]string{"agent-keep"})
	repo.kbs[group.ID] = toSet([]string{"kb-keep"})
	return svc, repo, group
}

// TestPermissionGroupAdminReplaceMembersRejectsMissingTenantUser 覆盖 M4：
// 不存在或属于他租户的 user_id 返回 400，且不写库（不清空原成员）。
func TestPermissionGroupAdminReplaceMembersRejectsMissingTenantUser(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-foreign"] = struct{}{}

	_, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u-ok", "u-foreign"})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)
	assert.Equal(t, []string{"u-keep"}, adminSortedKeys(repo.members[group.ID]),
		"校验失败不得先清空原成员")

	detail, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u-ok"})
	require.NoError(t, err)
	assert.Equal(t, []string{"u-ok"}, detail.MemberIDs)
}

// TestPermissionGroupAdminReplaceAgentsValidatesCustomIDsButSkipsBuiltin 覆盖 M4：
// 自定义 agent 必须存在；内置 agent 直接放行且不触发库查询。
func TestPermissionGroupAdminReplaceAgentsValidatesCustomIDsButSkipsBuiltin(t *testing.T) {
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "..", "config")))
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingAgents["agent-missing"] = struct{}{}

	_, err := svc.ReplaceAgents(ctx, adminTestTenantID, group.ID, []string{"agent-missing"})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)
	assert.Equal(t, []string{"agent:agent-missing"}, repo.existenceQueries,
		"自定义 agent 需要一次存在性查询")

	repo.existenceQueries = nil
	detail, err := svc.ReplaceAgents(ctx, adminTestTenantID, group.ID,
		[]string{types.BuiltinQuickAnswerID, "agent-ok"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{types.BuiltinQuickAnswerID, "agent-ok"}, detail.AgentIDs)
	require.Len(t, repo.existenceQueries, 1)
	assert.Equal(t, "agent:agent-ok", repo.existenceQueries[0],
		"内置 agent 不得进入存在性查询")
}

// TestPermissionGroupAdminReplaceKnowledgeBasesRejectsMissingTenantKB 覆盖 M4。
func TestPermissionGroupAdminReplaceKnowledgeBasesRejectsMissingTenantKB(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingKBs["kb-foreign"] = struct{}{}

	_, err := svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID, []string{"kb-foreign"})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)
	assert.Equal(t, []string{"kb-keep"}, adminSortedKeys(repo.kbs[group.ID]))
}

// TestPermissionGroupAdminReplaceUserGrantsValidatesUserAndResources 覆盖 M4：
// 授权对象用户与 grant 资源都必须属于当前租户。
func TestPermissionGroupAdminReplaceUserGrantsValidatesUserAndResources(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")

	repo.missingUsers["u-foreign"] = struct{}{}
	_, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-foreign",
		[]types.PermissionGrantRef{{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"}})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	repo.missingKBs["kb-foreign"] = struct{}{}
	_, err = svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-ok",
		[]types.PermissionGrantRef{{ResourceType: types.PermissionResourceKB, ResourceID: "kb-foreign"}})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-ok",
		[]types.PermissionGrantRef{{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"}})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, "kb-ok", grants[0].ResourceID)
}

// TestPermissionGroupAdminRejectsOverlongIDs 覆盖 M4：与审计表 varchar(64) 对齐，
// 65 字符 ID 在写库前即拒绝（单值 user_id 与集合元素两条路径）。
func TestPermissionGroupAdminRejectsOverlongIDs(t *testing.T) {
	svc, repo, group := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	tooLong := strings.Repeat("a", 65)

	_, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{tooLong})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	_, err = svc.ReplaceUserGrants(ctx, adminTestTenantID, tooLong, nil)
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	assert.Empty(t, repo.existenceQueries, "超长 ID 应在存在性查询前被拒绝")
}

// TestPermissionGroupAdminNilAuditPanicsInsteadOfSilentlySkipping 覆盖 M8：
// 服务层不再容忍 nil 审计依赖，调用会直接 panic（DI 必须提供）。
func TestPermissionGroupAdminNilAuditPanicsInsteadOfSilentlySkipping(t *testing.T) {
	repo := newAdminFakeRepo()
	svc := NewPermissionGroupAdminService(repo, nil)
	ctx := adminTestContext("sysadmin-1")

	require.Panics(t, func() {
		_, _ = svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
			Name: "人力部", DepartmentKey: "dept-hr",
		})
	}, "nil 审计必须显式失败，而不是静默跳过")
}

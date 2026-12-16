package service

// REVIEW-FIX 第二轮 M5：组织共享列表的 IsMine 项必须和普通列表一样走有效集合 ACL。
// 本文件直接测两个过滤函数（ListSharedAgentsInOrganization / ListSharedKnowledgeBasesInOrganization
// 的公共收口），覆盖：未授权项被过滤、管理员全见、解析器缺失 fail-closed。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func shareFilterContext(acl access.KBReadACL, role types.TenantRole) context.Context {
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 7, UserID: "u-viewer", Role: role,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func sharedAgentItem(agentID string, tenantID uint64, isMine bool) *types.OrganizationSharedAgentItem {
	return &types.OrganizationSharedAgentItem{
		SharedAgentInfo: types.SharedAgentInfo{
			Agent: &types.CustomAgent{ID: agentID, TenantID: tenantID},
		},
		IsMine: isMine,
	}
}

func sharedKBItem(kbID string, tenantID uint64, isMine bool) *types.OrganizationSharedKnowledgeBaseItem {
	return &types.OrganizationSharedKnowledgeBaseItem{
		SharedKnowledgeBaseInfo: types.SharedKnowledgeBaseInfo{
			KnowledgeBase: &types.KnowledgeBase{ID: kbID, TenantID: tenantID},
		},
		IsMine: isMine,
	}
}

// TestFilterMineOrganizationAgentsDropsUnauthorized 覆盖 M5：
// viewer 自己的未授权 agent 不出现在组织共享列表；跨租户共享项不受本过滤影响。
func TestFilterMineOrganizationAgentsDropsUnauthorized(t *testing.T) {
	acl := &stubServiceKBACL{effective: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-ok": {}},
	}}
	ctx := shareFilterContext(acl, types.TenantRoleViewer)
	items := []*types.OrganizationSharedAgentItem{
		sharedAgentItem("agent-ok", 7, true),
		sharedAgentItem("agent-secret", 7, true),
		sharedAgentItem("agent-foreign", 8, false),
	}

	filtered, err := filterMineOrganizationAgents(ctx, items)
	require.NoError(t, err)
	require.Len(t, filtered, 2)
	assert.Equal(t, "agent-ok", filtered[0].Agent.ID)
	assert.Equal(t, "agent-foreign", filtered[1].Agent.ID,
		"跨租户共享项由 share 授权表达，不按本租户 ACL 过滤")
}

// TestFilterMineOrganizationAgentsKeepsAllForAdmin 覆盖 M5：管理员 AllowAll 全见。
func TestFilterMineOrganizationAgentsKeepsAllForAdmin(t *testing.T) {
	ctx := shareFilterContext(allowAllServiceTestACL{}, types.TenantRoleAdmin)
	items := []*types.OrganizationSharedAgentItem{
		sharedAgentItem("agent-a", 7, true),
		sharedAgentItem("agent-b", 7, true),
	}

	filtered, err := filterMineOrganizationAgents(ctx, items)
	require.NoError(t, err)
	assert.Len(t, filtered, 2, "AllowAll 时本租户项全部保留")
}

// TestFilterMineOrganizationAgentsFailsClosedWithoutResolver 覆盖 AC-29：
// 解析器缺失时整批失败，绝不回退为原样返回。
func TestFilterMineOrganizationAgentsFailsClosedWithoutResolver(t *testing.T) {
	ctx := shareFilterContext(nil, types.TenantRoleViewer)
	items := []*types.OrganizationSharedAgentItem{sharedAgentItem("agent-a", 7, true)}

	_, err := filterMineOrganizationAgents(ctx, items)
	require.ErrorIs(t, err, access.ErrAgentACLUnavailable)
}

// TestFilterMineOrganizationKnowledgeBasesDropsUnauthorized 覆盖 M5 的 KB 分支。
func TestFilterMineOrganizationKnowledgeBasesDropsUnauthorized(t *testing.T) {
	acl := &stubServiceKBACL{effective: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-ok": {}},
	}}
	ctx := shareFilterContext(acl, types.TenantRoleViewer)
	items := []*types.OrganizationSharedKnowledgeBaseItem{
		sharedKBItem("kb-ok", 7, true),
		sharedKBItem("kb-secret", 7, true),
		sharedKBItem("kb-foreign", 8, false),
	}

	filtered, err := filterMineOrganizationKnowledgeBases(ctx, items)
	require.NoError(t, err)
	require.Len(t, filtered, 2)
	assert.Equal(t, "kb-ok", filtered[0].KnowledgeBase.ID)
	assert.Equal(t, "kb-foreign", filtered[1].KnowledgeBase.ID)
}

// TestFilterMineOrganizationKnowledgeBasesKeepsAllForAdmin 覆盖管理员全见。
func TestFilterMineOrganizationKnowledgeBasesKeepsAllForAdmin(t *testing.T) {
	ctx := shareFilterContext(allowAllServiceTestACL{}, types.TenantRoleAdmin)
	items := []*types.OrganizationSharedKnowledgeBaseItem{
		sharedKBItem("kb-a", 7, true),
		sharedKBItem("kb-b", 7, true),
	}

	filtered, err := filterMineOrganizationKnowledgeBases(ctx, items)
	require.NoError(t, err)
	assert.Len(t, filtered, 2)
}

// TestFilterMineOrganizationKnowledgeBasesFailsClosedWithoutResolver 覆盖 AC-29。
func TestFilterMineOrganizationKnowledgeBasesFailsClosedWithoutResolver(t *testing.T) {
	ctx := shareFilterContext(nil, types.TenantRoleViewer)
	items := []*types.OrganizationSharedKnowledgeBaseItem{sharedKBItem("kb-a", 7, true)}

	_, err := filterMineOrganizationKnowledgeBases(ctx, items)
	require.ErrorIs(t, err, access.ErrKBACLUnavailable)
}

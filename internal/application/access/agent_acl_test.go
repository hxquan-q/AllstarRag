package access

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// 本文件是 T04 红阶段契约（AC-11/12/13/26/29/32，D41/D44）。
// 约定：
//   - agent 读权限复用与 KB 相同的 EffectiveAccess 解析器：
//     WithAgentReadACL(ctx, acl) 与 WithKBReadACL 等价（同一个请求内 holder），
//     避免一次请求解析两次、也避免两套接线漏一处。
//   - 解析器缺失或报错一律 fail-closed（ErrAgentACLUnavailable / 原错误），
//     连 admin/系统管理员与内置 agent 都不放行。
//   - 内置 agent 的「恒可见」只在解析器可用且允许的 EffectiveAccess 上生效。
//   - access 包不得依赖 service，也不得读取 single_tenant 开关。

// loadBuiltinAgentsForTest 填充内置 agent 注册表。生产启动时由 LoadConfig
// 完成；裸测试进程没有这一步，依赖「内置恒可见」的用例必须显式加载。
func loadBuiltinAgentsForTest(t *testing.T) {
	t.Helper()
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "..", "config")))
}

// TestFilterReadableAgentsFailsClosedWithoutResolver 覆盖 AC-29/D41：
// 未注入解析器时一律报错且返回空集，admin/owner/系统管理员也不例外。
func TestFilterReadableAgentsFailsClosedWithoutResolver(t *testing.T) {
	agents := []*types.CustomAgent{
		{ID: "custom-a", TenantID: aclTestTenant},
		{ID: types.BuiltinQuickAnswerID, TenantID: aclTestTenant},
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"viewer", aclViewerContext("viewer-1")},
		{"admin", aclCallerContext("admin-1", types.TenantRoleAdmin)},
		{"system admin", aclSystemAdminContext("sys-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FilterReadableAgents(tc.ctx, agents)
			require.ErrorIs(t, err, ErrAgentACLUnavailable)
			require.Empty(t, got, "解析器缺失时不得返回任何 agent（内置也不放行）")
		})
	}
}

// TestFilterReadableAgentsEmptyInputNeedsNoResolver 保持与 KB 过滤一致：
// 空输入不触碰解析器，直接返回空集。
func TestFilterReadableAgentsEmptyInputNeedsNoResolver(t *testing.T) {
	got, err := FilterReadableAgents(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestFilterReadableAgentsKeepsBuiltinAndAuthorizedOnly 覆盖 AC-11/13：
// 内置 agent 恒可见；自定义 agent 只保留有效集合内、且属于 caller 租户的项；
// 保持输入顺序，跳过 nil。
func TestFilterReadableAgentsKeepsBuiltinAndAuthorizedOnly(t *testing.T) {
	loadBuiltinAgentsForTest(t)
	acl := &stubKBReadACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"custom-allowed": {}},
	}}
	ctx := WithAgentReadACL(aclViewerContext("viewer-1"), acl)
	input := []*types.CustomAgent{
		{ID: types.BuiltinQuickAnswerID, TenantID: aclTestTenant},
		{ID: "custom-allowed", TenantID: aclTestTenant},
		{ID: "custom-denied", TenantID: aclTestTenant},
		{ID: "custom-cross-tenant", TenantID: 8},
		nil,
	}

	got, err := FilterReadableAgents(ctx, input)

	require.NoError(t, err)
	require.Equal(t, []string{types.BuiltinQuickAnswerID, "custom-allowed"}, agentIDs(got))
}

// TestFilterReadableAgentsAllowAllKeepsSameTenant 覆盖 AC-12：
// admin/owner/系统管理员的 AllowAll 仍不得放行跨租户对象。
func TestFilterReadableAgentsAllowAllKeepsSameTenant(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{AllowAll: true}}
	ctx := WithAgentReadACL(aclViewerContext("admin-1"), acl)
	input := []*types.CustomAgent{
		{ID: "custom-a", TenantID: aclTestTenant},
		{ID: "custom-cross-tenant", TenantID: 8},
		nil,
	}

	got, err := FilterReadableAgents(ctx, input)

	require.NoError(t, err)
	require.Equal(t, []string{"custom-a"}, agentIDs(got))
}

// TestFilterReadableAgentsPropagatesResolverError 覆盖 AC-29：
// 解析器报错必须原样上抛并返回空集，不得吞错后放行。
func TestFilterReadableAgentsPropagatesResolverError(t *testing.T) {
	resolverErr := errors.New("permission store down")
	acl := &stubKBReadACL{err: resolverErr}
	ctx := WithAgentReadACL(aclViewerContext("viewer-1"), acl)

	got, err := FilterReadableAgents(ctx, []*types.CustomAgent{
		{ID: "custom-a", TenantID: aclTestTenant},
	})

	require.ErrorIs(t, err, resolverErr)
	require.Empty(t, got)
}

// TestCheckAgentReadDeniesOutOfSetAndCrossTenantIsQueryFree 覆盖 AC-11：
// 有效集合外的 agent 拒绝；跨租户直接拒绝且不触发解析器（不泄露存在性）。
func TestCheckAgentReadDeniesOutOfSetAndCrossTenantIsQueryFree(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"custom-a": {}},
	}}
	ctx := WithAgentReadACL(aclViewerContext("viewer-1"), acl)

	allowed, err := CheckAgentRead(ctx, "custom-a", aclTestTenant)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = CheckAgentRead(ctx, "custom-b", aclTestTenant)
	require.NoError(t, err)
	require.False(t, allowed)

	callsBefore := acl.calls
	allowed, err = CheckAgentRead(ctx, "custom-a", 8)
	require.NoError(t, err)
	require.False(t, allowed, "跨租户必须拒绝")
	require.Equal(t, callsBefore, acl.calls, "跨租户判定不得查询解析器")

	for _, tc := range []struct{ name, id string }{
		{"empty id", ""},
		{"zero owner tenant", "custom-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ownerTenant := aclTestTenant
			if tc.name == "zero owner tenant" {
				ownerTenant = 0
			}
			allowed, err := CheckAgentRead(ctx, tc.id, ownerTenant)
			require.NoError(t, err)
			require.False(t, allowed)
		})
	}
}

// TestCheckAgentReadFailsClosedWithoutResolver 覆盖 AC-29/D41：
// 未注入解析器时连内置 agent 也不得放行。
func TestCheckAgentReadFailsClosedWithoutResolver(t *testing.T) {
	for _, agentID := range []string{"custom-a", types.BuiltinQuickAnswerID} {
		allowed, err := CheckAgentRead(
			aclSystemAdminContext("sys-1"), agentID, aclTestTenant)
		require.ErrorIs(t, err, ErrAgentACLUnavailable)
		require.False(t, allowed)
	}
}

// TestCheckAgentReadBuiltinAlwaysVisible 覆盖 AC-11：
// 解析器可用但显式集合为空时，内置 agent 仍可见。
func TestCheckAgentReadBuiltinAlwaysVisible(t *testing.T) {
	loadBuiltinAgentsForTest(t)
	ctx := WithAgentReadACL(aclViewerContext("viewer-1"), denyAllTestACL{})

	allowed, err := CheckAgentRead(ctx, types.BuiltinQuickAnswerID, aclTestTenant)
	require.NoError(t, err)
	require.True(t, allowed, "内置 agent 恒可见")
}

// TestFilterReadableAgentIDsDropsHistoricUnauthorized 覆盖 AC-11 的读取侧：
// 历史绑定里的非法/越权 id 被静默丢弃（不报错、不泄露），保留顺序并去重。
func TestFilterReadableAgentIDsDropsHistoricUnauthorized(t *testing.T) {
	loadBuiltinAgentsForTest(t)
	acl := &stubKBReadACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"allowed-a": {}, "allowed-c": {}},
	}}
	ctx := WithAgentReadACL(aclViewerContext("viewer-1"), acl)

	got, err := FilterReadableAgentIDs(
		ctx, []string{"allowed-a", "stale-b", "allowed-a", types.BuiltinQuickAnswerID, "allowed-c"})

	require.NoError(t, err)
	require.Equal(t,
		[]string{"allowed-a", types.BuiltinQuickAnswerID, "allowed-c"}, got)
}

// TestFilterReadableAgentIDsEmptyInputNeedsNoResolver 与 KB 过滤一致。
func TestFilterReadableAgentIDsEmptyInputNeedsNoResolver(t *testing.T) {
	got, err := FilterReadableAgentIDs(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestFilterReadableAgentIDsFailsClosedWithoutResolver 覆盖 AC-29：
// 非空历史绑定在解析器缺失时必须整体丢弃并报错，绝不原样返回。
func TestFilterReadableAgentIDsFailsClosedWithoutResolver(t *testing.T) {
	got, err := FilterReadableAgentIDs(
		context.Background(), []string{"allowed-a"})

	require.ErrorIs(t, err, ErrAgentACLUnavailable)
	require.Empty(t, got)
}

// TestAgentACLSourceHasNoShellSwitchOrAllowAllDefault 覆盖 D41/AC-26/AC-29 的源码面。
func TestAgentACLSourceHasNoShellSwitchOrAllowAllDefault(t *testing.T) {
	content, err := os.ReadFile("agent_acl.go")
	require.NoError(t, err, "ACL 源文件必须存在：agent_acl.go")
	lowered := strings.ToLower(string(content))
	for _, banned := range []string{"internal/config", "single_tenant.", "singletenant.", "isenabled()"} {
		require.NotContainsf(t, lowered, banned, "agent_acl.go 不得读取外壳开关（D41）")
	}
	require.NotContains(t, lowered, "allowall: true", "agent_acl.go 不得有默认全放行（AC-29）")
}

func agentIDs(agents []*types.CustomAgent) []string {
	ids := make([]string, 0, len(agents))
	for _, agent := range agents {
		ids = append(ids, agent.ID)
	}
	return ids
}

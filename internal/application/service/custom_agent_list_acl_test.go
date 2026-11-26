package service

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// 本文件是 T04 红阶段契约（AC-11/12/13/26/29/32，D41/D44）。
// ListAgents 通过请求 context 携带的 EffectiveAccess 解析器过滤，
// 不改变方法签名；解析器缺失/报错一律失败，不返回未过滤列表。

type t04AgentListRepo struct {
	interfaces.CustomAgentRepository
	agents []*types.CustomAgent
	err    error
}

func (r *t04AgentListRepo) ListAgentsByTenantID(
	_ context.Context, tenantID uint64,
) ([]*types.CustomAgent, error) {
	if r.err != nil {
		return nil, r.err
	}
	out := make([]*types.CustomAgent, 0, len(r.agents))
	for _, agent := range r.agents {
		if agent != nil && agent.TenantID == tenantID {
			out = append(out, agent)
		}
	}
	return out, nil
}

func newT04AgentRepo() *t04AgentListRepo {
	return &t04AgentListRepo{agents: []*types.CustomAgent{
		{ID: "builtin-quick-answer", Name: "QA", TenantID: testTenantID},
		{ID: "custom-all", Name: "all", TenantID: testTenantID},
		{ID: "custom-dept", Name: "dept", TenantID: testTenantID},
		{ID: "custom-personal", Name: "personal", TenantID: testTenantID},
		{ID: "custom-own", Name: "own", TenantID: testTenantID},
		{ID: "custom-secret", Name: "secret", TenantID: testTenantID},
	}}
}

// newT04ACL 用 T02 的真实服务构造有效集合：
// 全员组 -> custom-all；HR 组(alice) -> custom-dept；alice 个人例外 -> custom-personal；
// alice 创建 -> custom-own；custom-secret 未授权。
func newT04ACL(t *testing.T) *PermissionGroupService {
	t.Helper()
	ctx := context.Background()
	repo := newFakePermissionGroupRepo()
	created := &fakeCreatedResourceLister{
		agentIDs: map[string][]string{
			fmt.Sprintf("%d|alice", testTenantID): {"custom-own"},
		},
	}
	svc := NewPermissionGroupService(repo, created)

	all, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NoError(t, svc.BindAgent(ctx, testTenantID, all.ID, "custom-all"))

	dept, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "hr", "HR")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, dept.ID, "alice"))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, dept.ID, "custom-dept"))

	require.NoError(t, svc.AddUserGrant(
		ctx, testTenantID, "alice", types.PermissionResourceAgent, "custom-personal"))
	return svc
}

func t04ListContext(caller types.Caller, acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, caller.TenantID)
	ctx = types.WithCaller(ctx, caller)
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t04AgentIDs(agents []*types.CustomAgent) []string {
	ids := make([]string, 0, len(agents))
	for _, agent := range agents {
		ids = append(ids, agent.ID)
	}
	return ids
}

// TestListAgentsT04ViewerSeesBuiltinAuthorizedAndOwn 覆盖 AC-11/13：
// viewer 看到 内置 + 组并集 + 个人例外 + 自己创建，看不到未授权 agent。
func TestListAgentsT04ViewerSeesBuiltinAuthorizedAndOwn(t *testing.T) {
	acl := newT04ACL(t)
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := t04ListContext(viewer("alice"), acl)

	got, err := svc.ListAgents(ctx)

	require.NoError(t, err)
	ids := t04AgentIDs(got)
	require.Subset(t, ids, []string{
		"builtin-quick-answer", "custom-all", "custom-dept", "custom-personal", "custom-own",
	})
	require.NotContains(t, ids, "custom-secret", "未授权自定义 agent 不得出现在列表")
}

// TestListAgentsT04ViewerWithoutGrantsSeesOnlyBuiltin 覆盖 AC-13：
// 没有任何组/例外/创建归属时，新建 agent 对 viewer 默认不可见。
func TestListAgentsT04ViewerWithoutGrantsSeesOnlyBuiltin(t *testing.T) {
	acl := NewPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := t04ListContext(viewer("bob"), acl)

	got, err := svc.ListAgents(ctx)

	require.NoError(t, err)
	ids := t04AgentIDs(got)
	require.Contains(t, ids, "builtin-quick-answer", "内置 agent 恒可见")
	for _, denied := range []string{"custom-all", "custom-dept", "custom-personal", "custom-own", "custom-secret"} {
		require.NotContains(t, ids, denied)
	}
}

// TestListAgentsT04AdminSeesAll 覆盖 AC-12：admin/owner 看全部同租户 agent。
func TestListAgentsT04AdminSeesAll(t *testing.T) {
	acl := newT04ACL(t)
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := t04ListContext(types.Caller{
		TenantID: testTenantID, UserID: "admin-1", Role: types.TenantRoleAdmin,
	}, acl)

	got, err := svc.ListAgents(ctx)

	require.NoError(t, err)
	require.Subset(t, t04AgentIDs(got), []string{
		"custom-all", "custom-dept", "custom-personal", "custom-own", "custom-secret",
	})
}

// TestListAgentsT04MachinePrincipalUsesAllMembersOnly 覆盖 AC-11 的机器主体口径：
// 机器主体按全员组 viewer 处理，不取部门组、个人例外或创建者资源。
func TestListAgentsT04MachinePrincipalUsesAllMembersOnly(t *testing.T) {
	acl := newT04ACL(t)
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := types.WithPrincipal(
		t04ListContext(viewer("alice"), acl),
		types.Principal{Type: types.PrincipalAPITenant, ID: "key-1"},
	)

	got, err := svc.ListAgents(ctx)

	require.NoError(t, err)
	ids := t04AgentIDs(got)
	require.Contains(t, ids, "custom-all", "全员组对机器主体可见")
	for _, denied := range []string{"custom-dept", "custom-personal", "custom-own", "custom-secret"} {
		require.NotContains(t, ids, denied)
	}
}

// TestListAgentsT04FailsClosedWithoutACL 覆盖 AC-29/D41：
// 未注入解析器时 ListAgents 必须报错并返回空集，绝不返回未过滤列表。
func TestListAgentsT04FailsClosedWithoutACL(t *testing.T) {
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := t04ListContext(viewer("alice"), nil)

	got, err := svc.ListAgents(ctx)

	require.Error(t, err, "解析器缺失必须拒绝，不得返回未过滤列表")
	require.Empty(t, got)
}

// TestListAgentsT04FailsClosedWhenCreatedListerMissing 对应 T04 第 7 条接线红线：
// PermissionGroupService 的 created 依赖为 nil 时 EffectiveAccess fail-closed，
// ListAgents 必须把错误上抛而不是返回全量。
func TestListAgentsT04FailsClosedWhenCreatedListerMissing(t *testing.T) {
	acl := NewPermissionGroupService(newFakePermissionGroupRepo(), nil)
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	ctx := t04ListContext(viewer("alice"), acl)

	got, err := svc.ListAgents(ctx)

	require.ErrorIs(t, err, ErrPermissionResolverUnavailable)
	require.Empty(t, got)
}

// TestListAgentsT04AgentGrantDoesNotWidenKB 覆盖 D44/AC-32：
// 授 agent 只进 AgentIDs，不扩 KBIDs；同一有效集合下 KB 仍为未授权。
func TestListAgentsT04AgentGrantDoesNotWidenKB(t *testing.T) {
	acl := newT04ACL(t)
	caller := viewer("alice")
	ctx := t04ListContext(caller, acl)

	effective, err := acl.EffectiveAccess(ctx, caller)

	require.NoError(t, err)
	require.True(t, effective.AllowsAgent("custom-dept"))
	require.False(t, effective.AllowsKB("kb-referenced-by-custom-dept"),
		"授 agent 不得自动授其引用的 KB")
	require.False(t, effective.IsEmpty(), "agent 授权不得被误判为空集")
}

// TestListAgentsT04DoesNotConsultSingleTenantSwitch 覆盖 D41 的源码/行为双守：
// 外壳开关取值不改变列表过滤结果，实现文件不得读取开关。
func TestListAgentsT04DoesNotConsultSingleTenantSwitch(t *testing.T) {
	type shellSwitchKey struct{}
	acl := newT04ACL(t)
	svc := NewCustomAgentService(newT04AgentRepo(), nil, nil, nil, nil, nil, nil, nil)
	base := t04ListContext(viewer("alice"), acl)

	var first []string
	firstSet := false
	for _, enabled := range []bool{true, false} {
		ctx := context.WithValue(base, shellSwitchKey{}, enabled)
		got, err := svc.ListAgents(ctx)
		require.NoError(t, err)
		ids := t04AgentIDs(got)
		if !firstSet {
			first, firstSet = ids, true
			continue
		}
		require.ElementsMatch(t, first, ids, "开关值不得影响 agent 可见性")
	}

	src, err := os.ReadFile("custom_agent.go")
	require.NoError(t, err)
	code := string(src)
	for _, forbidden := range []string{"single_tenant", "SingleTenant", "IsEnabled()"} {
		require.NotContainsf(t, code, forbidden,
			"custom_agent.go 不得引用外壳开关 %q（ACL 恒生效，D41）", forbidden)
	}
	require.NotContains(t, code, "AllowAll: true",
		"ListAgents 不得在解析失败时构造全放行集合")
}

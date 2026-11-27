package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：机器主体矩阵（D43/AC-31）与非 HTTP 链路（IM/automation/
// agent 协作/MCP）的 ACL 注入。机器主体 = IM/embed/MCP/受限 API key，
// 只取全员组；full-access API key 保持 owner；缺解析器一律 fail-closed。

type t22NonHTTPACL struct {
	kbIDs []string
	err   error
	calls int
}

func (a *t22NonHTTPACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	a.calls++
	if a.err != nil {
		return types.EffectiveAccess{}, a.err
	}
	eff := types.EffectiveAccess{KBIDs: map[string]struct{}{}, AgentIDs: map[string]struct{}{}}
	for _, id := range a.kbIDs {
		eff.KBIDs[id] = struct{}{}
	}
	return eff, nil
}

func t22WithACL(ctx context.Context, acl access.KBReadACL) context.Context {
	if acl == nil {
		return ctx
	}
	return access.WithKBReadACL(ctx, acl)
}

// TestT22MachineSubjectsGetAllMembersScope 覆盖 AC-31/D43：
// IM、embed、MCP、受限 API key 都按全员组 viewer 取权限，不拿部门组/个人例外。
func TestT22MachineSubjectsGetAllMembersScope(t *testing.T) {
	svc, _, _ := newACLIntegrationService(t)
	admin := viewerContext(viewer("ignored"))
	group, err := svc.EnsureDepartmentGroup(admin, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(admin, testTenantID, group.ID, "machine-user"))
	require.NoError(t, svc.BindKnowledgeBase(admin, testTenantID, group.ID, "kb-dept"))
	all, err := svc.EnsureAllMembersGroup(admin, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NoError(t, svc.BindKnowledgeBase(admin, testTenantID, all.ID, "kb-all"))
	require.NoError(t, svc.AddUserGrant(
		admin, testTenantID, "machine-user", types.PermissionResourceKB, "kb-personal"))

	for _, principalType := range []string{
		types.PrincipalIMUser,
		types.PrincipalEmbedVisitor,
		types.PrincipalMCPEndpoint,
		types.PrincipalAPITenant,
	} {
		t.Run(principalType, func(t *testing.T) {
			caller := types.Caller{
				TenantID: testTenantID, UserID: "machine-user", Role: types.TenantRoleViewer,
			}
			ctx := t22WithACL(machineContext(principalType, "subject-1", caller), svc)

			allowed, err := access.CheckKBRead(ctx, "kb-all", testTenantID)
			require.NoError(t, err)
			assert.True(t, allowed, "机器主体必须能读全员组资源")

			for _, kbID := range []string{"kb-dept", "kb-personal"} {
				allowed, err := access.CheckKBRead(ctx, kbID, testTenantID)
				require.NoError(t, err)
				assert.False(t, allowed, "%s 不得拿到 %s", principalType, kbID)
			}
		})
	}
}

// TestT22FullAccessAPIKeyStaysOwner 覆盖 AC-31：
// full-access API key 在认证层提升为 owner，读判定保持 allowAll（基线守卫）。
func TestT22FullAccessAPIKeyStaysOwner(t *testing.T) {
	svc, _, _ := newACLIntegrationService(t)
	caller := types.Caller{TenantID: testTenantID, UserID: "api-owner", Role: types.TenantRoleOwner}
	ctx := t22WithACL(machineContext(types.PrincipalAPITenant, "full-key", caller), svc)

	allowed, err := access.CheckKBRead(ctx, "kb-anything", testTenantID)
	require.NoError(t, err)
	assert.True(t, allowed, "full-access API key 以 owner 身份应可读全部")
}

// TestT22MachineSubjectUnauthorizedSearchIsEmptyNotError 覆盖 AC-31/AC-32：
// 机器主体检索未授权 KB 时目标集合为空且不报错（基线守卫）。
func TestT22MachineSubjectUnauthorizedSearchIsEmptyNotError(t *testing.T) {
	acl := &t22NonHTTPACL{kbIDs: []string{"kb-all"}}
	caller := types.Caller{TenantID: testTenantID, UserID: "im-1", Role: types.TenantRoleViewer}
	ctx := t22WithACL(machineContext(types.PrincipalIMUser, "im-1", caller), acl)

	kbSvc := &aclSearchKBService{kbs: []*types.KnowledgeBase{
		{ID: "kb-all", TenantID: testTenantID},
		{ID: "kb-dept", TenantID: testTenantID},
	}}
	session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: kbSvc}

	targets, err := session.buildSearchTargets(
		ctx, testTenantID, []string{"kb-all", "kb-dept"}, nil, nil)
	require.NoError(t, err, "未授权 KB 应被跳过而不是报错")
	require.Len(t, targets, 1)
	assert.Equal(t, "kb-all", targets[0].KnowledgeBaseID)
}

// TestT22AutomationOwnerContextKeepsACL 覆盖 T22-3/AC-29：
// automation 后台以 owner 身份重建上下文时必须保留 ACL 解析器，
// 并按 owner 的有效集合判定（基线守卫；注入点由容器守卫补证）。
func TestT22AutomationOwnerContextKeepsACL(t *testing.T) {
	f := newAutomationFixture(t)
	a := f.create(t, types.AutomationPatch{})
	acl := &t22NonHTTPACL{kbIDs: []string{"kb-all"}}

	ctx, err := f.svc.ownerContext(t22WithACL(context.Background(), acl), a)
	require.NoError(t, err)

	allowed, err := access.CheckKBRead(ctx, "kb-all", automationTenant)
	require.NoError(t, err)
	assert.True(t, allowed)
	allowed, err = access.CheckKBRead(ctx, "kb-dept", automationTenant)
	require.NoError(t, err)
	assert.False(t, allowed, "automation owner 只应拿到有效集合")
}

// TestT22AutomationOwnerContextFailsClosedWithoutResolver 覆盖 AC-29：
// 后台上下文缺解析器时必须明确拒绝，不得静默按租户全量（基线守卫）。
func TestT22AutomationOwnerContextFailsClosedWithoutResolver(t *testing.T) {
	f := newAutomationFixture(t)
	a := f.create(t, types.AutomationPatch{})

	ctx, err := f.svc.ownerContext(context.Background(), a)
	require.NoError(t, err)

	allowed, err := access.CheckKBRead(ctx, "kb-all", automationTenant)
	assert.False(t, allowed)
	assert.ErrorIs(t, err, access.ErrKBACLUnavailable)
}

// TestT22CollaborationWorkerContextKeepsACL 覆盖 T22-3：
// agent 协作 worker 重建调用者身份后仍须保留 ACL 解析器（基线守卫）。
func TestT22CollaborationWorkerContextKeepsACL(t *testing.T) {
	worker := &AgentCollaboration{
		users:   &collaborationUsers{active: true},
		members: &collaborationMembers{active: true},
		tenants: &collaborationTenants{},
	}
	acl := &t22NonHTTPACL{kbIDs: []string{"kb-all"}}
	ctx, err := worker.workerContext(
		t22WithACL(context.Background(), acl),
		collaboration.Scope{TenantID: automationTenant, UserID: "u"},
	)
	require.NoError(t, err)

	allowed, err := access.CheckKBRead(ctx, "kb-all", automationTenant)
	require.NoError(t, err)
	assert.True(t, allowed)
	allowed, err = access.CheckKBRead(ctx, "kb-dept", automationTenant)
	require.NoError(t, err)
	assert.False(t, allowed)
}

// TestT22CollaborationWorkerContextFailsClosedWithoutResolver 覆盖 AC-29。
func TestT22CollaborationWorkerContextFailsClosedWithoutResolver(t *testing.T) {
	worker := &AgentCollaboration{
		users:   &collaborationUsers{active: true},
		members: &collaborationMembers{active: true},
		tenants: &collaborationTenants{},
	}
	ctx, err := worker.workerContext(
		context.Background(),
		collaboration.Scope{TenantID: automationTenant, UserID: "u"},
	)
	require.NoError(t, err)

	allowed, err := access.CheckKBRead(ctx, "kb-all", automationTenant)
	assert.False(t, allowed)
	assert.ErrorIs(t, err, access.ErrKBACLUnavailable)
}

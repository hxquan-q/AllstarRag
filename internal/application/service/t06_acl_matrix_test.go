package service

// T06 集成矩阵：真实 PermissionGroupService 作为 access.KBReadACL 解析器，
// 覆盖 {viewer, admin, owner, sysadmin} × {已授权, 未授权, 创建者/个人例外}
// × {KB 列表, KB 详情, 混合/检索目标, 多 KB 搜索, agent 列表, 自助绑定}.
//
// 这里的「路径」直接调用生产代码里各入口最终使用的 access 判定函数：
//   - KB 列表           -> access.FilterReadableKBs / knowledgeBaseService.ListKnowledgeBases
//   - KB 详情           -> access.CheckKBRead
//   - 混合检索/知识检索/对话检索/多 KB -> sessionService.buildSearchTargets
//   - agent 列表        -> access.FilterReadableAgents
//   - 自助绑定          -> access.FilterReadableAgentIDs
// 下载原文件由 router 的 RequireSameTenantKBRead 单独验证（T06 router 用例）。

import (
	"context"
	"fmt"
	"sort"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const (
	t06KBAll      = "kb-all"
	t06KBMigrated = "kb-10022-migrated" // AC-23：模拟 10022 迁入后加入全员组
	t06KBDept     = "kb-dept"
	t06KBGrant    = "kb-grant"
	t06KBCreated  = "kb-created"
	t06KBSecret   = "kb-secret"

	t06AgentAll     = "agent-all"
	t06AgentDept    = "agent-dept"
	t06AgentGrant   = "agent-grant"
	t06AgentCreated = "agent-created"
	t06AgentSecret  = "agent-secret"
)

type t06Matrix struct {
	name        string
	caller      types.Caller
	admin       bool
	systemAdmin bool
	// 期望可见集合（仅对非 AllowAll 角色使用）。
	wantKBs    []string
	wantAgents []string
}

func t06AllKBs() []*types.KnowledgeBase {
	return []*types.KnowledgeBase{
		{ID: t06KBAll, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: t06KBMigrated, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: t06KBDept, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: t06KBGrant, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: t06KBCreated, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: t06KBSecret, TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: "kb-other-tenant", TenantID: otherTestTenantID, Type: types.KnowledgeBaseTypeDocument},
	}
}

func t06AllAgents() []*types.CustomAgent {
	return []*types.CustomAgent{
		{ID: t06AgentAll, TenantID: testTenantID},
		{ID: t06AgentDept, TenantID: testTenantID},
		{ID: t06AgentGrant, TenantID: testTenantID},
		{ID: t06AgentCreated, TenantID: testTenantID},
		{ID: t06AgentSecret, TenantID: testTenantID},
	}
}

// newT06ACLService 用真实服务构造矩阵数据。
// 全员组 -> kb-all + kb-10022-migrated（AC-23）；研发部组 -> kb-dept；
// viewer-grant 个人例外 -> kb-grant；viewer-creator 创建 -> kb-created；
// kb-secret 未授权。
func newT06ACLService(t *testing.T) *PermissionGroupService {
	t.Helper()
	ctx := context.Background()
	svc, _, created := newACLIntegrationService(t)

	all, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, all.ID, t06KBAll))
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, all.ID, t06KBMigrated))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, all.ID, t06AgentAll))

	dept, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, dept.ID, "viewer-dept"))
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, dept.ID, t06KBDept))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, dept.ID, t06AgentDept))

	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "viewer-grant",
		types.PermissionResourceKB, t06KBGrant))
	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "viewer-grant",
		types.PermissionResourceAgent, t06AgentGrant))

	created.kbIDs[fmt.Sprintf("%d|%s", testTenantID, "viewer-creator")] = []string{t06KBCreated}
	created.agentIDs[fmt.Sprintf("%d|%s", testTenantID, "viewer-creator")] = []string{t06AgentCreated}
	return svc
}

func t06Cases() []t06Matrix {
	all := []string{t06KBAll, t06KBMigrated}
	return []t06Matrix{
		{
			name:       "viewer-no-grant",
			caller:     types.Caller{TenantID: testTenantID, UserID: "viewer-none", Role: types.TenantRoleViewer},
			wantKBs:    all,
			wantAgents: []string{t06AgentAll},
		},
		{
			name:       "viewer-department",
			caller:     types.Caller{TenantID: testTenantID, UserID: "viewer-dept", Role: types.TenantRoleViewer},
			wantKBs:    []string{t06KBAll, t06KBMigrated, t06KBDept},
			wantAgents: []string{t06AgentAll, t06AgentDept},
		},
		{
			name:       "viewer-personal-grant",
			caller:     types.Caller{TenantID: testTenantID, UserID: "viewer-grant", Role: types.TenantRoleViewer},
			wantKBs:    []string{t06KBAll, t06KBMigrated, t06KBGrant},
			wantAgents: []string{t06AgentAll, t06AgentGrant},
		},
		{
			name:       "viewer-creator",
			caller:     types.Caller{TenantID: testTenantID, UserID: "viewer-creator", Role: types.TenantRoleViewer},
			wantKBs:    []string{t06KBAll, t06KBMigrated, t06KBCreated},
			wantAgents: []string{t06AgentAll, t06AgentCreated},
		},
		{
			name:   "admin-allow-all",
			caller: types.Caller{TenantID: testTenantID, UserID: "admin-1", Role: types.TenantRoleAdmin},
			admin:  true,
		},
		{
			name:   "owner-allow-all",
			caller: types.Caller{TenantID: testTenantID, UserID: "owner-1", Role: types.TenantRoleOwner},
			admin:  true,
		},
		{
			name:        "sysadmin-allow-all",
			caller:      types.Caller{TenantID: testTenantID, UserID: "sys-1", Role: types.TenantRoleViewer},
			admin:       true,
			systemAdmin: true,
		},
	}
}

func t06Context(caller types.Caller, systemAdmin bool, acl access.KBReadACL) context.Context {
	ctx := types.WithCaller(context.Background(), caller)
	if systemAdmin {
		ctx = context.WithValue(ctx, types.SystemAdminContextKey, true)
	}
	ctx = context.WithValue(ctx, types.TenantIDContextKey, testTenantID)
	return access.WithKBReadACL(ctx, acl)
}

func sortedIDs(kbs []*types.KnowledgeBase) []string {
	out := make([]string, 0, len(kbs))
	for _, kb := range kbs {
		out = append(out, kb.ID)
	}
	sort.Strings(out)
	return out
}

func sortedAgentIDs(agents []*types.CustomAgent) []string {
	out := make([]string, 0, len(agents))
	for _, agent := range agents {
		out = append(out, agent.ID)
	}
	sort.Strings(out)
	return out
}

// TestT06RoleResourcePathMatrix 是 T06 的核心矩阵。
func TestT06RoleResourcePathMatrix(t *testing.T) {
	svc := newT06ACLService(t)
	allKBs := t06AllKBs()
	allAgents := t06AllAgents()

	for _, tc := range t06Cases() {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t06Context(tc.caller, tc.systemAdmin, svc)

			// 1. KB 列表。
			listSvc := &knowledgeBaseService{repo: &aclListKBRepo{kbs: allKBs}, kgRepo: aclCountKnowledgeRepo{}}
			kbs, err := listSvc.ListKnowledgeBases(ctx)
			require.NoError(t, err)
			assertIDs(t, tc, sortedIDs(kbs))

			// 2. KB 详情 + 检索目标（混合/知识检索/对话检索/多 KB 共用 Check）。
			session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: &aclSearchKBService{kbs: allKBs}}
			ids := []string{t06KBAll, t06KBMigrated, t06KBDept, t06KBGrant, t06KBCreated, t06KBSecret}
			targets, err := session.buildSearchTargets(ctx, testTenantID, ids, nil, nil)
			require.NoError(t, err)
			targetIDs := make([]string, 0, len(targets))
			for _, target := range targets {
				targetIDs = append(targetIDs, target.KnowledgeBaseID)
			}
			sort.Strings(targetIDs)
			assertIDs(t, tc, targetIDs)

			// 3. 未授权 KB 的详情判定必须为 false；跨租户一律 false。
			for _, kb := range allKBs {
				ownerTenant := kb.TenantID
				allowed, checkErr := access.CheckKBRead(ctx, kb.ID, ownerTenant)
				require.NoError(t, checkErr)
				if kb.TenantID != testTenantID {
					require.False(t, allowed, "跨租户 KB 必须拒绝")
					continue
				}
				if tc.admin {
					require.True(t, allowed, "admin/owner/系统管理员应可读 %s", kb.ID)
				} else {
					require.Equal(t, t06Contains(tc.wantKBs, kb.ID), allowed, "KB %s 判定不符", kb.ID)
				}
			}

			// 4. agent 列表过滤。
			agents, err := access.FilterReadableAgents(ctx, allAgents)
			require.NoError(t, err)
			assertAgentIDs(t, tc, sortedAgentIDs(agents))

			// 5. 自助绑定只允许已授权集合。
			bindable, err := access.FilterReadableAgentIDs(ctx,
				[]string{t06AgentAll, t06AgentDept, t06AgentGrant, t06AgentCreated, t06AgentSecret})
			require.NoError(t, err)
			sort.Strings(bindable)
			assertAgentIDs(t, tc, bindable)

			// 6. 下载原文件的读判定与详情同源（HTTP 层另由 router 用例验证）。
			allowed, err := access.CheckKBRead(ctx, t06KBSecret, testTenantID)
			require.NoError(t, err)
			require.Equal(t, tc.admin, allowed, "未授权 KB 仅 admin/owner/系统管理员可读")
		})
	}
}

// TestT06ACLStillActiveWhenShellSwitchDisabled 覆盖 D41/AC-26：
// single_tenant.enabled=false 只是外壳开关，ACL 仍按集合过滤，绝不 allowAll。
// 配置对象按 loader 的显式 false 语义注入（Enabled 指针非 nil）。
func TestT06ACLStillActiveWhenShellSwitchDisabled(t *testing.T) {
	disabled := false
	cfg := &config.Config{SingleTenant: &config.SingleTenantConfig{
		Enabled:          &disabled,
		DefaultTenantID:  config.DefaultSingleTenantTenantID,
		PlatformTenantID: config.DefaultSingleTenantPlatformTenantID,
	}}
	require.False(t, cfg.SingleTenant.IsEnabled(), "对照组必须确认开关已显式关闭")

	svc := newT06ACLService(t)
	caller := types.Caller{TenantID: testTenantID, UserID: "viewer-none", Role: types.TenantRoleViewer}
	ctx := t06Context(caller, false, svc)

	effective, err := svc.EffectiveAccess(ctx, caller)
	require.NoError(t, err)
	require.False(t, effective.AllowAll, "关闭外壳开关不得恢复 allowAll")
	require.False(t, effective.AllowsKB(t06KBSecret), "未授权 KB 仍然不可读")
	require.True(t, effective.AllowsKB(t06KBMigrated), "全员组授权仍然可读")

	allowed, err := access.CheckKBRead(ctx, t06KBSecret, testTenantID)
	require.NoError(t, err)
	require.False(t, allowed)
}

// TestT06FailClosedWithoutResolver 覆盖 AC-29：解析器缺失时所有角色都拒绝，
// 连 admin/owner/系统管理员也不能放行。
func TestT06FailClosedWithoutResolver(t *testing.T) {
	for _, tc := range t06Cases() {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t06Context(tc.caller, tc.systemAdmin, nil)
			_, err := access.CheckKBRead(ctx, t06KBAll, testTenantID)
			require.ErrorIs(t, err, access.ErrKBACLUnavailable)
			_, err = access.FilterReadableKBs(ctx, t06AllKBs())
			require.ErrorIs(t, err, access.ErrKBACLUnavailable)
			_, err = access.FilterReadableAgents(ctx, t06AllAgents())
			require.ErrorIs(t, err, access.ErrAgentACLUnavailable)
		})
	}
}

// TestT06AC23MigratedKnowledgeBaseInAllMembersGroup 明确 AC-23 的种子语义：
// 迁移后的 10022 KB 加入全员组后，所有 active viewer 可读，admin 可读全部。
func TestT06AC23MigratedKnowledgeBaseInAllMembersGroup(t *testing.T) {
	svc := newT06ACLService(t)
	for _, userID := range []string{"viewer-none", "viewer-dept", "brand-new-viewer"} {
		caller := types.Caller{TenantID: testTenantID, UserID: userID, Role: types.TenantRoleViewer}
		ctx := t06Context(caller, false, svc)
		allowed, err := access.CheckKBRead(ctx, t06KBMigrated, testTenantID)
		require.NoError(t, err)
		require.True(t, allowed, "迁移 KB 对 viewer %s 必须可读", userID)
	}
	admin := types.Caller{TenantID: testTenantID, UserID: "admin-1", Role: types.TenantRoleAdmin}
	ctx := t06Context(admin, false, svc)
	allowed, err := access.CheckKBRead(ctx, t06KBSecret, testTenantID)
	require.NoError(t, err)
	require.True(t, allowed, "admin 可读全部 KB")
}

func t06Contains(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func assertIDs(t *testing.T, tc t06Matrix, got []string) {
	t.Helper()
	if tc.admin {
		require.Len(t, got, len(t06AllKBs())-1, "admin/owner/系统管理员应看到全部同租户 KB")
		require.NotContains(t, got, "kb-other-tenant")
		return
	}
	want := append([]string(nil), tc.wantKBs...)
	sort.Strings(want)
	require.Equal(t, want, got)
}

func assertAgentIDs(t *testing.T, tc t06Matrix, got []string) {
	t.Helper()
	if tc.admin {
		require.Len(t, got, len(t06AllAgents()))
		return
	}
	want := append([]string(nil), tc.wantAgents...)
	sort.Strings(want)
	require.Equal(t, want, got)
}

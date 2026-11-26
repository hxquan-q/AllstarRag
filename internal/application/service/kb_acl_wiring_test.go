package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件是 T03 红阶段的服务层接线契约：
//   - access.KBReadACL 由 container 注入 context；service 不依赖 service 侧适配器，
//     *PermissionGroupService.EffectiveAccess 的结构化签名直接满足接口。
//   - KB 列表、buildSearchTargets、多 KB 检索都通过 access.KBPermissions.Check 统一判定。
//   - 解析器缺失/报错一律拒绝，绝不回退为全量返回或 allowAll。

type stubServiceKBACL struct {
	effective types.EffectiveAccess
	err       error
	calls     int
}

func (s *stubServiceKBACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	s.calls++
	if s.err != nil {
		return types.EffectiveAccess{}, s.err
	}
	return s.effective, nil
}

type allowAllServiceTestACL struct{}

func (allowAllServiceTestACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{AllowAll: true}, nil
}

// sameTenantAllowACL 只放行同租户读：checkKBRead 在 caller.TenantID != ownerTenantID
// 时先于解析器直接返回 false，因此该 ACL 无法放行跨租户读取，恰好等价于
// 「同租户内隐式 Viewer 读」这条路径。用于与本票 ACL 语义无关的既有用例，
// 不改变这些用例原本断言的租户隔离/share/grant 行为。
type sameTenantAllowACL struct{}

func (sameTenantAllowACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{AllowAll: true}, nil
}

func aclServiceViewerContext(userID string) context.Context {
	return viewerContext(viewer(userID))
}

func aclServiceCallerContext(userID string, role types.TenantRole) context.Context {
	return viewerContext(types.Caller{TenantID: testTenantID, UserID: userID, Role: role})
}

// newACLIntegrationService 构造真实 T02 服务 + fake 仓储，作为 ACL 解析器使用。
func newACLIntegrationService(
	t *testing.T,
) (*PermissionGroupService, *fakePermissionGroupRepo, *fakeCreatedResourceLister) {
	t.Helper()
	repo := newFakePermissionGroupRepo()
	created := &fakeCreatedResourceLister{
		kbIDs:    map[string][]string{},
		agentIDs: map[string][]string{},
	}
	return newTestPermissionGroupService(repo, created), repo, created
}

// TestKBACLServiceViewerMatrix 覆盖 AC-10/12/13/23、D19/D45：
// 真实权限组服务作为解析器时，读判定必须符合有效集合。
func TestKBACLServiceViewerMatrix(t *testing.T) {
	svc, _, created := newACLIntegrationService(t)
	admin := viewerContext(viewer("ignored"))
	require.NoError(t, func() error {
		group, err := svc.EnsureDepartmentGroup(admin, testTenantID, "研发部", "研发部")
		if err != nil {
			return err
		}
		if err := svc.AddMember(admin, testTenantID, group.ID, "viewer-1"); err != nil {
			return err
		}
		if err := svc.BindKnowledgeBase(admin, testTenantID, group.ID, "kb-dept"); err != nil {
			return err
		}
		all, err := svc.EnsureAllMembersGroup(admin, testTenantID, testAllMembersName)
		if err != nil {
			return err
		}
		created.kbIDs[fmt.Sprintf("%d|%s", testTenantID, "creator")] = []string{"kb-created"}
		return svc.BindKnowledgeBase(admin, testTenantID, all.ID, "kb-all")
	}())

	t.Run("group viewer sees group and all-members KBs only", func(t *testing.T) {
		ctx := access.WithKBReadACL(aclServiceViewerContext("viewer-1"), svc)
		for kbID, want := range map[string]bool{
			"kb-dept":    true,
			"kb-all":     true,
			"kb-created": false,
			"kb-other":   false,
		} {
			got, err := access.CheckKBRead(ctx, kbID, testTenantID)
			require.NoError(t, err)
			assert.Equal(t, want, got, "kb=%s", kbID)
		}
	})

	t.Run("viewer outside group only sees all-members KB", func(t *testing.T) {
		ctx := access.WithKBReadACL(aclServiceViewerContext("viewer-2"), svc)
		got, err := access.CheckKBRead(ctx, "kb-dept", testTenantID)
		require.NoError(t, err)
		assert.False(t, got)
		got, err = access.CheckKBRead(ctx, "kb-all", testTenantID)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("creator sees own new KB, other viewer does not", func(t *testing.T) {
		creatorCtx := access.WithKBReadACL(aclServiceViewerContext("creator"), svc)
		got, err := access.CheckKBRead(creatorCtx, "kb-created", testTenantID)
		require.NoError(t, err)
		assert.True(t, got, "AC-13 创建者可见")
		otherCtx := access.WithKBReadACL(aclServiceViewerContext("viewer-2"), svc)
		got, err = access.CheckKBRead(otherCtx, "kb-created", testTenantID)
		require.NoError(t, err)
		assert.False(t, got, "AC-13 新建 KB 对其他 viewer 默认不可见")
	})

	t.Run("admin owner and system admin read everything", func(t *testing.T) {
		baseCallers := map[string]context.Context{
			"admin":        aclServiceCallerContext("admin-1", types.TenantRoleAdmin),
			"owner":        aclServiceCallerContext("owner-1", types.TenantRoleOwner),
			"system admin": systemAdminContext(viewer("sys-1")),
		}
		for name, base := range baseCallers {
			ctx := access.WithKBReadACL(base, svc)
			for _, kbID := range []string{"kb-dept", "kb-created", "kb-anything"} {
				got, err := access.CheckKBRead(ctx, kbID, testTenantID)
				require.NoError(t, err)
				assert.True(t, got, "%s 应可读 %s（D19）", name, kbID)
			}
		}
	})

	t.Run("machine principal only sees all-members KB", func(t *testing.T) {
		base := machineContext(types.PrincipalIMUser, "im-1", viewer("im-1"))
		ctx := access.WithKBReadACL(base, svc)
		got, err := access.CheckKBRead(ctx, "kb-all", testTenantID)
		require.NoError(t, err)
		assert.True(t, got)
		got, err = access.CheckKBRead(ctx, "kb-dept", testTenantID)
		require.NoError(t, err)
		assert.False(t, got, "D43 机器主体不拿部门组资源")
	})
}

// TestKBACLServiceAgentDoesNotWidenKB 覆盖 AC-32/D44：
// 授 agent 不自动授其引用 KB；agent 检索时 KB 仍必须过 ACL。
func TestKBACLServiceAgentDoesNotWidenKB(t *testing.T) {
	svc, _, _ := newACLIntegrationService(t)
	admin := viewerContext(viewer("ignored"))
	group, err := svc.EnsureDepartmentGroup(admin, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(admin, testTenantID, group.ID, "viewer-1"))
	require.NoError(t, svc.BindAgent(admin, testTenantID, group.ID, "agent-1"))
	require.NoError(t, svc.BindKnowledgeBase(admin, testTenantID, group.ID, "kb-dept"))

	ctx := access.WithKBReadACL(aclServiceViewerContext("viewer-1"), svc)
	effective, err := svc.EffectiveAccess(ctx, types.CallerFromContext(ctx))
	require.NoError(t, err)
	require.True(t, effective.AllowsAgent("agent-1"))
	require.False(t, effective.AllowsKB("kb-agent"), "agent 引用的 KB 不得进入 KB 集合")

	got, err := access.CheckKBRead(ctx, "kb-agent", testTenantID)
	require.NoError(t, err)
	assert.False(t, got, "授 agent 不扩 KB（D44）")

	kbSvc := &aclSearchKBService{kbs: []*types.KnowledgeBase{
		{ID: "kb-agent", TenantID: testTenantID},
	}}
	session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: kbSvc}
	targets, err := session.buildSearchTargets(ctx, testTenantID, []string{"kb-agent"}, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, targets, "agent 引用的未授权 KB 不得成为检索目标")
}

// TestKBACLServiceMissingResolverFailsClosed 覆盖 AC-29：
// 解析器依赖缺失（例如 PermissionCreatedResourceLister 为 nil）时，
// 读判定必须报错并拒绝，连管理员也不例外。
func TestKBACLServiceMissingResolverFailsClosed(t *testing.T) {
	broken := NewPermissionGroupService(newFakePermissionGroupRepo(), nil)
	ctx := access.WithKBReadACL(aclServiceCallerContext("admin-1", types.TenantRoleAdmin), broken)

	got, err := access.CheckKBRead(ctx, "kb-1", testTenantID)
	require.False(t, got)
	require.ErrorIs(t, err, ErrPermissionResolverUnavailable)
}

type aclSearchKBService struct {
	interfaces.KnowledgeBaseService
	kbs   []*types.KnowledgeBase
	err   error
	calls int
}

func (s *aclSearchKBService) GetKnowledgeBasesByIDsOnly(
	_ context.Context, ids []string,
) ([]*types.KnowledgeBase, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]*types.KnowledgeBase, 0, len(ids))
	for _, kb := range s.kbs {
		if wanted[kb.ID] {
			out = append(out, kb)
		}
	}
	return out, nil
}

// TestBuildSearchTargetsRejectsKBLookupFailure 覆盖 M7：
// KB 批量查询失败必须整体拒绝，不得把请求里的 KB ID 当目标。
func TestBuildSearchTargetsRejectsKBLookupFailure(t *testing.T) {
	kbSvc := &aclSearchKBService{err: errors.New("db down")}
	session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: kbSvc}
	ctx := access.WithKBReadACL(aclServiceViewerContext("viewer-1"), &stubServiceKBACL{
		effective: types.EffectiveAccess{AllowAll: true},
	})

	targets, err := session.buildSearchTargets(ctx, testTenantID, []string{"kb-1"}, nil, nil)
	require.Error(t, err, "M7：查询失败必须返回错误")
	assert.Empty(t, targets)
}

// TestBuildSearchTargetsDropsUnauthorizedAndMissingKBs 覆盖 AC-10/AC-13：
// 未授权或查不到的 KB 不得产生任何检索目标（对话检索不命中），也不报错。
func TestBuildSearchTargetsDropsUnauthorizedAndMissingKBs(t *testing.T) {
	kbSvc := &aclSearchKBService{kbs: []*types.KnowledgeBase{
		{ID: "kb-ok", TenantID: testTenantID},
		{ID: "kb-denied", TenantID: testTenantID},
	}}
	session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: kbSvc}
	ctx := access.WithKBReadACL(aclServiceViewerContext("viewer-1"), &stubServiceKBACL{
		effective: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}},
	})

	targets, err := session.buildSearchTargets(ctx, testTenantID, []string{"kb-ok", "kb-denied", "kb-ghost"}, nil, nil)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	assert.Equal(t, "kb-ok", targets[0].KnowledgeBaseID)

	// 标签路径同样不得为未授权/缺失 KB 建目标。
	targets, err = session.buildSearchTargets(
		ctx, testTenantID, nil, nil,
		[]types.TagScope{{KnowledgeBaseID: "kb-denied", TagIDs: []string{"tag-a"}}},
	)
	require.NoError(t, err)
	assert.Empty(t, targets)
}

// TestBuildSearchTargetsRequiresACL 覆盖 AC-29：
// 构建检索目标时缺解析器必须拒绝，不能按调用方租户兜底。
func TestBuildSearchTargetsRequiresACL(t *testing.T) {
	kbSvc := &aclSearchKBService{kbs: []*types.KnowledgeBase{{ID: "kb-1", TenantID: testTenantID}}}
	session := &sessionService{cfg: &config.Config{}, knowledgeBaseService: kbSvc}

	targets, err := session.buildSearchTargets(aclServiceViewerContext("viewer-1"), testTenantID,
		[]string{"kb-1"}, nil, nil)
	require.ErrorIs(t, err, access.ErrKBACLUnavailable)
	assert.Empty(t, targets)
}

// TestListKnowledgeBasesFiltersByACL 覆盖 AC-10「列表不返回未授权 KB」。
func TestListKnowledgeBasesFiltersByACL(t *testing.T) {
	repo := &aclListKBRepo{kbs: []*types.KnowledgeBase{
		{ID: "kb-ok", TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
		{ID: "kb-denied", TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
	}}
	svc := &knowledgeBaseService{
		repo:      repo,
		kgRepo:    aclCountKnowledgeRepo{},
		chunkRepo: nil,
	}
	ctx := access.WithKBReadACL(
		context.WithValue(context.Background(), types.TenantIDContextKey, testTenantID),
		&stubServiceKBACL{effective: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}}},
	)

	kbs, err := svc.ListKnowledgeBases(ctx)
	require.NoError(t, err)
	require.Len(t, kbs, 1)
	assert.Equal(t, "kb-ok", kbs[0].ID)
}

// TestListKnowledgeBasesFailsClosed 覆盖 AC-29：
// 解析器缺失时列表必须报错，不能退回全量返回（会泄露未授权 KB）。
func TestListKnowledgeBasesFailsClosed(t *testing.T) {
	repo := &aclListKBRepo{kbs: []*types.KnowledgeBase{
		{ID: "kb-1", TenantID: testTenantID, Type: types.KnowledgeBaseTypeDocument},
	}}
	svc := &knowledgeBaseService{repo: repo, kgRepo: aclCountKnowledgeRepo{}}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, testTenantID)

	kbs, err := svc.ListKnowledgeBases(ctx)
	require.ErrorIs(t, err, access.ErrKBACLUnavailable)
	assert.Empty(t, kbs)
}

type aclListKBRepo struct {
	interfaces.KnowledgeBaseRepository
	kbs []*types.KnowledgeBase
}

func (r *aclListKBRepo) ListKnowledgeBasesByTenantID(
	_ context.Context, _ uint64,
) ([]*types.KnowledgeBase, error) {
	return r.kbs, nil
}

type aclCountKnowledgeRepo struct {
	interfaces.KnowledgeRepository
}

func (aclCountKnowledgeRepo) CountKnowledgeByKnowledgeBaseID(
	_ context.Context, _ uint64, _ string,
) (int64, error) {
	return 0, nil
}

func (aclCountKnowledgeRepo) CountKnowledgeByStatus(
	_ context.Context, _ uint64, _ string, _ []string,
) (int64, error) {
	return 0, nil
}

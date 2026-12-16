package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testTenantID       = uint64(10024)
	otherTestTenantID  = uint64(10022)
	testAllMembersName = "全员"
)

// fakePermissionGroupRepo 是 T02 服务测试的内存仓储。它按接口契约实现，
// 租户隔离、幂等都按真实仓储语义模拟，不依赖 DB。
type fakePermissionGroupRepo struct {
	groups        map[string]*types.PermissionGroup
	members       map[string]map[string]struct{}
	kbBindings    map[string]map[string]struct{}
	agentBindings map[string]map[string]struct{}
	grants        map[string]map[string]struct{}
	nextID        int
	err           error
}

func newFakePermissionGroupRepo() *fakePermissionGroupRepo {
	return &fakePermissionGroupRepo{
		groups:        map[string]*types.PermissionGroup{},
		members:       map[string]map[string]struct{}{},
		kbBindings:    map[string]map[string]struct{}{},
		agentBindings: map[string]map[string]struct{}{},
		grants:        map[string]map[string]struct{}{},
	}
}

func (f *fakePermissionGroupRepo) newGroup(
	tenantID uint64, name, departmentKey string, all bool,
) *types.PermissionGroup {
	f.nextID++
	group := &types.PermissionGroup{
		ID:            fmt.Sprintf("group-%d", f.nextID),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
		IsAllMembers:  all,
	}
	f.groups[group.ID] = group
	return group
}

func (f *fakePermissionGroupRepo) EnsureDepartmentGroup(
	_ context.Context, tenantID uint64, departmentKey, name string,
) (*types.PermissionGroup, error) {
	if f.err != nil {
		return nil, f.err
	}
	departmentKey = strings.TrimSpace(departmentKey)
	if departmentKey == "" {
		return nil, errors.New("department key required")
	}
	for _, group := range f.groups {
		if group.TenantID == tenantID && !group.IsAllMembers && group.DepartmentKey == departmentKey {
			return group, nil
		}
	}
	return f.newGroup(tenantID, name, departmentKey, false), nil
}

func (f *fakePermissionGroupRepo) EnsureAllMembersGroup(
	_ context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, group := range f.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			return group, nil
		}
	}
	return f.newGroup(tenantID, name, "", true), nil
}

func (f *fakePermissionGroupRepo) GetGroupByID(_ context.Context, groupID string) (*types.PermissionGroup, error) {
	if f.err != nil {
		return nil, f.err
	}
	group, ok := f.groups[groupID]
	if !ok {
		return nil, errors.New("permission group not found")
	}
	return group, nil
}

func (f *fakePermissionGroupRepo) ListGroupsByMember(
	_ context.Context, tenantID uint64, userID string,
) ([]*types.PermissionGroup, error) {
	if f.err != nil {
		return nil, f.err
	}
	var result []*types.PermissionGroup
	for groupID, users := range f.members {
		if _, ok := users[userID]; !ok {
			continue
		}
		group := f.groups[groupID]
		if group != nil && group.TenantID == tenantID {
			result = append(result, group)
		}
	}
	return result, nil
}

func (f *fakePermissionGroupRepo) ListAllMembersGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	if f.err != nil {
		return nil, f.err
	}
	var result []*types.PermissionGroup
	for _, group := range f.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			result = append(result, group)
		}
	}
	return result, nil
}

func (f *fakePermissionGroupRepo) AddMember(_ context.Context, _ uint64, groupID, userID string) error {
	if f.err != nil {
		return f.err
	}
	if f.members[groupID] == nil {
		f.members[groupID] = map[string]struct{}{}
	}
	f.members[groupID][userID] = struct{}{}
	return nil
}

func (f *fakePermissionGroupRepo) RemoveMember(_ context.Context, _ uint64, groupID, userID string) error {
	if f.err != nil {
		return f.err
	}
	delete(f.members[groupID], userID)
	return nil
}

func (f *fakePermissionGroupRepo) BindKnowledgeBase(
	_ context.Context, _ uint64, groupID, kbID string,
) error {
	if f.err != nil {
		return f.err
	}
	if f.kbBindings[groupID] == nil {
		f.kbBindings[groupID] = map[string]struct{}{}
	}
	f.kbBindings[groupID][kbID] = struct{}{}
	return nil
}

func (f *fakePermissionGroupRepo) UnbindKnowledgeBase(
	_ context.Context, _ uint64, groupID, kbID string,
) error {
	if f.err != nil {
		return f.err
	}
	delete(f.kbBindings[groupID], kbID)
	return nil
}

func (f *fakePermissionGroupRepo) BindAgent(
	_ context.Context, _ uint64, groupID, agentID string,
) error {
	if f.err != nil {
		return f.err
	}
	if f.agentBindings[groupID] == nil {
		f.agentBindings[groupID] = map[string]struct{}{}
	}
	f.agentBindings[groupID][agentID] = struct{}{}
	return nil
}

func (f *fakePermissionGroupRepo) UnbindAgent(
	_ context.Context, _ uint64, groupID, agentID string,
) error {
	if f.err != nil {
		return f.err
	}
	delete(f.agentBindings[groupID], agentID)
	return nil
}

func (f *fakePermissionGroupRepo) AddUserGrant(
	_ context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	if f.err != nil {
		return f.err
	}
	if !types.IsValidPermissionResourceType(resourceType) {
		return errors.New("invalid permission resource type")
	}
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	if f.grants[key] == nil {
		f.grants[key] = map[string]struct{}{}
	}
	f.grants[key][resourceID] = struct{}{}
	return nil
}

func (f *fakePermissionGroupRepo) RemoveUserGrant(
	_ context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	if f.err != nil {
		return f.err
	}
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	delete(f.grants[key], resourceID)
	return nil
}

func (f *fakePermissionGroupRepo) ListKnowledgeBaseIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.bindingIDs(tenantID, groupIDs, f.kbBindings), nil
}

func (f *fakePermissionGroupRepo) ListAgentIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.bindingIDs(tenantID, groupIDs, f.agentBindings), nil
}

func (f *fakePermissionGroupRepo) bindingIDs(
	tenantID uint64, groupIDs []string, bindings map[string]map[string]struct{},
) []string {
	seen := map[string]struct{}{}
	var ids []string
	for _, groupID := range groupIDs {
		group := f.groups[groupID]
		if group == nil || group.TenantID != tenantID {
			continue
		}
		for id := range bindings[groupID] {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (f *fakePermissionGroupRepo) ListUserGrantIDs(
	_ context.Context, tenantID uint64, userID, resourceType string,
) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	key := fmt.Sprintf("%d|%s|%s", tenantID, userID, resourceType)
	ids := make([]string, 0, len(f.grants[key]))
	for id := range f.grants[key] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// fakeCreatedResourceLister 模拟「按创建者列资源」的窄接口（D13 创建者可见）。
type fakeCreatedResourceLister struct {
	kbIDs    map[string][]string
	agentIDs map[string][]string
	err      error
}

func (f *fakeCreatedResourceLister) ListKnowledgeBaseIDsByCreator(
	_ context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.kbIDs[fmt.Sprintf("%d|%s", tenantID, creatorID)], nil
}

func (f *fakeCreatedResourceLister) ListAgentIDsByCreator(
	_ context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.agentIDs[fmt.Sprintf("%d|%s", tenantID, creatorID)], nil
}

func newTestPermissionGroupService(
	repo interfaces.PermissionGroupRepository, created interfaces.PermissionCreatedResourceLister,
) *PermissionGroupService {
	return NewPermissionGroupService(repo, created)
}

func viewerContext(caller types.Caller) context.Context {
	return types.WithCaller(context.Background(), caller)
}

func viewer(userID string) types.Caller {
	return types.Caller{TenantID: testTenantID, UserID: userID, Role: types.TenantRoleViewer}
}

func systemAdminContext(caller types.Caller) context.Context {
	ctx := viewerContext(caller)
	return context.WithValue(ctx, types.SystemAdminContextKey, true)
}

func machineContext(principalType, principalID string, caller types.Caller) context.Context {
	ctx := viewerContext(caller)
	return types.WithPrincipal(ctx, types.Principal{Type: principalType, ID: principalID})
}

func requireAccessError(t *testing.T, access types.EffectiveAccess, err error) {
	t.Helper()
	require.Error(t, err)
	assert.False(t, access.AllowAll, "解析失败时绝不能 allowAll（fail-closed）")
	assert.False(t, access.AllowsKB("any-kb"), "解析失败时 KB 集必须为空")
	assert.False(t, access.AllowsAgent("any-agent"), "解析失败时自定义 agent 集必须为空")
}

// TestPermissionGroupService_EnsureDepartmentGroupIsIdempotent 覆盖 T02 AC-1/AC-6：
// 服务层建组同样幂等，重复调用返回已有组。
func TestPermissionGroupService_EnsureDepartmentGroupIsIdempotent(t *testing.T) {
	svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})
	ctx := context.Background()

	first, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	second, err := svc.EnsureDepartmentGroup(ctx, testTenantID, " 研发部 ", "研发部")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
}

// TestPermissionGroupService_EnsureAllMembersGroupIsUnique 覆盖 T02 AC-2：
// 全员组每租户唯一，服务层重复调用返回同一组。
func TestPermissionGroupService_EnsureAllMembersGroupIsUnique(t *testing.T) {
	svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})
	ctx := context.Background()

	first, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	second, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.True(t, first.IsAllMembers)
}

// TestEffectiveAccess_ViewerWithoutGroupsGetsNothing 覆盖 T02 AC-3/AC-5：
// 无组、无例外、无创建资源的 viewer 得到空集；内置 agent 仍可见；绝不 allowAll。
func TestEffectiveAccess_ViewerWithoutGroupsGetsNothing(t *testing.T) {
	// shuffle 下单测可能先于其他加载注册表的用例执行；显式加载避免偶发变红。
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "..", "config")))
	svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})

	access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
	require.NoError(t, err)
	assert.False(t, access.AllowAll)
	assert.True(t, access.IsEmpty())
	assert.False(t, access.AllowsKB("kb-1"))
	assert.False(t, access.AllowsAgent("agent-1"))
	assert.True(t, access.AllowsAgent(types.BuiltinQuickAnswerID), "内置 agent 恒可见")
}

// TestEffectiveAccess_AllMembersGroupCoversEmptyDepartmentViewer 覆盖 T02 AC-2 /
// AC-30：空部门 / 无部门组 / 无显式成员的 viewer 仍属于全员组，可读全员组资源。
func TestEffectiveAccess_AllMembersGroupCoversEmptyDepartmentViewer(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
	ctx := context.Background()

	all, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, all.ID, "kb-all"))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, all.ID, "agent-all"))

	access, err := svc.EffectiveAccess(viewerContext(viewer("empty-dept-user")), viewer("empty-dept-user"))
	require.NoError(t, err)
	assert.True(t, access.AllowsKB("kb-all"))
	assert.True(t, access.AllowsAgent("agent-all"))
	assert.False(t, access.AllowsKB("kb-dept-only"))

	// 无 UserID 的 viewer（如注册中的占位）也命中全员组。
	anonymous, err := svc.EffectiveAccess(viewerContext(viewer("")), viewer(""))
	require.NoError(t, err)
	assert.True(t, anonymous.AllowsKB("kb-all"))
}

// TestEffectiveAccess_MultiGroupUnionPlusUserGrantPlusCreatedResources 覆盖 T02 AC-3/AC-7/AC-13：
// 多组并集 + 个人例外 + 自己创建的资源，三者相加，且不越权。
func TestEffectiveAccess_MultiGroupUnionPlusUserGrantPlusCreatedResources(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	created := &fakeCreatedResourceLister{
		kbIDs:    map[string][]string{"10024|user-1": {"kb-created"}},
		agentIDs: map[string][]string{"10024|user-1": {"agent-created"}},
	}
	svc := newTestPermissionGroupService(repo, created)
	ctx := context.Background()

	deptA, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, deptA.ID, "user-1"))
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, deptA.ID, "kb-a1"))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, deptA.ID, "agent-a1"))

	deptB, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "产品部", "产品部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, deptB.ID, "user-1"))
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, deptB.ID, "kb-b1"))

	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "user-1", types.PermissionResourceKB, "kb-grant"))
	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "user-1", types.PermissionResourceAgent, "agent-grant"))

	access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
	require.NoError(t, err)
	assert.False(t, access.AllowAll)
	for _, kbID := range []string{"kb-a1", "kb-b1", "kb-grant", "kb-created"} {
		assert.True(t, access.AllowsKB(kbID), "应包含 %s", kbID)
	}
	for _, agentID := range []string{"agent-a1", "agent-grant", "agent-created"} {
		assert.True(t, access.AllowsAgent(agentID), "应包含 %s", agentID)
	}
	assert.False(t, access.AllowsKB("kb-not-granted"))
	assert.False(t, access.AllowsAgent("agent-not-granted"))
}

// TestEffectiveAccess_AdminOwnerAndSystemAdminAllowAll 覆盖 T02 AC-4 / D19/D46：
// 系统管理员 / admin / owner 直接 allowAll，不查表。
func TestEffectiveAccess_AdminOwnerAndSystemAdminAllowAll(t *testing.T) {
	// 故意不配置任何组：管理员豁免不应依赖组数据。
	svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})

	cases := []struct {
		name string
		ctx  context.Context
	}{
		{
			name: "admin",
			ctx: viewerContext(types.Caller{
				TenantID: testTenantID, UserID: "admin-1", Role: types.TenantRoleAdmin,
			}),
		},
		{
			name: "owner",
			ctx: viewerContext(types.Caller{
				TenantID: testTenantID, UserID: "owner-1", Role: types.TenantRoleOwner,
			}),
		},
		{name: "system_admin", ctx: systemAdminContext(viewer("sysadmin-1"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			access, err := svc.EffectiveAccess(tc.ctx, types.CallerFromContext(tc.ctx))
			require.NoError(t, err)
			assert.True(t, access.AllowAll)
			assert.True(t, access.AllowsKB("any-kb"))
			assert.True(t, access.AllowsAgent("any-agent"))
		})
	}
}

// TestEffectiveAccess_MachinePrincipalBehavesAsAllMembersViewer 覆盖 T02 AC-4 / D43：
// 机器主体按全员 viewer 处理：只拿全员组资源，不拿个人例外/部门组/创建者资源；
// full-access key（role=owner）仍 allowAll。
func TestEffectiveAccess_MachinePrincipalBehavesAsAllMembersViewer(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	created := &fakeCreatedResourceLister{
		kbIDs: map[string][]string{"10024|im-1": {"kb-created"}},
	}
	svc := newTestPermissionGroupService(repo, created)
	ctx := context.Background()

	all, err := svc.EnsureAllMembersGroup(ctx, testTenantID, testAllMembersName)
	require.NoError(t, err)
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, all.ID, "kb-all"))

	dept, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, dept.ID, "im-1"))
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, dept.ID, "kb-dept"))
	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "im-1", types.PermissionResourceKB, "kb-personal"))

	cases := []struct {
		name          string
		principalType string
	}{
		{name: "im", principalType: types.PrincipalIMUser},
		{name: "embed", principalType: types.PrincipalEmbedVisitor},
		{name: "mcp", principalType: types.PrincipalMCPEndpoint},
		{name: "restricted_api_key", principalType: types.PrincipalAPITenant},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := viewer("im-1")
			ctx := machineContext(tc.principalType, "subject-1", caller)
			access, err := svc.EffectiveAccess(ctx, caller)
			require.NoError(t, err)
			assert.False(t, access.AllowAll)
			assert.True(t, access.AllowsKB("kb-all"), "机器主体必须命中全员组")
			assert.False(t, access.AllowsKB("kb-dept"), "机器主体不得拿部门组资源")
			assert.False(t, access.AllowsKB("kb-personal"), "机器主体不得拿个人例外")
			assert.False(t, access.AllowsKB("kb-created"), "机器主体不得拿创建者资源")
		})
	}

	// full-access key = owner：role 已提升为 owner 时直接 allowAll。
	ownerCtx := machineContext(types.PrincipalAPITenant, "full-key", types.Caller{
		TenantID: testTenantID, UserID: "key-owner", Role: types.TenantRoleOwner,
	})
	access, err := svc.EffectiveAccess(ownerCtx, types.CallerFromContext(ownerCtx))
	require.NoError(t, err)
	assert.True(t, access.AllowAll)
}

// TestEffectiveAccess_MissingResolverFailsClosed 覆盖 T02 AC-5 / D41/H6：
// 解析器缺失或注入失败一律空集，绝不允许回退 allowAll（连管理员也不例外）。
func TestEffectiveAccess_MissingResolverFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		svc  *PermissionGroupService
		ctx  context.Context
	}{
		{
			name: "nil_repo_and_lister_viewer",
			svc:  newTestPermissionGroupService(nil, nil),
			ctx:  viewerContext(viewer("user-1")),
		},
		{
			name: "nil_repo_and_lister_admin",
			svc:  newTestPermissionGroupService(nil, nil),
			ctx:  viewerContext(types.Caller{TenantID: testTenantID, UserID: "admin-1", Role: types.TenantRoleAdmin}),
		},
		{
			name: "nil_lister_only",
			svc:  newTestPermissionGroupService(newFakePermissionGroupRepo(), nil),
			ctx:  viewerContext(viewer("user-1")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			access, err := tc.svc.EffectiveAccess(tc.ctx, types.CallerFromContext(tc.ctx))
			requireAccessError(t, access, err)
			assert.True(t, errors.Is(err, ErrPermissionResolverUnavailable),
				"必须返回 ErrPermissionResolverUnavailable，实际：%v", err)
		})
	}
}

// TestEffectiveAccess_RepositoryErrorFailsClosed 覆盖 T02 AC-5：
// 仓储/创建者查询失败时返回空集 + 错误，不得放行。
func TestEffectiveAccess_RepositoryErrorFailsClosed(t *testing.T) {
	t.Run("repository_error", func(t *testing.T) {
		repo := newFakePermissionGroupRepo()
		repo.err = errors.New("db down")
		svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
		access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
		requireAccessError(t, access, err)
	})

	t.Run("created_lister_error", func(t *testing.T) {
		created := &fakeCreatedResourceLister{err: errors.New("db down")}
		svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), created)
		access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
		requireAccessError(t, access, err)
	})
}

// TestEffectiveAccess_AgentGrantDoesNotExpandKB 覆盖 T02 AC-4 / AC-32（D44）：
// 授 agent 不自动授其引用 KB；agent 与 KB 集合相互独立。
func TestEffectiveAccess_AgentGrantDoesNotExpandKB(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
	ctx := context.Background()

	dept, err := svc.EnsureDepartmentGroup(ctx, testTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, testTenantID, dept.ID, "user-1"))
	require.NoError(t, svc.BindAgent(ctx, testTenantID, dept.ID, "agent-1"))
	// 模拟 agent-1 引用了 kb-agent-ref：服务不得把它并入 KB 集合。
	require.NoError(t, svc.BindKnowledgeBase(ctx, testTenantID, dept.ID, "kb-other"))

	access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
	require.NoError(t, err)
	assert.True(t, access.AllowsAgent("agent-1"))
	assert.False(t, access.AllowsKB("kb-agent-ref"), "agent 授权不得扩展 KB 集合")
	assert.True(t, access.AllowsKB("kb-other"))
}

// TestEffectiveAccess_TenantIsolation 覆盖 T02 租户隔离：别租户的组/授权不得泄露。
func TestEffectiveAccess_TenantIsolation(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
	ctx := context.Background()

	otherDept, err := svc.EnsureDepartmentGroup(ctx, otherTestTenantID, "研发部", "研发部")
	require.NoError(t, err)
	require.NoError(t, svc.AddMember(ctx, otherTestTenantID, otherDept.ID, "user-1"))
	require.NoError(t, svc.BindKnowledgeBase(ctx, otherTestTenantID, otherDept.ID, "kb-other-tenant"))
	require.NoError(t, svc.AddUserGrant(ctx, otherTestTenantID, "user-1", types.PermissionResourceKB, "kb-grant-other"))

	access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
	require.NoError(t, err)
	assert.False(t, access.AllowsKB("kb-other-tenant"))
	assert.False(t, access.AllowsKB("kb-grant-other"))
}

// TestPermissionGroupService_AddUserGrantOnlyAllows 覆盖 T02 AC-5：
// 服务层个人例外只有 allow，非法资源类型（含 deny）一律拒绝。
func TestPermissionGroupService_AddUserGrantOnlyAllows(t *testing.T) {
	repo := newFakePermissionGroupRepo()
	svc := newTestPermissionGroupService(repo, &fakeCreatedResourceLister{})
	ctx := context.Background()

	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "user-1", types.PermissionResourceKB, "kb-1"))
	require.NoError(t, svc.AddUserGrant(ctx, testTenantID, "user-1", types.PermissionResourceAgent, "agent-1"))

	for _, invalid := range []string{"deny", "", "KB", "knowledge_base"} {
		err := svc.AddUserGrant(ctx, testTenantID, "user-1", invalid, "x")
		require.Error(t, err, "资源类型 %q 必须被拒绝", invalid)
		assert.True(t, errors.Is(err, ErrInvalidPermissionResourceType), "实际错误：%v", err)
	}

	access, err := svc.EffectiveAccess(viewerContext(viewer("user-1")), viewer("user-1"))
	require.NoError(t, err)
	assert.True(t, access.AllowsKB("kb-1"))
	assert.True(t, access.AllowsAgent("agent-1"))
}

// TestPermissionGroupService_DoesNotConsultSingleTenantSwitch 覆盖 T02 AC-6 / D41：
// ACL 与 single_tenant 外壳开关解耦。服务实现文件不得读取开关/配置；
// 行为上 viewer 永远按集合过滤（本文件其他用例已实证），
// 不存在「关开关=allowAll」分支。
func TestPermissionGroupService_DoesNotConsultSingleTenantSwitch(t *testing.T) {
	src, err := os.ReadFile("permission_group.go")
	require.NoError(t, err, "permission_group.go 必须存在（T02 实现文件）")

	code := string(src)
	for _, forbidden := range []string{"single_tenant", "SingleTenant", "IsEnabled", "Enabled"} {
		if strings.Contains(code, forbidden) {
			t.Fatalf("permission_group.go 不得引用开关标识 %q：ACL 恒生效（D41）", forbidden)
		}
	}
}

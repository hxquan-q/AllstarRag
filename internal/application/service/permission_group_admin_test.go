package service

// T05 票级测试：权限组管理端服务的租户隔离、幂等覆盖、审计与约束。
// 全部使用内存 fake 仓储 + 内存审计记录，不依赖 DB；真实 SQLite/PG 行为
// 另见 repository/permission_group_admin_test.go（PG 并发留 T06）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// adminTestTenantID / adminOtherTenantID 与 feature 口径一致：主空间 10024。
const (
	adminTestTenantID  = uint64(10024)
	adminOtherTenantID = uint64(10022)
)

// adminFakeRepo 只实现管理端服务实际调用到的方法；未覆盖的接口方法由嵌入的
// 接口占位（调用会 panic，正好暴露意外路径）。集合用 map 存储，天然去重。
type adminFakeRepo struct {
	interfaces.PermissionGroupAdminRepository
	groups  map[string]*types.PermissionGroup
	members map[string]map[string]struct{}
	agents  map[string]map[string]struct{}
	kbs     map[string]map[string]struct{}
	grants  map[string]map[string]struct{} // key: "<tenantID>/<userID>"
	nextID  int

	// 存在性校验（M4）的缺省行为：入参全部视为属于当前租户；
	// 用例把 ID 放进 missing* 即可模拟「不存在或跨租户」。
	// existenceQueries 记录实际查询过的 ID，用于断言内置 agent 不查库。
	missingUsers     map[string]struct{}
	missingAgents    map[string]struct{}
	missingKBs       map[string]struct{}
	existenceQueries []string
}

func newAdminFakeRepo() *adminFakeRepo {
	return &adminFakeRepo{
		groups:        map[string]*types.PermissionGroup{},
		members:       map[string]map[string]struct{}{},
		agents:        map[string]map[string]struct{}{},
		kbs:           map[string]map[string]struct{}{},
		grants:        map[string]map[string]struct{}{},
		missingUsers:  map[string]struct{}{},
		missingAgents: map[string]struct{}{},
		missingKBs:    map[string]struct{}{},
	}
}

// existingIDs 是 ListExisting* 的共享实现：返回 ids 中不在 missing 里的项。
func (f *adminFakeRepo) existingIDs(ids []string, missing map[string]struct{}) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, absent := missing[id]; absent {
			continue
		}
		out = append(out, id)
	}
	return out
}

func (f *adminFakeRepo) recordExistenceQuery(kind string, ids []string) {
	sorted := append([]string{}, ids...)
	sort.Strings(sorted)
	f.existenceQueries = append(f.existenceQueries, kind+":"+strings.Join(sorted, ","))
}

func (f *adminFakeRepo) ListExistingUserIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	f.recordExistenceQuery("user", ids)
	return f.existingIDs(ids, f.missingUsers), nil
}

func (f *adminFakeRepo) ListExistingAgentIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	f.recordExistenceQuery("agent", ids)
	return f.existingIDs(ids, f.missingAgents), nil
}

func (f *adminFakeRepo) ListExistingKnowledgeBaseIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	f.recordExistenceQuery("kb", ids)
	return f.existingIDs(ids, f.missingKBs), nil
}

func (f *adminFakeRepo) seedGroup(
	tenantID uint64, name, departmentKey string, allMembers bool,
) *types.PermissionGroup {
	f.nextID++
	group := &types.PermissionGroup{
		ID:            fmt.Sprintf("group-%d", f.nextID),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
		IsAllMembers:  allMembers,
	}
	f.groups[group.ID] = group
	return group
}

func (f *adminFakeRepo) ownedGroup(tenantID uint64, groupID string) (*types.PermissionGroup, error) {
	group, ok := f.groups[groupID]
	if !ok || group.TenantID != tenantID {
		return nil, repository.ErrPermissionGroupNotFound
	}
	return group, nil
}

func (f *adminFakeRepo) ListGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	ids := make([]string, 0, len(f.groups))
	for id := range f.groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]*types.PermissionGroup, 0, len(ids))
	for _, id := range ids {
		if f.groups[id].TenantID == tenantID {
			out = append(out, f.groups[id])
		}
	}
	return out, nil
}

func (f *adminFakeRepo) CreateDepartmentGroup(
	_ context.Context, tenantID uint64, name, departmentKey string,
) (*types.PermissionGroup, error) {
	departmentKey = strings.TrimSpace(departmentKey)
	if departmentKey == "" {
		return nil, repository.ErrDepartmentKeyRequired
	}
	for _, group := range f.groups {
		if group.TenantID == tenantID && !group.IsAllMembers &&
			group.DepartmentKey == departmentKey {
			return nil, repository.ErrPermissionGroupAlreadyExists
		}
	}
	return f.seedGroup(tenantID, name, departmentKey, false), nil
}

func (f *adminFakeRepo) CreateAllMembersGroup(
	_ context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	for _, group := range f.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			return nil, repository.ErrPermissionGroupAlreadyExists
		}
	}
	return f.seedGroup(tenantID, name, "", true), nil
}

func (f *adminFakeRepo) GetGroupByID(
	_ context.Context, groupID string,
) (*types.PermissionGroup, error) {
	group, ok := f.groups[groupID]
	if !ok {
		return nil, repository.ErrPermissionGroupNotFound
	}
	return group, nil
}

func (f *adminFakeRepo) RenameGroup(
	_ context.Context, tenantID uint64, groupID, name string,
) error {
	group, err := f.ownedGroup(tenantID, groupID)
	if err != nil {
		return err
	}
	group.Name = name
	return nil
}

func (f *adminFakeRepo) DeleteGroup(_ context.Context, tenantID uint64, groupID string) error {
	if _, err := f.ownedGroup(tenantID, groupID); err != nil {
		return err
	}
	delete(f.groups, groupID)
	delete(f.members, groupID)
	delete(f.agents, groupID)
	delete(f.kbs, groupID)
	return nil
}

func (f *adminFakeRepo) ListMemberIDs(
	_ context.Context, _ uint64, groupID string,
) ([]string, error) {
	return adminSortedKeys(f.members[groupID]), nil
}

func (f *adminFakeRepo) ReplaceMembers(
	_ context.Context, tenantID uint64, groupID string, userIDs []string,
) error {
	if _, err := f.ownedGroup(tenantID, groupID); err != nil {
		return err
	}
	f.members[groupID] = toSet(userIDs)
	return nil
}

func (f *adminFakeRepo) ReplaceAgents(
	_ context.Context, tenantID uint64, groupID string, agentIDs []string,
) error {
	if _, err := f.ownedGroup(tenantID, groupID); err != nil {
		return err
	}
	f.agents[groupID] = toSet(agentIDs)
	return nil
}

func (f *adminFakeRepo) ReplaceKnowledgeBases(
	_ context.Context, tenantID uint64, groupID string, kbIDs []string,
) error {
	if _, err := f.ownedGroup(tenantID, groupID); err != nil {
		return err
	}
	f.kbs[groupID] = toSet(kbIDs)
	return nil
}

func (f *adminFakeRepo) ListAgentIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	return f.listChildren(f.agents, tenantID, groupIDs), nil
}

func (f *adminFakeRepo) ListKnowledgeBaseIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	return f.listChildren(f.kbs, tenantID, groupIDs), nil
}

func (f *adminFakeRepo) listChildren(
	store map[string]map[string]struct{}, tenantID uint64, groupIDs []string,
) []string {
	seen := map[string]struct{}{}
	for _, groupID := range groupIDs {
		group, ok := f.groups[groupID]
		if !ok || group.TenantID != tenantID {
			continue
		}
		for id := range store[groupID] {
			seen[id] = struct{}{}
		}
	}
	return adminSortedKeys(seen)
}

func (f *adminFakeRepo) grantKey(tenantID uint64, userID string) string {
	return fmt.Sprintf("%d/%s", tenantID, userID)
}

func (f *adminFakeRepo) ListUserGrants(
	_ context.Context, tenantID uint64, userID string,
) ([]types.PermissionGrantRef, error) {
	grantSet := f.grants[f.grantKey(tenantID, userID)]
	keys := adminSortedKeys(grantSet)
	grants := make([]types.PermissionGrantRef, 0, len(keys))
	for _, key := range keys {
		parts := strings.SplitN(key, ":", 2)
		grants = append(grants, types.PermissionGrantRef{
			ResourceType: parts[0],
			ResourceID:   parts[1],
		})
	}
	return grants, nil
}

func (f *adminFakeRepo) ReplaceUserGrants(
	_ context.Context, tenantID uint64, userID string, grants []types.PermissionGrantRef,
) error {
	set := make(map[string]struct{}, len(grants))
	for _, grant := range grants {
		set[grant.ResourceType+":"+grant.ResourceID] = struct{}{}
	}
	f.grants[f.grantKey(tenantID, userID)] = set
	return nil
}

func toSet(ids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func adminSortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// recordingAuditLog 只实现 Log；其余审计方法用嵌入接口占位。
type recordingAuditLog struct {
	interfaces.AuditLogService
	entries []*types.AuditLog
	err     error
}

func (r *recordingAuditLog) Log(_ context.Context, entry *types.AuditLog) error {
	if r.err != nil {
		return r.err
	}
	r.entries = append(r.entries, entry)
	return nil
}

func newAdminTestService(t *testing.T) (
	*PermissionGroupAdminService, *adminFakeRepo, *recordingAuditLog,
) {
	t.Helper()
	repo := newAdminFakeRepo()
	audit := &recordingAuditLog{}
	return NewPermissionGroupAdminService(repo, audit), repo, audit
}

func adminTestContext(userID string) context.Context {
	return context.WithValue(context.Background(), types.UserIDContextKey, userID)
}

func decodeAuditDetails(t *testing.T, entry *types.AuditLog) map[string]any {
	t.Helper()
	var details map[string]any
	require.NoError(t, json.Unmarshal([]byte(entry.Details), &details))
	return details
}

func detailStrings(t *testing.T, details map[string]any, key string) []string {
	t.Helper()
	raw, ok := details[key]
	require.True(t, ok, "audit details missing key %q: %#v", key, details)
	values, ok := raw.([]any)
	require.True(t, ok, "audit details %q must be an array: %#v", key, raw)
	out := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		require.True(t, ok)
		out = append(out, s)
	}
	return out
}

// TestPermissionGroupAdminCreateReturnsEffectiveDetail 覆盖 AC-8.3 响应契约：
// 建组返回完整详情，三个集合非 nil、空集为 []。
func TestPermissionGroupAdminCreateReturnsEffectiveDetail(t *testing.T) {
	svc, _, _ := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")

	detail, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name:          "人力部",
		DepartmentKey: "dept-hr",
	})
	require.NoError(t, err)
	require.NotEmpty(t, detail.ID)
	assert.Equal(t, "人力部", detail.Name)
	assert.Equal(t, "dept-hr", detail.DepartmentKey)
	assert.False(t, detail.IsAllMembers)
	assert.Equal(t, []string{}, detail.MemberIDs)
	assert.Equal(t, []string{}, detail.AgentIDs)
	assert.Equal(t, []string{}, detail.KnowledgeBaseIDs)
	assert.Equal(t, 0, detail.MemberCount)

	all, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name:         "全员",
		IsAllMembers: true,
	})
	require.NoError(t, err)
	assert.True(t, all.IsAllMembers)
	assert.Empty(t, all.DepartmentKey)
	assert.Equal(t, []string{}, all.MemberIDs, "全员组成员动态展开，member_ids 恒为空")

	// 写后读一致：GET 详情与写操作返回值完全一致。
	got, err := svc.GetGroup(ctx, adminTestTenantID, all.ID)
	require.NoError(t, err)
	assert.Equal(t, all, got)
}

// TestPermissionGroupAdminRejectsCrossTenantGroup 覆盖 AC-8.5：
// 外部 groupID 属于他租户时，所有 :id 操作按不存在处理且不改数据。
func TestPermissionGroupAdminRejectsCrossTenantGroup(t *testing.T) {
	svc, repo, audit := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")

	foreign := repo.seedGroup(adminOtherTenantID, "他租户部门", "dept-other", false)
	repo.members[foreign.ID] = toSet([]string{"u-foreign"})
	repo.agents[foreign.ID] = toSet([]string{"agent-foreign"})
	repo.kbs[foreign.ID] = toSet([]string{"kb-foreign"})

	_, err := svc.GetGroup(ctx, adminTestTenantID, foreign.ID)
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)

	_, err = svc.RenameGroup(ctx, adminTestTenantID, foreign.ID, "被改名")
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)
	assert.Equal(t, "他租户部门", repo.groups[foreign.ID].Name)

	err = svc.DeleteGroup(ctx, adminTestTenantID, foreign.ID)
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)
	require.NotNil(t, repo.groups[foreign.ID], "跨租户删除必须不生效")

	_, err = svc.ReplaceMembers(ctx, adminTestTenantID, foreign.ID, []string{"u-evil"})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)
	assert.Equal(t, []string{"u-foreign"}, adminSortedKeys(repo.members[foreign.ID]))

	_, err = svc.ReplaceAgents(ctx, adminTestTenantID, foreign.ID, []string{"agent-evil"})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)
	assert.Equal(t, []string{"agent-foreign"}, adminSortedKeys(repo.agents[foreign.ID]))

	_, err = svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, foreign.ID, []string{"kb-evil"})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)
	assert.Equal(t, []string{"kb-foreign"}, adminSortedKeys(repo.kbs[foreign.ID]))

	_, err = svc.GetGroup(ctx, adminTestTenantID, "no-such-group")
	assert.ErrorIs(t, err, ErrAdminPermissionGroupNotFound)

	assert.Empty(t, audit.entries, "失败的跨租户操作不得写审计")

	// 同租户 sanity：同一组用正确租户可以读到并修改。
	own, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "本租户部门", DepartmentKey: "dept-own",
	})
	require.NoError(t, err)
	_, err = svc.RenameGroup(ctx, adminTestTenantID, own.ID, "本租户部门-改")
	require.NoError(t, err)
	assert.Equal(t, "本租户部门-改", repo.groups[own.ID].Name)
}

// TestPermissionGroupAdminBulkReplaceIsIdempotent 覆盖 AC-8.3：四个集合连续
// 覆盖两次结果一致，集合内去重，换成新集合会移除旧项。
func TestPermissionGroupAdminBulkReplaceIsIdempotent(t *testing.T) {
	svc, repo, _ := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")
	group, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "部门A", DepartmentKey: "dept-a",
	})
	require.NoError(t, err)

	members := []string{"u2", "u1", "u1", " u2 "}
	first, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, members)
	require.NoError(t, err)
	second, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, members)
	require.NoError(t, err)
	assert.Equal(t, []string{"u1", "u2"}, first.MemberIDs)
	assert.Equal(t, first.MemberIDs, second.MemberIDs)
	assert.Len(t, repo.members[group.ID], 2, "重复 ID 不得产生重复行")
	assert.Equal(t, 2, second.MemberCount)

	agents := []string{"agent-b", "agent-a", "agent-a"}
	a1, err := svc.ReplaceAgents(ctx, adminTestTenantID, group.ID, agents)
	require.NoError(t, err)
	a2, err := svc.ReplaceAgents(ctx, adminTestTenantID, group.ID, agents)
	require.NoError(t, err)
	assert.Equal(t, []string{"agent-a", "agent-b"}, a1.AgentIDs)
	assert.Equal(t, a1.AgentIDs, a2.AgentIDs)
	assert.Len(t, repo.agents[group.ID], 2)

	kbs := []string{"kb-b", "kb-a", "kb-b"}
	k1, err := svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID, kbs)
	require.NoError(t, err)
	k2, err := svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID, kbs)
	require.NoError(t, err)
	assert.Equal(t, []string{"kb-a", "kb-b"}, k1.KnowledgeBaseIDs)
	assert.Equal(t, k1.KnowledgeBaseIDs, k2.KnowledgeBaseIDs)
	assert.Len(t, repo.kbs[group.ID], 2)

	grants := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-a"},
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
	}
	g1, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u1", grants)
	require.NoError(t, err)
	g2, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u1", grants)
	require.NoError(t, err)
	assert.Equal(t, g1, g2)
	assert.Len(t, g1, 2, "同一 (resource_type, resource_id) 只能一行")
	assert.Len(t, repo.grants[repo.grantKey(adminTestTenantID, "u1")], 2)

	// 新集合生效后旧项被移除。
	replaced, err := svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u3"})
	require.NoError(t, err)
	assert.Equal(t, []string{"u3"}, replaced.MemberIDs)
	assert.Len(t, repo.members[group.ID], 1)
	assert.Equal(t, []string{"u3"}, adminSortedKeys(repo.members[group.ID]))
}

// TestPermissionGroupAdminWritesAuditForEveryMutation 覆盖 AC-8.4：7 类写操作
// 各写一条审计，字段含操作人、租户、组/用户、action、added/removed。
func TestPermissionGroupAdminWritesAuditForEveryMutation(t *testing.T) {
	svc, _, audit := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")

	group, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "人力部", DepartmentKey: "dept-hr",
	})
	require.NoError(t, err)
	_, err = svc.RenameGroup(ctx, adminTestTenantID, group.ID, "人力部新")
	require.NoError(t, err)
	_, err = svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u1", "u2"})
	require.NoError(t, err)
	_, err = svc.ReplaceMembers(ctx, adminTestTenantID, group.ID, []string{"u2", "u3"})
	require.NoError(t, err)
	_, err = svc.ReplaceAgents(ctx, adminTestTenantID, group.ID, []string{"agent-a"})
	require.NoError(t, err)
	_, err = svc.ReplaceKnowledgeBases(ctx, adminTestTenantID, group.ID, []string{"kb-a"})
	require.NoError(t, err)
	_, err = svc.ReplaceUserGrants(ctx, adminTestTenantID, "u1", []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-a"},
	})
	require.NoError(t, err)
	require.NoError(t, svc.DeleteGroup(ctx, adminTestTenantID, group.ID))

	require.Len(t, audit.entries, 8, "created/renamed/members×2/agents/kbs/grants/deleted")
	wantActions := []types.AuditAction{
		types.AuditActionPermissionGroupCreated,
		types.AuditActionPermissionGroupRenamed,
		types.AuditActionPermissionGroupMembersReplaced,
		types.AuditActionPermissionGroupMembersReplaced,
		types.AuditActionPermissionGroupAgentsReplaced,
		types.AuditActionPermissionGroupKBsReplaced,
		types.AuditActionPermissionUserGrantsReplaced,
		types.AuditActionPermissionGroupDeleted,
	}
	for i, want := range wantActions {
		entry := audit.entries[i]
		assert.Equal(t, want, entry.Action, "audit entry %d", i)
		assert.Equal(t, adminTestTenantID, entry.TenantID)
		assert.Equal(t, "sysadmin-1", entry.ActorUserID, "审计必须记录操作人")
		assert.Equal(t, "system_admin", entry.ActorRole)
		assert.Equal(t, types.AuditOutcomeSuccess, entry.Outcome)
	}

	created := decodeAuditDetails(t, audit.entries[0])
	assert.Equal(t, group.ID, created["group_id"])
	assert.Equal(t, "人力部", created["name"])
	assert.Equal(t, "dept-hr", created["department_key"])
	assert.Equal(t, false, created["is_all_members"])

	renamed := decodeAuditDetails(t, audit.entries[1])
	assert.Equal(t, "人力部", renamed["old_name"])
	assert.Equal(t, "人力部新", renamed["new_name"])

	assert.Equal(t, []string{"u1", "u2"}, detailStrings(t, decodeAuditDetails(t, audit.entries[2]), "added"))
	assert.Equal(t, []string{}, detailStrings(t, decodeAuditDetails(t, audit.entries[2]), "removed"))

	secondMembers := decodeAuditDetails(t, audit.entries[3])
	assert.Equal(t, []string{"u3"}, detailStrings(t, secondMembers, "added"))
	assert.Equal(t, []string{"u1"}, detailStrings(t, secondMembers, "removed"))

	agents := decodeAuditDetails(t, audit.entries[4])
	assert.Equal(t, group.ID, agents["group_id"])
	assert.Equal(t, []string{"agent-a"}, detailStrings(t, agents, "added"))

	kbs := decodeAuditDetails(t, audit.entries[5])
	assert.Equal(t, []string{"kb-a"}, detailStrings(t, kbs, "added"))

	grantsEntry := audit.entries[6]
	assert.Equal(t, "user", grantsEntry.ScopeType)
	assert.Equal(t, "u1", grantsEntry.ScopeID)
	grants := decodeAuditDetails(t, grantsEntry)
	assert.Equal(t, "u1", grants["user_id"])
	assert.Equal(t, []string{"agent:agent-a", "kb:kb-a"}, detailStrings(t, grants, "added"))

	deleted := decodeAuditDetails(t, audit.entries[7])
	assert.Equal(t, group.ID, deleted["group_id"])
}

// TestPermissionGroupAdminConstraints 覆盖票内约束：全员组不可删/不可写显式
// 成员；建组类型二选一；重名与空名拒绝。
func TestPermissionGroupAdminConstraints(t *testing.T) {
	svc, _, _ := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")

	_, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "混用", DepartmentKey: "dept-x", IsAllMembers: true,
	})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupInvalid, "department_key 与 is_all_members 不能同时提供")

	_, err = svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{Name: "空类型"})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	_, err = svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "   ", DepartmentKey: "dept-x",
	})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupInvalid, "空名拒绝")

	dept, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "部门", DepartmentKey: "dept-dup",
	})
	require.NoError(t, err)
	_, err = svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "部门重复", DepartmentKey: "dept-dup",
	})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupExists)

	_, err = svc.RenameGroup(ctx, adminTestTenantID, dept.ID, "  ")
	assert.ErrorIs(t, err, ErrAdminPermissionGroupInvalid)

	all, err := svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "全员", IsAllMembers: true,
	})
	require.NoError(t, err)
	_, err = svc.CreateGroup(ctx, adminTestTenantID, CreatePermissionGroupInput{
		Name: "全员2", IsAllMembers: true,
	})
	assert.ErrorIs(t, err, ErrAdminPermissionGroupExists, "每租户仅一个全员组")

	err = svc.DeleteGroup(ctx, adminTestTenantID, all.ID)
	assert.ErrorIs(t, err, ErrAdminAllMembersImmutable)

	_, err = svc.ReplaceMembers(ctx, adminTestTenantID, all.ID, []string{"u1"})
	assert.ErrorIs(t, err, ErrAdminAllMembersImmutable)
}

// TestPermissionGroupAdminUserGrantsOnlyAllow 覆盖 AC-8 个人例外：
// 只接受 kb/agent，非法 resource_type 一律拒绝；结构上不存在 deny/effect。
func TestPermissionGroupAdminUserGrantsOnlyAllow(t *testing.T) {
	svc, _, _ := newAdminTestService(t)
	ctx := adminTestContext("sysadmin-1")

	for _, resourceType := range []string{"", "deny", "KB", "Agent", "org", "effect"} {
		_, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u1", []types.PermissionGrantRef{
			{ResourceType: resourceType, ResourceID: "x"},
		})
		assert.Truef(t, errors.Is(err, ErrAdminPermissionGroupInvalid),
			"resource_type %q must be rejected, got %v", resourceType, err)
	}

	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u1", []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-b"},
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-b"},
	})
	require.NoError(t, err)
	assert.Equal(t, []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-b"},
	}, grants)

	got, err := svc.GetUserGrants(ctx, adminTestTenantID, "u1")
	require.NoError(t, err)
	assert.Equal(t, grants, got)

	// 结构断言：个人例外只有 (resource_type, resource_id)，没有 deny/effect 字段。
	refType := reflect.TypeOf(types.PermissionGrantRef{})
	require.Equal(t, 2, refType.NumField())
	assert.Equal(t, "ResourceType", refType.Field(0).Name)
	assert.Equal(t, "ResourceID", refType.Field(1).Name)
}

// detailFailingRepo 让 buildDetail 的第一步读成员失败，用于验证
// 「审计先于 buildDetail」的修复：变更已落库时不能因为回读详情失败而丢审计。
type detailFailingRepo struct {
	*adminFakeRepo
}

func (detailFailingRepo) ListMemberIDs(
	context.Context, uint64, string,
) ([]string, error) {
	return nil, errors.New("detail read failed")
}

// TestPermissionGroupAdminAuditsBeforeBuildDetailFailure 覆盖 REVIEW-FIX O1：
// 建组落库后 buildDetail 失败，业务返回错误，但审计必须已经写入。
func TestPermissionGroupAdminAuditsBeforeBuildDetailFailure(t *testing.T) {
	repo := newAdminFakeRepo()
	audit := &recordingAuditLog{}
	svc := NewPermissionGroupAdminService(detailFailingRepo{repo}, audit)

	_, err := svc.CreateGroup(adminTestContext("sysadmin-1"), adminTestTenantID,
		CreatePermissionGroupInput{Name: "人力部", DepartmentKey: "dept-hr"})
	require.Error(t, err, "detail 读取失败必须上抛")

	require.Len(t, audit.entries, 1, "变更已落库，审计不能因 detail 失败而丢失")
	assert.Equal(t, types.AuditActionPermissionGroupCreated, audit.entries[0].Action)
	assert.Equal(t, adminTestTenantID, audit.entries[0].TenantID)
}

// TestPermissionGroupAdminUserGrantAuditTargetsUser 覆盖 REVIEW-FIX O3：
// 个人例外审计必须带 TargetUserID，便于按被授权用户检索。
func TestPermissionGroupAdminUserGrantAuditTargetsUser(t *testing.T) {
	svc, _, audit := newAdminTestService(t)
	_, err := svc.ReplaceUserGrants(adminTestContext("sysadmin-1"), adminTestTenantID, "user-42",
		[]types.PermissionGrantRef{{ResourceType: types.PermissionResourceKB, ResourceID: "kb-1"}})
	require.NoError(t, err)

	require.Len(t, audit.entries, 1)
	entry := audit.entries[0]
	assert.Equal(t, types.AuditActionPermissionUserGrantsReplaced, entry.Action)
	assert.Equal(t, "user-42", entry.TargetUserID)
	assert.Equal(t, "user", entry.ScopeType)
	assert.Equal(t, "user-42", entry.ScopeID)
}

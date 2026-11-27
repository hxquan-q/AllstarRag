package handler

// T05 票级测试：handler 二次校验、租户上下文、响应契约与约束错误码。
// 路由守卫的用例在 router/permission_group_guard_test.go；这里直接调用
// handler 方法，证明即使绕过守卫，SystemAdminContextKey=false 也会被挡住。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pgHandlerFakeRepo struct {
	interfaces.PermissionGroupAdminRepository
	groups  map[string]*types.PermissionGroup
	members map[string][]string
	agents  map[string][]string
	kbs     map[string][]string
	grants  map[string][]types.PermissionGrantRef
	// M4：默认入参全部存在；用例把 ID 放进 missing* 模拟不存在/跨租户。
	missingUsers  map[string]struct{}
	missingAgents map[string]struct{}
	missingKBs    map[string]struct{}
}

func newPGHandlerFakeRepo() *pgHandlerFakeRepo {
	return &pgHandlerFakeRepo{
		groups:        map[string]*types.PermissionGroup{},
		members:       map[string][]string{},
		agents:        map[string][]string{},
		kbs:           map[string][]string{},
		grants:        map[string][]types.PermissionGrantRef{},
		missingUsers:  map[string]struct{}{},
		missingAgents: map[string]struct{}{},
		missingKBs:    map[string]struct{}{},
	}
}

func (f *pgHandlerFakeRepo) existing(ids []string, missing map[string]struct{}) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, absent := missing[id]; !absent {
			out = append(out, id)
		}
	}
	return out
}

func (f *pgHandlerFakeRepo) ListExistingUserIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	return f.existing(ids, f.missingUsers), nil
}

func (f *pgHandlerFakeRepo) ListExistingAgentIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	return f.existing(ids, f.missingAgents), nil
}

func (f *pgHandlerFakeRepo) ListExistingKnowledgeBaseIDs(
	_ context.Context, _ uint64, ids []string,
) ([]string, error) {
	return f.existing(ids, f.missingKBs), nil
}

func (f *pgHandlerFakeRepo) CreateDepartmentGroup(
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
	group := &types.PermissionGroup{
		ID:            "g-" + departmentKey,
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
	}
	f.groups[group.ID] = group
	return group, nil
}

func (f *pgHandlerFakeRepo) CreateAllMembersGroup(
	_ context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	for _, group := range f.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			return nil, repository.ErrPermissionGroupAlreadyExists
		}
	}
	group := &types.PermissionGroup{
		ID:           "g-all-" + name,
		TenantID:     tenantID,
		Name:         name,
		IsAllMembers: true,
	}
	f.groups[group.ID] = group
	return group, nil
}

func (f *pgHandlerFakeRepo) seed(group *types.PermissionGroup) *types.PermissionGroup {
	f.groups[group.ID] = group
	return group
}

func (f *pgHandlerFakeRepo) owned(tenantID uint64, groupID string) (*types.PermissionGroup, error) {
	group, ok := f.groups[groupID]
	if !ok || group.TenantID != tenantID {
		return nil, repository.ErrPermissionGroupNotFound
	}
	return group, nil
}

func (f *pgHandlerFakeRepo) GetGroupByID(
	_ context.Context, groupID string,
) (*types.PermissionGroup, error) {
	group, ok := f.groups[groupID]
	if !ok {
		return nil, repository.ErrPermissionGroupNotFound
	}
	return group, nil
}

func (f *pgHandlerFakeRepo) ListMemberIDs(
	_ context.Context, _ uint64, groupID string,
) ([]string, error) {
	ids := append([]string{}, f.members[groupID]...)
	sort.Strings(ids)
	return ids, nil
}

func (f *pgHandlerFakeRepo) ReplaceMembers(
	_ context.Context, tenantID uint64, groupID string, userIDs []string,
) error {
	if _, err := f.owned(tenantID, groupID); err != nil {
		return err
	}
	ids := append([]string{}, userIDs...)
	sort.Strings(ids)
	f.members[groupID] = ids
	return nil
}

func (f *pgHandlerFakeRepo) ReplaceAgents(
	_ context.Context, tenantID uint64, groupID string, agentIDs []string,
) error {
	if _, err := f.owned(tenantID, groupID); err != nil {
		return err
	}
	ids := append([]string{}, agentIDs...)
	sort.Strings(ids)
	f.agents[groupID] = ids
	return nil
}

func (f *pgHandlerFakeRepo) ReplaceKnowledgeBases(
	_ context.Context, tenantID uint64, groupID string, kbIDs []string,
) error {
	if _, err := f.owned(tenantID, groupID); err != nil {
		return err
	}
	ids := append([]string{}, kbIDs...)
	sort.Strings(ids)
	f.kbs[groupID] = ids
	return nil
}

func (f *pgHandlerFakeRepo) ListUserGrants(
	_ context.Context, tenantID uint64, userID string,
) ([]types.PermissionGrantRef, error) {
	key := fmt.Sprintf("%d/%s", tenantID, userID)
	return append([]types.PermissionGrantRef{}, f.grants[key]...), nil
}

func (f *pgHandlerFakeRepo) ReplaceUserGrants(
	_ context.Context, tenantID uint64, userID string, grants []types.PermissionGrantRef,
) error {
	key := fmt.Sprintf("%d/%s", tenantID, userID)
	f.grants[key] = append([]types.PermissionGrantRef{}, grants...)
	return nil
}

func (f *pgHandlerFakeRepo) ListAgentIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	return f.children(f.agents, tenantID, groupIDs), nil
}

func (f *pgHandlerFakeRepo) ListKnowledgeBaseIDsByGroups(
	_ context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	return f.children(f.kbs, tenantID, groupIDs), nil
}

func (f *pgHandlerFakeRepo) children(
	store map[string][]string, tenantID uint64, groupIDs []string,
) []string {
	seen := map[string]struct{}{}
	for _, groupID := range groupIDs {
		group, ok := f.groups[groupID]
		if !ok || group.TenantID != tenantID {
			continue
		}
		for _, id := range store[groupID] {
			seen[id] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (f *pgHandlerFakeRepo) RenameGroup(
	_ context.Context, tenantID uint64, groupID, name string,
) error {
	group, err := f.owned(tenantID, groupID)
	if err != nil {
		return err
	}
	group.Name = name
	return nil
}

func (f *pgHandlerFakeRepo) DeleteGroup(_ context.Context, tenantID uint64, groupID string) error {
	if _, err := f.owned(tenantID, groupID); err != nil {
		return err
	}
	delete(f.groups, groupID)
	delete(f.members, groupID)
	delete(f.agents, groupID)
	delete(f.kbs, groupID)
	return nil
}

type pgHandlerSession struct {
	tenantID    uint64
	userID      string
	systemAdmin bool
}

func newPGHandlerTestContext(
	method, target, body string, session pgHandlerSession, groupID string,
) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := req.Context()
	if session.tenantID != 0 {
		ctx = context.WithValue(ctx, types.TenantIDContextKey, session.tenantID)
	}
	ctx = context.WithValue(ctx, types.UserIDContextKey, session.userID)
	ctx = context.WithValue(ctx, types.SystemAdminContextKey, session.systemAdmin)
	c.Request = req.WithContext(ctx)
	if groupID != "" {
		c.Params = gin.Params{{Key: "id", Value: groupID}}
	}
	return c, recorder
}

func newPGHandlerTestService(repo *pgHandlerFakeRepo) *PermissionGroupHandler {
	// M8：服务层不再容忍 nil 审计，DI 保证非 nil；测试同样注入记录器。
	return NewPermissionGroupHandler(
		service.NewPermissionGroupAdminService(repo, &capturingAuditService{}))
}

// TestPermissionGroupHandlerSecondCheckRejectsNonSystemAdmin 覆盖票内 AC-8.2：
// 不经过路由守卫、直接调用 handler，非系统管理员仍必须 403。handler 用 nil
// 服务构造，任何漏掉二次校验的分支都会 panic 而不是静默通过。
func TestPermissionGroupHandlerSecondCheckRejectsNonSystemAdmin(t *testing.T) {
	h := NewPermissionGroupHandler(nil)
	session := pgHandlerSession{tenantID: 10024, userID: "u-owner", systemAdmin: false}
	cases := []struct {
		name string
		call func(*gin.Context)
	}{
		{"create", h.CreateGroup},
		{"rename", h.RenameGroup},
		{"delete", h.DeleteGroup},
		{"replace_members", h.ReplaceMembers},
		{"replace_agents", h.ReplaceAgents},
		{"replace_knowledge_bases", h.ReplaceKnowledgeBases},
		{"replace_user_grants", h.ReplaceUserGrants},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newPGHandlerTestContext(
				http.MethodPost, "/api/v1/system/admin/permission-groups/g1",
				"{}", session, "g1",
			)
			tc.call(c)
			assert.Equal(t, http.StatusForbidden, w.Code,
				"handler must re-check system admin without relying on route guard")
			assert.Contains(t, w.Body.String(), "需要系统管理员权限")
		})
	}
}

// TestPermissionGroupHandlerRequiresTenantContext 覆盖租户上下文必填：
// 系统管理员但缺当前空间 → 400，且不落业务逻辑。
func TestPermissionGroupHandlerRequiresTenantContext(t *testing.T) {
	h := NewPermissionGroupHandler(nil)
	session := pgHandlerSession{tenantID: 0, userID: "sysadmin-1", systemAdmin: true}
	cases := []struct {
		name string
		call func(*gin.Context)
	}{
		{"create", h.CreateGroup},
		{"rename", h.RenameGroup},
		{"delete", h.DeleteGroup},
		{"replace_members", h.ReplaceMembers},
		{"replace_agents", h.ReplaceAgents},
		{"replace_knowledge_bases", h.ReplaceKnowledgeBases},
		{"replace_user_grants", h.ReplaceUserGrants},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newPGHandlerTestContext(
				http.MethodPost, "/api/v1/system/admin/permission-groups/g1",
				"{}", session, "g1",
			)
			tc.call(c)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "请求缺少租户信息，请重新登录")
		})
	}
}

// TestPermissionGroupHandlerWriteReturnsEffectiveDetail 覆盖 AC-8.3 响应契约：
// 批量覆盖接口返回生效后的组详情（成员/绑定齐全）。
func TestPermissionGroupHandlerWriteReturnsEffectiveDetail(t *testing.T) {
	repo := newPGHandlerFakeRepo()
	repo.seed(&types.PermissionGroup{ID: "g-own", TenantID: 10024, Name: "部门A"})
	h := newPGHandlerTestService(repo)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(
		http.MethodPut, "/api/v1/system/admin/permission-groups/g-own/members",
		`{"member_ids":["u2","u1"]}`, session, "g-own",
	)
	h.ReplaceMembers(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var detail service.PermissionGroupDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &detail))
	assert.Equal(t, "g-own", detail.ID)
	assert.Equal(t, []string{"u1", "u2"}, detail.MemberIDs)
	assert.Equal(t, 2, detail.MemberCount)

	// 绑定 agent / KB 后，返回的仍是完整生效集合。
	repo.agents["g-own"] = []string{"agent-a"}
	repo.kbs["g-own"] = []string{"kb-a"}
	c, w = newPGHandlerTestContext(
		http.MethodPut, "/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":["agent-a"]}`, session, "g-own",
	)
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &detail))
	assert.Equal(t, []string{"agent-a"}, detail.AgentIDs)
	assert.Equal(t, []string{"kb-a"}, detail.KnowledgeBaseIDs)
	assert.Equal(t, []string{"u1", "u2"}, detail.MemberIDs)
}

// TestPermissionGroupHandlerUserGrantsContract 覆盖 AC-8.3 响应契约中的个人例外：
// PUT /user-grants 返回生效后的 {user_id, grants}，连续两次结果一致。
func TestPermissionGroupHandlerUserGrantsContract(t *testing.T) {
	repo := newPGHandlerFakeRepo()
	h := newPGHandlerTestService(repo)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}
	body := `{"user_id":"u1","grants":[` +
		`{"resource_type":"kb","resource_id":"kb-b"},` +
		`{"resource_type":"agent","resource_id":"agent-a"},` +
		`{"resource_type":"kb","resource_id":"kb-b"}]}`
	wantGrants := []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceAgent, ResourceID: "agent-a"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-b"},
	}

	var previous []types.PermissionGrantRef
	for attempt := 0; attempt < 2; attempt++ {
		c, w := newPGHandlerTestContext(
			http.MethodPut, "/api/v1/system/admin/permission-groups/user-grants",
			body, session, "",
		)
		h.ReplaceUserGrants(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var resp struct {
			UserID string                     `json:"user_id"`
			Grants []types.PermissionGrantRef `json:"grants"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "u1", resp.UserID)
		assert.Equal(t, wantGrants, resp.Grants)
		if attempt > 0 {
			assert.Equal(t, previous, resp.Grants, "重复 PUT 结果必须一致")
		}
		previous = resp.Grants
	}
}

// TestPermissionGroupHandlerCrossTenantIs404 覆盖 AC-8.5：外部 groupID 来自他
// 租户时，GET/PATCH/DELETE/绑定统一 404，不泄露存在性。
func TestPermissionGroupHandlerCrossTenantIs404(t *testing.T) {
	repo := newPGHandlerFakeRepo()
	repo.seed(&types.PermissionGroup{ID: "g-foreign", TenantID: 10022, Name: "他租户"})
	h := newPGHandlerTestService(repo)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	cases := []struct {
		name string
		call func(*gin.Context)
		body string
	}{
		{"get", h.GetGroup, ""},
		{"rename", h.RenameGroup, `{"name":"x"}`},
		{"delete", h.DeleteGroup, ""},
		{"replace_members", h.ReplaceMembers, `{"member_ids":["u1"]}`},
		{"replace_agents", h.ReplaceAgents, `{"agent_ids":["a1"]}`},
		{"replace_knowledge_bases", h.ReplaceKnowledgeBases, `{"knowledge_base_ids":["kb1"]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newPGHandlerTestContext(
				http.MethodPost, "/api/v1/system/admin/permission-groups/g-foreign",
				tc.body, session, "g-foreign",
			)
			tc.call(c)
			assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "权限组不存在")
		})
	}

	// 不存在的 ID 同样 404，不区分“不存在”和“不属于本租户”。
	c, w := newPGHandlerTestContext(
		http.MethodGet, "/api/v1/system/admin/permission-groups/ghost",
		"", session, "ghost",
	)
	h.GetGroup(c)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// 绑定操作也必须没有落到仓储：他租户组没有任何新增成员/绑定。
	assert.Empty(t, repo.members["g-foreign"])
	assert.Empty(t, repo.agents["g-foreign"])
	assert.Empty(t, repo.kbs["g-foreign"])
}

// TestPermissionGroupHandlerConstraints 覆盖票内约束的 HTTP 错误码。
func TestPermissionGroupHandlerConstraints(t *testing.T) {
	repo := newPGHandlerFakeRepo()
	repo.seed(&types.PermissionGroup{ID: "g-dept", TenantID: 10024, Name: "部门"})
	repo.seed(&types.PermissionGroup{
		ID: "g-all", TenantID: 10024, Name: "全员", IsAllMembers: true,
	})
	h := newPGHandlerTestService(repo)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	deleteAll, w := newPGHandlerTestContext(
		http.MethodDelete, "/api/v1/system/admin/permission-groups/g-all",
		"", session, "g-all",
	)
	h.DeleteGroup(deleteAll)
	assert.Equal(t, http.StatusBadRequest, w.Code, "删除全员组必须 400")
	assert.Contains(t, w.Body.String(), "全员组不支持该操作")

	writeAllMembers, w := newPGHandlerTestContext(
		http.MethodPut, "/api/v1/system/admin/permission-groups/g-all/members",
		`{"member_ids":["u1"]}`, session, "g-all",
	)
	h.ReplaceMembers(writeAllMembers)
	assert.Equal(t, http.StatusBadRequest, w.Code, "给全员组写显式成员必须 400")

	for _, body := range []string{
		`{"name":"x","department_key":"dept-x"}`,
		`{"name":"x","is_all_members":true}`,
	} {
		c, w := newPGHandlerTestContext(
			http.MethodPatch, "/api/v1/system/admin/permission-groups/g-dept",
			body, session, "g-dept",
		)
		h.RenameGroup(c)
		assert.Equal(t, http.StatusBadRequest, w.Code, "PATCH 不可变字段必须 400: %s", body)
		assert.Contains(t, w.Body.String(), "不可修改")
	}

	for _, body := range []string{
		`{"name":"x"}`,
		`{"name":"x","department_key":"dept-x","is_all_members":true}`,
	} {
		c, w := newPGHandlerTestContext(
			http.MethodPost, "/api/v1/system/admin/permission-groups",
			body, session, "",
		)
		h.CreateGroup(c)
		assert.Equal(t, http.StatusBadRequest, w.Code, "建组类型必须二选一: %s", body)
	}
}

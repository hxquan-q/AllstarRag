package handler

// REVIEW-FIX 第二轮 M1/M4：批量覆盖请求体把「键缺失/null」与「显式空数组」分开；
// 外部 ID 不存在或跨租户时经服务层校验返回 400，且不改动原数据。

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newBulkReplaceHandler(t *testing.T) (*PermissionGroupHandler, *pgHandlerFakeRepo) {
	t.Helper()
	repo := newPGHandlerFakeRepo()
	repo.seed(&types.PermissionGroup{ID: "g-own", TenantID: 10024, Name: "部门A"})
	repo.members["g-own"] = []string{"u-keep"}
	repo.agents["g-own"] = []string{"agent-keep"}
	repo.kbs["g-own"] = []string{"kb-keep"}
	repo.grants["10024/u-keep"] = []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-keep"},
	}
	return newPGHandlerTestService(repo), repo
}

// TestPermissionGroupHandlerBulkReplaceRejectsMissingOrNullField 覆盖 M1：
// 请求体缺少集合字段或显式传 null 时必须 400，绝不能当成清空。
func TestPermissionGroupHandlerBulkReplaceRejectsMissingOrNullField(t *testing.T) {
	cases := []struct {
		name   string
		target string
		body   string
		call   func(*PermissionGroupHandler, *gin.Context)
	}{
		{
			name:   "members_missing",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "members_null",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{"member_ids":null}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "members_unknown_field_name",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{"members":["u-x"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "agents_missing",
			target: "/api/v1/system/admin/permission-groups/g-own/agents",
			body:   `{}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceAgents(c) },
		},
		{
			name:   "kbs_missing",
			target: "/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
			body:   `{}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceKnowledgeBases(c) },
		},
		{
			name:   "grants_missing",
			target: "/api/v1/system/admin/permission-groups/user-grants",
			body:   `{"user_id":"u-keep"}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceUserGrants(c) },
		},
		{
			name:   "grants_null",
			target: "/api/v1/system/admin/permission-groups/user-grants",
			body:   `{"user_id":"u-keep","grants":null}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceUserGrants(c) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, repo := newBulkReplaceHandler(t)
			session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}
			c, w := newPGHandlerTestContext(http.MethodPut, tc.target, tc.body, session, "g-own")
			tc.call(h, c)

			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Equal(t, []string{"u-keep"}, repo.members["g-own"])
			assert.Equal(t, []string{"agent-keep"}, repo.agents["g-own"])
			assert.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"])
			assert.Len(t, repo.grants["10024/u-keep"], 1)
		})
	}
}

// TestPermissionGroupHandlerBulkReplaceExplicitEmptyClears 覆盖 M1：
// 只有显式 [] 才清空，且不误伤其他集合。
func TestPermissionGroupHandlerBulkReplaceExplicitEmptyClears(t *testing.T) {
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/members",
		`{"member_ids":[]}`, session, "g-own")
	h.ReplaceMembers(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, repo.members["g-own"])
	assert.Equal(t, []string{"agent-keep"}, repo.agents["g-own"], "清空成员不得影响 agent 绑定")
	assert.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"], "清空成员不得影响 KB 绑定")

	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":[]}`, session, "g-own")
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, repo.agents["g-own"])
	assert.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"])

	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
		`{"knowledge_base_ids":[]}`, session, "g-own")
	h.ReplaceKnowledgeBases(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, repo.kbs["g-own"])

	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/user-grants",
		`{"user_id":"u-keep","grants":[]}`, session, "")
	h.ReplaceUserGrants(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, repo.grants["10024/u-keep"])
}

// TestPermissionGroupHandlerBulkReplaceRejectsUnknownIDs 覆盖 M4 的 HTTP 映射：
// 服务层存在性校验失败统一映射 400，不写库。
func TestPermissionGroupHandlerBulkReplaceRejectsUnknownIDs(t *testing.T) {
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}
	repo.missingUsers["u-foreign"] = struct{}{}
	repo.missingAgents["agent-foreign"] = struct{}{}
	repo.missingKBs["kb-foreign"] = struct{}{}

	cases := []struct {
		name   string
		target string
		body   string
		call   func(*PermissionGroupHandler, *gin.Context)
	}{
		{
			name:   "members_foreign_user",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{"member_ids":["u-foreign"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "agents_foreign_agent",
			target: "/api/v1/system/admin/permission-groups/g-own/agents",
			body:   `{"agent_ids":["agent-foreign"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceAgents(c) },
		},
		{
			name:   "kbs_foreign_kb",
			target: "/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
			body:   `{"knowledge_base_ids":["kb-foreign"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceKnowledgeBases(c) },
		},
		{
			name:   "grants_foreign_user",
			target: "/api/v1/system/admin/permission-groups/user-grants",
			body:   `{"user_id":"u-foreign","grants":[{"resource_type":"kb","resource_id":"kb-keep"}]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceUserGrants(c) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newPGHandlerTestContext(http.MethodPut, tc.target, tc.body, session, "g-own")
			tc.call(h, c)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "参数不合法")
		})
	}
	assert.Equal(t, []string{"u-keep"}, repo.members["g-own"])
	assert.Equal(t, []string{"agent-keep"}, repo.agents["g-own"])
	assert.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"])
}

// TestPermissionGroupHandlerReplaceAgentsAcceptsBuiltinAndRejectsOverlong 覆盖 M4：
// 内置 agent 不查库直接接受；65 字符 ID 在写库前被拒绝。
func TestPermissionGroupHandlerReplaceAgentsAcceptsBuiltinAndRejectsOverlong(t *testing.T) {
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":["`+types.BuiltinQuickAnswerID+`"]}`, session, "g-own")
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{types.BuiltinQuickAnswerID}, repo.agents["g-own"])

	tooLong := strings.Repeat("a", 65)
	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":["`+tooLong+`"]}`, session, "g-own")
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, []string{types.BuiltinQuickAnswerID}, repo.agents["g-own"],
		"超长 ID 不得覆盖原绑定")
}

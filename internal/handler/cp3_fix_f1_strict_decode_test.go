package handler

// CP3 修复红阶段 F1（GPT 补充 / 队长核实）：权限组全部写接口必须严格 JSON 解码，
// 未知字段（尤其 effect:"deny"）返回 400，不得静默忽略后把 deny 存成 allow。
// 基线：ShouldBindJSON 忽略未知字段，写接口 200/201 成功。

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCP3F1WriteEndpointsRejectUnknownFields(t *testing.T) {
	cases := []struct {
		name   string
		target string
		body   string
		group  string
		call   func(*PermissionGroupHandler, *gin.Context)
	}{
		{
			name:   "create_effect_deny",
			target: "/api/v1/system/admin/permission-groups",
			body:   `{"name":"新部门","department_key":"dept-new","effect":"deny"}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.CreateGroup(c) },
		},
		{
			name:   "create_unknown_field",
			target: "/api/v1/system/admin/permission-groups",
			body:   `{"name":"新部门","department_key":"dept-new","unexpected":1}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.CreateGroup(c) },
		},
		{
			name:   "rename_effect_deny",
			target: "/api/v1/system/admin/permission-groups/g-own",
			body:   `{"name":"改名","effect":"deny"}`,
			group:  "g-own",
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.RenameGroup(c) },
		},
		{
			name:   "members_effect_deny",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{"user_ids":["u-keep"],"effect":"deny"}`,
			group:  "g-own",
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "agents_effect_deny",
			target: "/api/v1/system/admin/permission-groups/g-own/agents",
			body:   `{"agent_ids":["agent-keep"],"effect":"deny"}`,
			group:  "g-own",
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceAgents(c) },
		},
		{
			name:   "knowledge_bases_effect_deny",
			target: "/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
			body:   `{"kb_ids":["kb-keep"],"effect":"deny"}`,
			group:  "g-own",
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceKnowledgeBases(c) },
		},
		{
			name:   "user_grants_effect_deny",
			target: "/api/v1/system/admin/permission-groups/user-grants",
			body:   `{"user_id":"u-keep","grants":[],"effect":"deny"}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceUserGrants(c) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, repo := newBulkReplaceHandler(t)
			session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}
			c, w := newPGHandlerTestContext(http.MethodPost, tc.target, tc.body, session, tc.group)
			tc.call(h, c)

			require.Equal(t, http.StatusBadRequest, w.Code,
				"未知字段必须 400，实际 %d: %s", w.Code, w.Body.String())

			// 不得落库：原绑定/成员/个人例外保持不变，也不得新建组。
			assert.Equal(t, []string{"u-keep"}, repo.members["g-own"])
			assert.Equal(t, []string{"agent-keep"}, repo.agents["g-own"])
			assert.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"])
			assert.Len(t, repo.grants["10024/u-keep"], 1)
			assert.Equal(t, "部门A", repo.groups["g-own"].Name)
			for _, g := range repo.groups {
				assert.NotEqual(t, "新部门", g.Name, "未知字段请求不得创建组")
			}
		})
	}
}

// 正向守卫：仅含合法字段的请求不受严格解码影响。
// 用 agent_ids（本次字段统一中保持不变的字段）隔离 F1 与 F10 的契约。
func TestCP3F1WriteEndpointsStillAcceptValidBody(t *testing.T) {
	h, _ := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":["agent-keep"]}`, session, "g-own")
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

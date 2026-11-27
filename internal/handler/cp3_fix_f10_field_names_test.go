package handler

// CP3 修复红阶段 F10（D50）：T05 请求字段统一为响应名
// member_ids / agent_ids / knowledge_base_ids；user-grants 仍为 user_id + grants。
// 旧字段 user_ids / kb_ids 必须被拒绝（400 或明确错误），不能继续静默接受。

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCP3F10NewRequestFieldNamesAccepted(t *testing.T) {
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/members",
		`{"member_ids":["u-keep"]}`, session, "g-own")
	h.ReplaceMembers(c)
	require.Equal(t, http.StatusOK, w.Code, "member_ids 必须被接受: %s", w.Body.String())
	require.Equal(t, []string{"u-keep"}, repo.members["g-own"])

	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
		`{"knowledge_base_ids":["kb-keep"]}`, session, "g-own")
	h.ReplaceKnowledgeBases(c)
	require.Equal(t, http.StatusOK, w.Code,
		"knowledge_base_ids 必须被接受: %s", w.Body.String())
	require.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"])

	c, w = newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents",
		`{"agent_ids":["agent-keep"]}`, session, "g-own")
	h.ReplaceAgents(c)
	require.Equal(t, http.StatusOK, w.Code, "agent_ids 保持不变: %s", w.Body.String())
	require.Equal(t, []string{"agent-keep"}, repo.agents["g-own"])
}

func TestCP3F10OldRequestFieldNamesRejected(t *testing.T) {
	cases := []struct {
		name   string
		target string
		body   string
		call   func(*PermissionGroupHandler, *gin.Context)
	}{
		{
			name:   "members_old_user_ids",
			target: "/api/v1/system/admin/permission-groups/g-own/members",
			body:   `{"user_ids":["u-keep"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceMembers(c) },
		},
		{
			name:   "knowledge_bases_old_kb_ids",
			target: "/api/v1/system/admin/permission-groups/g-own/knowledge-bases",
			body:   `{"kb_ids":["kb-keep"]}`,
			call:   func(h *PermissionGroupHandler, c *gin.Context) { h.ReplaceKnowledgeBases(c) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, repo := newBulkReplaceHandler(t)
			session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}
			c, w := newPGHandlerTestContext(http.MethodPut, tc.target, tc.body, session, "g-own")
			tc.call(h, c)

			require.Equal(t, http.StatusBadRequest, w.Code,
				"旧字段必须被拒绝（400 或明确错误），实际 %d: %s", w.Code, w.Body.String())
			require.Equal(t, []string{"u-keep"}, repo.members["g-own"],
				"被拒绝的旧字段请求不得改动成员")
			require.Equal(t, []string{"kb-keep"}, repo.kbs["g-own"],
				"被拒绝的旧字段请求不得改动 KB 绑定")
		})
	}
}

// user-grants 的字段名保持不变（D50 例外）。
func TestCP3F10UserGrantsKeepsUserIdAndGrants(t *testing.T) {
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/user-grants",
		`{"user_id":"u-keep","grants":[]}`, session, "")
	h.ReplaceUserGrants(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, repo.grants["10024/u-keep"])
}

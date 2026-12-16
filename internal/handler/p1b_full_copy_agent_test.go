package handler

// P1b 全量审查增量红阶段（A15/M3）：
// POST /agents/:id/copy 在取到 sourceAgent 后必须过 agent 读 ACL，
// 未授权调用者不得复制自己有效集合以外的同租户 agent（会拿到完整配置与
// 一份可用副本）。已授权复制保持成功。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	p1bCopyTenant  = uint64(7)
	p1bCopyAgentID = "agent-p1b-copy-source"
)

type p1bCopyAgentService struct {
	interfaces.CustomAgentService
	agent  *types.CustomAgent
	copied bool
}

func (s *p1bCopyAgentService) GetAgentByID(
	context.Context, string,
) (*types.CustomAgent, error) {
	return s.agent, nil
}

func (s *p1bCopyAgentService) CopyAgent(
	context.Context, string,
) (*types.CustomAgent, error) {
	s.copied = true
	return &types.CustomAgent{ID: "agent-p1b-copy-result", TenantID: p1bCopyTenant}, nil
}

func p1bCopyAgent() *types.CustomAgent {
	return &types.CustomAgent{
		ID:       p1bCopyAgentID,
		TenantID: p1bCopyTenant,
		Name:     "P1B-COPY-SECRET-NAME",
		Config: types.CustomAgentConfig{
			KBSelectionMode: "none",
			SystemPrompt:    "P1B-COPY-SECRET-PROMPT",
		},
	}
}

func p1bCopyContext(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, p1bCopyTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: p1bCopyTenant, UserID: "p1b-copy-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func p1bCopyAgentRequest(
	t *testing.T, acl access.KBReadACL,
) (*httptest.ResponseRecorder, *p1bCopyAgentService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := &p1bCopyAgentService{agent: p1bCopyAgent()}
	handler := &CustomAgentHandler{service: svc}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.POST("/agents/:id/copy", handler.CopyAgent)

	req := httptest.NewRequest(http.MethodPost, "/agents/"+p1bCopyAgentID+"/copy", nil)
	req = req.WithContext(p1bCopyContext(acl))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder, svc
}

// TestP1bFullCopyAgentRejectsUnreadableAgent 覆盖 A15/M3：
// 调用者不可读的 agent 必须 404/403，且不得产生副本、不得回显配置；
// 当前 handler 不查 agent 读 ACL，直接 201 复制（红）。
func TestP1bFullCopyAgentRejectsUnreadableAgent(t *testing.T) {
	recorder, svc := p1bCopyAgentRequest(t, &t04HandlerACL{access: types.EffectiveAccess{}})

	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, recorder.Code,
		"未授权 agent 复制必须 403/404，实际 %d", recorder.Code)
	assert.False(t, svc.copied, "未授权调用者不得产生副本")
	assert.NotContains(t, recorder.Body.String(), "P1B-COPY-SECRET-PROMPT",
		"拒绝响应不得泄露源 agent 配置")
}

// TestP1bFullCopyAgentFailsClosedWithoutResolver 覆盖 A15 的 fail-closed 方向：
// 缺 ACL 解析器时同样不得复制（D41），不得把解析失败当成放行。
func TestP1bFullCopyAgentFailsClosedWithoutResolver(t *testing.T) {
	recorder, svc := p1bCopyAgentRequest(t, nil)

	require.GreaterOrEqual(t, recorder.Code, http.StatusBadRequest,
		"解析器缺失必须拒绝，实际 %d", recorder.Code)
	assert.False(t, svc.copied, "解析器缺失时不得产生副本")
}

// TestP1bFullCopyAgentServesReadableAgent 是 A15 守卫：
// 已授权（有效集合内）的 agent 复制保持 201。
func TestP1bFullCopyAgentServesReadableAgent(t *testing.T) {
	recorder, svc := p1bCopyAgentRequest(t, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{p1bCopyAgentID: {}},
	}})

	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
	assert.True(t, svc.copied, "已授权调用者应照常复制")
}

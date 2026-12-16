package handler

// T21 红阶段：GET /agents/:id 属 agent 使用路径，未授权一律拒绝（AC-27），
// 响应不得泄露系统提示词；解析器缺失/报错 fail-closed（AC-29/D41）。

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
	"github.com/stretchr/testify/require"
)

const t21AgentDetailTenant = uint64(7)

type t21AgentDetailService struct {
	interfaces.CustomAgentService
	agent *types.CustomAgent
	err   error
}

func (s *t21AgentDetailService) GetAgentByID(
	context.Context, string,
) (*types.CustomAgent, error) {
	return s.agent, s.err
}

func t21AgentDetailContext(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, t21AgentDetailTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: t21AgentDetailTenant, UserID: "t21-detail-user",
		Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t21GetAgent(t *testing.T, acl access.KBReadACL) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := &CustomAgentHandler{service: &t21AgentDetailService{agent: &types.CustomAgent{
		ID: "agent-t21-secret", TenantID: t21AgentDetailTenant,
		Name: "agent-t21-secret", Config: types.CustomAgentConfig{
			SystemPrompt: "SECRET-PROMPT-T21",
		},
	}}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/agents/:id", handler.GetAgent)

	req := httptest.NewRequest(http.MethodGet, "/agents/agent-t21-secret", nil)
	req = req.WithContext(t21AgentDetailContext(acl))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func TestT21GetAgentRejectsUnreadableAgent(t *testing.T) {
	recorder := t21GetAgent(t, &t04HandlerACL{access: types.EffectiveAccess{}})
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, recorder.Code,
		"未授权 agent 必须 403/404，实际 %d", recorder.Code)
	require.NotContains(t, recorder.Body.String(), "SECRET-PROMPT-T21")
}

func TestT21GetAgentServesReadableAgent(t *testing.T) {
	recorder := t21GetAgent(t, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-t21-secret": {}},
	}})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "agent-t21-secret")
}

func TestT21GetAgentFailsClosedWithoutResolver(t *testing.T) {
	recorder := t21GetAgent(t, nil)
	require.GreaterOrEqual(t, recorder.Code, http.StatusBadRequest,
		"解析器缺失必须拒绝，不得返回 agent 详情")
	require.NotContains(t, recorder.Body.String(), "SECRET-PROMPT-T21")
}

func TestT21GetAgentFailsClosedOnResolverError(t *testing.T) {
	recorder := t21GetAgent(t, &t04HandlerACL{err: context.Canceled})
	require.GreaterOrEqual(t, recorder.Code, http.StatusBadRequest)
	require.NotContains(t, recorder.Body.String(), "SECRET-PROMPT-T21")
}

package session

// T21 红阶段：agent 使用路径（resolveAgent / 对话入口）必须校验 agent 读权限。
// 未授权 agent → 404/403；解析器缺失或报错 fail-closed（AC-27/AC-29/D41）。

import (
	"bytes"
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

const t21SessionTenant = uint64(7)

type t21SessionACL struct {
	effective types.EffectiveAccess
	err       error
}

func (a t21SessionACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	return a.effective, a.err
}

func t21SessionContext(acl access.KBReadACL) (context.Context, *gin.Context) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Set(types.UserIDContextKey.String(), "t21-session-user")
	c.Set(types.TenantIDContextKey.String(), t21SessionTenant)

	ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, t21SessionTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: t21SessionTenant, UserID: "t21-session-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	c.Request = c.Request.WithContext(ctx)
	return ctx, c
}

func t21OwnAgent() *types.CustomAgent {
	return &types.CustomAgent{
		ID: "agent-t21-secret", TenantID: t21SessionTenant,
		Name: "agent-t21-secret",
		Config: types.CustomAgentConfig{
			SystemPrompt: "SECRET-PROMPT-T21",
		},
	}
}

func TestT21ResolveAgentRejectsUnreadableOwnAgent(t *testing.T) {
	ctx, c := t21SessionContext(t21SessionACL{effective: types.EffectiveAccess{}})
	h := &Handler{customAgentService: &resolveOwnAgentStub{agent: t21OwnAgent()}}

	agent, effectiveTenantID, sharedReadOnly := h.resolveAgent(ctx, c, "agent-t21-secret", 0)
	require.Nil(t, agent, "未授权 agent 不得作为本轮使用的 agent")
	require.Equal(t, uint64(0), effectiveTenantID)
	require.False(t, sharedReadOnly)
}

func TestT21ResolveAgentServesReadableOwnAgent(t *testing.T) {
	ctx, c := t21SessionContext(t21SessionACL{effective: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-t21-secret": {}},
	}})
	h := &Handler{customAgentService: &resolveOwnAgentStub{agent: t21OwnAgent()}}

	agent, effectiveTenantID, sharedReadOnly := h.resolveAgent(ctx, c, "agent-t21-secret", 0)
	require.NotNil(t, agent, "已授权 agent 行为不变")
	require.Equal(t, uint64(0), effectiveTenantID)
	require.False(t, sharedReadOnly)
}

func TestT21ResolveAgentFailsClosedWithoutResolver(t *testing.T) {
	ctx, c := t21SessionContext(nil)
	h := &Handler{customAgentService: &resolveOwnAgentStub{agent: t21OwnAgent()}}

	agent, _, _ := h.resolveAgent(ctx, c, "agent-t21-secret", 0)
	require.Nil(t, agent, "解析器缺失必须拒绝，不得回退为放行")
}

type t21OwnedSessionStub struct {
	interfaces.SessionService
}

func (s *t21OwnedSessionStub) GetOwnedSession(_ context.Context, id string) (*types.Session, error) {
	return &types.Session{ID: id, TenantID: t21SessionTenant}, nil
}

func TestT21KnowledgeQARejectsUnreadableAgent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &Handler{
		sessionService:     &t21OwnedSessionStub{},
		customAgentService: &resolveOwnAgentStub{agent: t21OwnAgent()},
	}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.POST("/knowledge-chat/:session_id", h.KnowledgeQA)

	body := `{"query":"hello","agent_id":"agent-t21-secret","local_browser_enabled":true}`
	req := httptest.NewRequest(http.MethodPost, "/knowledge-chat/session-t21", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	_, c := t21SessionContext(t21SessionACL{effective: types.EffectiveAccess{}})
	ctx := c.Request.Context()
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, recorder.Code,
		"未授权 agent 的对话请求必须 403/404，实际 %d body=%s",
		recorder.Code, recorder.Body.String())
	require.NotContains(t, recorder.Body.String(), "SECRET-PROMPT-T21")
}

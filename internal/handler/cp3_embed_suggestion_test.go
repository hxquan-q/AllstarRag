package handler

// CP3 修复轮红阶段（A8/M-7）：embed 建议问题在 ACL 拒绝时不得映射成 500，
// 应与 web 入口同口径（agent 不可见 → 404），避免 embed 页面出现服务端错误态。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cp3EmbedService struct {
	interfaces.EmbedChannelService
	questions []types.SuggestedQuestion
	err       error
}

func (s *cp3EmbedService) SuggestedQuestions(
	context.Context, *types.EmbedChannel, int,
) ([]types.SuggestedQuestion, error) {
	return s.questions, s.err
}

func cp3RunEmbedSuggestions(
	t *testing.T, svc interfaces.EmbedChannelService, ch *types.EmbedChannel,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &EmbedChannelHandler{embedSvc: svc}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	ctx := context.WithValue(context.Background(), types.EmbedChannelContextKey, ch)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/embed/cp3/suggested-questions", nil)
	c.Request = c.Request.WithContext(ctx)
	h.GetEmbedSuggestedQuestions(c)
	return recorder
}

// TestCP3P1bEmbedSuggestedQuestionsACLDeniedIsNotFound 覆盖 A8/M-7：
// embed 渠道的 agent 被 ACL 拒绝时，建议问题接口必须 404（与 web 同口径），
// 当前却走 default 分支返回 500（红）。
func TestCP3P1bEmbedSuggestedQuestionsACLDeniedIsNotFound(t *testing.T) {
	recorder := cp3RunEmbedSuggestions(t,
		&cp3EmbedService{err: service.ErrAgentNotFound},
		&types.EmbedChannel{ID: "cp3-ch", AgentID: "agent-cp3", ShowSuggestedQuestions: true})

	assert.Equal(t, http.StatusNotFound, recorder.Code,
		"ACL 拒绝的 embed agent 建议问题应按不可见返回 404，而不是 500")
}

// TestCP3P1bEmbedSuggestedQuestionsSuccessStaysOK 是 A8 守卫：正常返回不变。
func TestCP3P1bEmbedSuggestedQuestionsSuccessStaysOK(t *testing.T) {
	recorder := cp3RunEmbedSuggestions(t,
		&cp3EmbedService{questions: []types.SuggestedQuestion{{Question: "q"}}},
		&types.EmbedChannel{ID: "cp3-ch", AgentID: "agent-cp3", ShowSuggestedQuestions: true})

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "\"success\":true")
}

// TestCP3P1bEmbedSuggestedQuestionsOtherErrorsStayServerError 是 A8 守卫：
// 非 ACL 的普通故障仍按 500 上报，不得被 404 掩盖。
func TestCP3P1bEmbedSuggestedQuestionsOtherErrorsStayServerError(t *testing.T) {
	recorder := cp3RunEmbedSuggestions(t,
		&cp3EmbedService{err: errors.New("model backend down")},
		&types.EmbedChannel{ID: "cp3-ch", AgentID: "agent-cp3", ShowSuggestedQuestions: true})

	assert.Equal(t, http.StatusInternalServerError, recorder.Code,
		"非 ACL 故障不能被吞成 404/200")
}

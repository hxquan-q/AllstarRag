package handler

// P2 fix_round 11 TESTFIX4（H3）：邀请接受 service 返回
// service.ErrMembershipChanged（成员角色并发变化）时，handler 必须返回
// HTTP 409 而不是 500，提示用户刷新后重试；邀请保持 pending 由服务层保证。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// p2r11H3AcceptInvitationSvc 只实现 Accept；嵌入式接口对其余方法 panic，
// 让用例只覆盖接受冲突的错误映射。
type p2r11H3AcceptInvitationSvc struct {
	interfaces.TenantInvitationService
	acceptCalls int
}

func (s *p2r11H3AcceptInvitationSvc) Accept(
	_ context.Context, _ uint64, _ string,
) (*types.TenantMember, error) {
	s.acceptCalls++
	return nil, service.ErrMembershipChanged
}

func TestP2R11H3AcceptInvitationConflictMaps409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &p2r11H3AcceptInvitationSvc{}
	h := &TenantInvitationHandler{invitationService: svc}

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(
			context.WithValue(c.Request.Context(), types.UserIDContextKey, "u-invitee"))
		c.Next()
	}, errorCapture())
	r.POST("/me/invitations/:inv_id/accept", h.AcceptMyInvitation)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/me/invitations/77/accept", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("membership change during accept must 409, got %d body=%s",
			w.Code, w.Body.String())
	}
	if svc.acceptCalls != 1 {
		t.Fatalf("Accept calls = %d, want 1", svc.acceptCalls)
	}
}

package handler

// P2 fix_round 11 RED4（监管者 R11 终审第 3 项）：通过共享链接加入空间时，
// service 返回 ErrMembershipChanged（成员角色并发变化）必须映射为 HTTP 409，
// 不能落 500；邀请保持 pending 由服务层保证。
//
// 本文件只改测试，不碰实现。

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
)

// RED4-3a（预期红）：AcceptByToken 收到 ErrMembershipChanged 时必须 409。
func TestP2R11R4AcceptByTokenMembershipChangedMaps409(t *testing.T) {
	h := &TenantInvitationHandler{
		invitationService: &acceptByTokenInvitationSvc{
			acceptErr: service.ErrMembershipChanged,
		},
		userService:   &acceptByTokenUserSvc{},
		tenantService: &acceptByTokenTenantSvc{},
	}
	r := newAcceptByTokenTestRouter(h)

	body := []byte(`{"token":"invite-token"}`)
	req := httptest.NewRequest(http.MethodPost, "/me/invitations/accept-by-token", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("membership change during token accept must 409, got %d body=%s",
			w.Code, w.Body.String())
	}
}

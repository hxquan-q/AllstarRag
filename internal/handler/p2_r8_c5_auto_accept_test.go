package handler

// P2 R8 红阶段（C5，Codex #5）：单租户下必须禁用 tenant.auto_accept_invitation，
// 实名邀请一律保持 pending；关闭外壳时保留原自动加入语义（守卫）。

import (
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func newR8C5AutoAcceptHandler(
	autoAccept bool, shellEnabled bool,
) (*TenantInvitationHandler, *autoAcceptMemberSvc, *autoAcceptInvitationSvc) {
	members := &autoAcceptMemberSvc{}
	invites := &autoAcceptInvitationSvc{}
	users := &autoAcceptUserSvc{user: &types.User{ID: "u-c5-auto", Email: "c5@example.com", Username: "c5"}}
	h := NewTenantInvitationHandler(
		invites, users, &r2ScopeTenantService{}, members, &autoAcceptSettingSvc{enabled: autoAccept}, nil)
	if shellEnabled {
		h.WithSingleTenantService(r2ScopeShell{enabled: true})
	}
	return h, members, invites
}

// C5-4（预期红）：enabled 时即使开关打开，也不得自动加入，必须发出 pending 邀请。
func TestP2R8C5AutoAcceptDisabledInSingleTenant(t *testing.T) {
	h, members, invites := newR8C5AutoAcceptHandler(true, true)
	r := newAutoAcceptTestRouter(h)
	w := postAutoAcceptInvitation(t, r, `{"email":"c5@example.com","role":"admin"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201 pending invitation", w.Code, w.Body.String())
	}
	if members.addCalled {
		t.Fatal("单租户下不得调用 AddMember 自动加入；应保持 pending 邀请")
	}
	if !invites.created {
		t.Fatal("单租户下必须走 Create 生成 pending 邀请")
	}
}

// C5-5（守卫，预期绿）：关闭外壳时 auto_accept 保持原语义。
func TestP2R8C5AutoAcceptRetainedWhenShellDisabled(t *testing.T) {
	h, members, invites := newR8C5AutoAcceptHandler(true, false)
	r := newAutoAcceptTestRouter(h)
	w := postAutoAcceptInvitation(t, r, `{"email":"c5@example.com","role":"admin"}`)

	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !members.addCalled {
		t.Fatal("关闭外壳时 auto_accept 必须继续直接加入")
	}
	if invites.created {
		t.Fatal("关闭外壳时不应走 pending 邀请")
	}
}

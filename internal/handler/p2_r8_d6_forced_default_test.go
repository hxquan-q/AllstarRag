package handler

// P2 R8 复审补修红阶段（D6，用户裁决）：旧空间分享链接已预占名额、但在注册
// 完成前被撤销/过期时，forcedDefault 分支不得完成注册/入组；有效邀请仍按
// 已批准策略改投默认空间（10024）。
//
// 预期红（当前实现未修时）：forcedDefault 分支在 Reserve 之后不再复核邀请
// 状态，直接 AddMember 到默认空间并返回 201；新账号/成员残留。
// 守卫（预期已绿）：有效邀请成功入 10024；外壳关闭时保持原多空间语义。

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// d6InvitationService 模拟「预占名额后、注册完成前链接被撤销/过期」：
// 一旦 ReserveRegistrationQuota 被调用，后续 LookupByToken 返回失效错误。
// 实现需在入组前复核邀请状态才能通过 D6-1。
type d6InvitationService struct {
	interfaces.TenantInvitationService
	lookup                 *types.TenantInvitation
	invalidateAfterReserve bool
	acceptCalls            int
	reserveCalls           int
	releaseCalls           int
}

func (s *d6InvitationService) LookupByToken(context.Context, string) (*types.TenantInvitation, error) {
	if s.invalidateAfterReserve && s.reserveCalls > 0 {
		return nil, service.ErrInvitationTokenInvalid
	}
	return s.lookup, nil
}

func (s *d6InvitationService) ReserveRegistrationQuota(context.Context, uint64) error {
	s.reserveCalls++
	return nil
}

func (s *d6InvitationService) ReleaseRegistrationQuota(context.Context, uint64) error {
	s.releaseCalls++
	return nil
}

func (s *d6InvitationService) AcceptByToken(
	context.Context, string, string,
) (*types.TenantMember, error) {
	s.acceptCalls++
	return &types.TenantMember{TenantID: s.lookup.TenantID, Role: s.lookup.Role}, nil
}

// d6UserService 记录注册/更新/删除，用于断言失败后无账号残留。
type d6UserService struct {
	interfaces.UserService
	registerCalls int
	removed       []string
}

func (s *d6UserService) GetUserByEmail(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *d6UserService) Register(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
	s.registerCalls++
	return &types.User{ID: "d6-new-user", Username: req.Username, Email: req.Email, IsActive: true}, nil
}

func (s *d6UserService) UpdateUser(context.Context, *types.User) error { return nil }

func (s *d6UserService) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "access", "refresh", nil
}

func (s *d6UserService) RemoveNewlyCreatedUser(_ context.Context, id string) error {
	s.removed = append(s.removed, id)
	return nil
}

// d6MemberService 记录 AddMember 调用。
type d6MemberService struct {
	interfaces.TenantMemberService
	calls []uint64
}

func (s *d6MemberService) AddMember(
	_ context.Context, _ string, tenantID uint64, _ types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	s.calls = append(s.calls, tenantID)
	return &types.TenantMember{TenantID: tenantID, Role: types.TenantRoleViewer}, nil
}

func d6Router(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)
	return r
}

func d6Post(t *testing.T, r *gin.Engine) *httptest.ResponseRecorder {
	t.Helper()
	body := []byte(`{"token":"d6-token","email":"d6@example.com","username":"d6","password":"supersecret1"}`)
	req := httptest.NewRequest(http.MethodPost, "/auth/register-by-invite", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// D6-1（预期红）：预占后邀请失效 → 拒绝注册且无账号/成员残留。
func TestP2D6ForcedDefaultRejectsInvitationInvalidatedAfterReservation(t *testing.T) {
	users := &d6UserService{}
	members := &d6MemberService{}
	invites := &d6InvitationService{
		lookup: &types.TenantInvitation{
			ID:        1,
			TenantID:  r2ScopeCrossTenant,
			Role:      types.TenantRoleAdmin,
			Status:    types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		// 撤销/过期在 Reserve 之后发生；服务层统一折叠为 token 无效。
		invalidateAfterReserve: true,
	}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: invites,
		memberService: members,
		singleTenant:  r2ScopeShell{enabled: true},
	}
	w := d6Post(t, d6Router(h))

	if w.Code != http.StatusGone {
		t.Fatalf("status=%d body=%s, want 410：失效邀请不得完成注册", w.Code, w.Body.String())
	}
	if len(members.calls) != 0 {
		t.Fatalf("AddMember calls=%v, want 0：失效邀请不得写入默认空间成员", members.calls)
	}
	residual := users.registerCalls - len(users.removed)
	if residual > 0 {
		t.Fatalf("注册 %d 次、物理删除 %d 次，仍有账号残留：%v",
			users.registerCalls, len(users.removed), users.removed)
	}
}

// D6-2（守卫，预期绿）：有效邀请仍按已批准策略改投默认空间 10024。
func TestP2D6ForcedDefaultValidInvitationJoinsDefaultSpace(t *testing.T) {
	users := &d6UserService{}
	members := &d6MemberService{}
	invites := &d6InvitationService{
		lookup: &types.TenantInvitation{
			ID:        1,
			TenantID:  r2ScopeCrossTenant,
			Role:      types.TenantRoleAdmin,
			Status:    types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: invites,
		memberService: members,
		singleTenant:  r2ScopeShell{enabled: true},
	}
	w := d6Post(t, d6Router(h))

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", w.Code, w.Body.String())
	}
	if len(members.calls) != 1 || members.calls[0] != r2ScopeDefaultTenant {
		t.Fatalf("AddMember calls=%v, want [10024]", members.calls)
	}
	if len(users.removed) != 0 {
		t.Fatalf("removed=%v, 有效邀请成功入组不得删号", users.removed)
	}
}

// D6-3（守卫，预期绿）：外壳关闭时不进入 forcedDefault，保持原多空间语义。
func TestP2D6DisabledShellKeepsLegacyTokenAccept(t *testing.T) {
	users := &d6UserService{}
	members := &d6MemberService{}
	invites := &d6InvitationService{
		lookup: &types.TenantInvitation{
			ID:        1,
			TenantID:  r2ScopeCrossTenant,
			Role:      types.TenantRoleAdmin,
			Status:    types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: invites,
		memberService: members,
		singleTenant:  r2ScopeShell{enabled: false},
	}
	w := d6Post(t, d6Router(h))

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", w.Code, w.Body.String())
	}
	if invites.acceptCalls != 1 {
		t.Fatalf("AcceptByToken calls=%d, want 1：外壳关闭走原 token 接受", invites.acceptCalls)
	}
	if len(members.calls) != 0 {
		t.Fatalf("AddMember calls=%v, want 0：外壳关闭不得改投默认空间", members.calls)
	}
}

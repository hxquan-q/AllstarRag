package handler

// P2 R8 红阶段（C1，Codex #1）：邀请注册失败必须物理删除新账号，
// 回滚使用 detached 短时上下文。
//
// 预期红（实现未修时）：
//   - C1-1 非 forcedDefault 的 AcceptByToken 失败：当前只把 users.tenant_id
//     置 0 并返回 410，账号仍可登录，随后被单租户登录自动补进默认空间；
//     期望 RemoveNewlyCreatedUser 被调用（物理删除）。
//   - C1-2 请求 ctx 已取消：当前把原 ctx 传给回滚，物理删除被取消；
//     期望回滚使用独立 3s 上下文。
// 守卫（预期已绿）：forcedDefault 入组失败已走回滚；正常注册不删除账号。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

type c1RecordingUserService struct {
	interfaces.UserService
	removed    []string
	removeCtx  []c1CtxAtCall
	updateCall []uint64
}

// c1CtxAtCall 在替身被调用的那一刻记录上下文状态。
// 不能在函数返回后再查 ctx：实现里 defer cancel() 会让它事后必然变成已取消，
// 事后检查测不到「调用时是否可用」。
type c1CtxAtCall struct {
	err         error
	hasDeadline bool
	remaining   time.Duration
}

func (s *c1RecordingUserService) GetUserByEmail(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *c1RecordingUserService) Register(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
	return &types.User{ID: "c1-new-user", Username: req.Username, Email: req.Email, IsActive: true}, nil
}

func (s *c1RecordingUserService) UpdateUser(_ context.Context, user *types.User) error {
	s.updateCall = append(s.updateCall, user.TenantID)
	return nil
}

func (s *c1RecordingUserService) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "access", "refresh", nil
}

func (s *c1RecordingUserService) RemoveNewlyCreatedUser(ctx context.Context, id string) error {
	s.removed = append(s.removed, id)
	s.removedCtxSnapshot(ctx)
	return nil
}

func (s *c1RecordingUserService) removedCtxSnapshot(ctx context.Context) {
	snap := c1CtxAtCall{err: ctx.Err()}
	if deadline, ok := ctx.Deadline(); ok {
		snap.hasDeadline = true
		snap.remaining = time.Until(deadline)
	}
	s.removeCtx = append(s.removeCtx, snap)
}

type c1InvitationService struct {
	interfaces.TenantInvitationService
	lookup *types.TenantInvitation
	accept error
}

func (s *c1InvitationService) LookupByToken(context.Context, string) (*types.TenantInvitation, error) {
	if s.lookup == nil {
		return &types.TenantInvitation{
			ID:        1,
			TenantID:  42,
			Role:      types.TenantRoleViewer,
			Status:    types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		}, nil
	}
	return s.lookup, nil
}

func (s *c1InvitationService) AcceptByToken(context.Context, string, string) (*types.TenantMember, error) {
	if s.accept != nil {
		return nil, s.accept
	}
	return &types.TenantMember{TenantID: 42, Role: types.TenantRoleViewer}, nil
}

func (s *c1InvitationService) ReserveRegistrationQuota(context.Context, uint64) error { return nil }
func (s *c1InvitationService) ReleaseRegistrationQuota(context.Context, uint64) error { return nil }

type c1MemberService struct {
	interfaces.TenantMemberService
	err error
}

func (s *c1MemberService) AddMember(
	context.Context, string, uint64, types.TenantRole, *string,
) (*types.TenantMember, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &types.TenantMember{TenantID: 10024, Role: types.TenantRoleViewer}, nil
}

func c1Router(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)
	return r
}

func c1Post(t *testing.T, r *gin.Engine) *httptest.ResponseRecorder {
	t.Helper()
	body := []byte(`{"token":"c1-token","email":"c1@example.com","username":"c1","password":"supersecret1"}`)
	req := httptest.NewRequest(http.MethodPost, "/auth/register-by-invite", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// C1-1（预期红）：非默认空间邀请在 AcceptByToken 失败后，账号必须物理删除。
func TestP2R8C1AcceptFailureHardDeletesNewAccount(t *testing.T) {
	users := &c1RecordingUserService{}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &c1InvitationService{accept: errors.New("revoked during registration")},
	}
	w := c1Post(t, c1Router(h))
	if w.Code != http.StatusGone {
		t.Fatalf("status=%d body=%s, want 410", w.Code, w.Body.String())
	}
	if len(users.removed) != 1 || users.removed[0] != "c1-new-user" {
		t.Fatalf("removed=%v, want 账号被物理删除（当前实现保留可登录账号）", users.removed)
	}
	// 失败账号不得停留在任何可用空间：不允许仅“修回 tenantless 后仍可登录”。
	if len(users.updateCall) > 0 && users.updateCall[len(users.updateCall)-1] != 0 {
		t.Fatalf("update calls=%v, want 回滚后不残留租户绑定", users.updateCall)
	}
}

// C1-2（预期红）：请求 ctx 已取消时，回滚仍必须用独立上下文执行。
func TestP2R8C1RollbackUsesDetachedContext(t *testing.T) {
	users := &c1RecordingUserService{}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	rollbackNewlyCreatedUser(canceled, users, "c1-canceled")

	if len(users.removed) != 1 {
		t.Fatalf("removed=%v, want 物理删除被调用", users.removed)
	}
	// 以下均为删除被调用那一刻的快照。请求 ctx 已取消，调用时仍未取消
	// 即证明回滚上下文与请求 ctx 解耦。
	atCall := users.removeCtx[len(users.removeCtx)-1]
	if atCall.err != nil {
		t.Fatalf("删除被调用时回滚上下文已被取消（err=%v）；请求取消后清理必须仍能执行", atCall.err)
	}
	if !atCall.hasDeadline {
		t.Fatal("回滚上下文缺少超时；应复用项目短时清理模式（约 3s）")
	}
	if atCall.remaining <= 0 || atCall.remaining > 3*time.Second {
		t.Fatalf("调用时回滚超时剩余 %v，期望 (0, 3s] 的 detached 清理窗口", atCall.remaining)
	}
}

// C1-3（守卫，预期绿）：forcedDefault 入组失败已有回滚，不允许残留账号。
func TestP2R8C1ForcedDefaultJoinFailureKeepsNoResidual(t *testing.T) {
	users := &c1RecordingUserService{}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &c1InvitationService{
			lookup: &types.TenantInvitation{
				ID:        1,
				TenantID:  20000,
				Role:      types.TenantRoleAdmin,
				Status:    types.TenantInvitationStatusPending,
				ExpiresAt: time.Now().Add(time.Hour),
			},
		},
		memberService: &c1MemberService{err: errors.New("join failed")},
		singleTenant:  r2ScopeShell{enabled: true},
	}
	w := c1Post(t, c1Router(h))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want 500", w.Code, w.Body.String())
	}
	if len(users.removed) != 1 {
		t.Fatalf("removed=%v, want 强制默认空间失败后物理删除", users.removed)
	}
}

// C1-4（守卫，预期绿）：正常注册成功时不得删除账号。
func TestP2R8C1SuccessfulRegistrationKeepsAccount(t *testing.T) {
	users := &c1RecordingUserService{}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &c1InvitationService{},
	}
	w := c1Post(t, c1Router(h))
	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", w.Code, w.Body.String())
	}
	if len(users.removed) != 0 {
		t.Fatalf("removed=%v, 成功注册不得删除账号", users.removed)
	}
}

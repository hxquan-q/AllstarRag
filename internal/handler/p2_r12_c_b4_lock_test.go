package handler

// P2 fix_round 12 R12-C 红阶段（后端 medium B4）：
//   - CreateMemberAccount 入组失败、物理删除回滚失败后，会调用
//     disableNewlyCreatedUser → SetUserActive(false)；SetUserActive 抢的是
//     pre provision 锁，争用超时会返回错误。
//   - 本文件锁「锁获取失败/超时 → handler 返回非 2xx（按现有映射）」，
//     并补 B4 真红：disableNewlyCreatedUser 遇到可重试错误必须有界重试，
//     不得只调用一次就静默放弃。
//
// 本文件只改测试，不碰实现。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// doStatusJSON 发送系统管理员状态请求。
func doStatusJSON(t *testing.T, r *gin.Engine, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/system/admin/users/status", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// p2r12CB4LockFailUserService 在回滚停用阶段返回 provision 锁超时错误。
type p2r12CB4LockFailUserService struct {
	p2r10RollbackUserService
	disableErr error
}

func (s *p2r12CB4LockFailUserService) SetUserActive(
	_ context.Context, userID, _ string, active bool,
) (*types.User, error) {
	s.disable = append(s.disable, p2r10DisableCall{userID: userID, active: active})
	if s.disableErr != nil {
		return nil, s.disableErr
	}
	return &types.User{ID: userID, IsActive: active}, nil
}

// B4 守卫（预期绿）：回滚停用拿到锁超时错误时，handler 仍必须返回非 2xx，
// 且不得把失败当成功。
func TestP2R12CB4CreateMemberLockTimeoutReturnsNon2xx(t *testing.T) {
	us := &p2r12CB4LockFailUserService{
		p2r10RollbackUserService: p2r10RollbackUserService{
			removeErr: errors.New("hard delete failed (injected)"),
		},
		disableErr: errors.New("timed out acquiring owner provisioning lock (injected)"),
	}
	ms := &accountTestMemberService{add: func(
		context.Context, string, uint64, types.TenantRole, *string,
	) (*types.TenantMember, error) {
		return nil, errors.New("add member failed (injected)")
	}}
	h := NewTenantMemberHandler(ms, us)

	w := doAccountJSON(t, p2r10CreateMemberRouter(h), http.MethodPost, "/tenants/1/members/create",
		validCreateBody(types.TenantRoleViewer),
		accountCtxOpts{userID: "u-owner", role: types.TenantRoleOwner})
	require.GreaterOrEqual(t, w.Code, 400,
		"入组失败 + 回滚停用锁超时不得返回 2xx；实际 %d body=%s", w.Code, w.Body.String())
	require.NotEmpty(t, us.disable,
		"删除回滚失败后仍必须尝试停用账号至少一次；实际 %+v", us.disable)
	require.False(t, us.disable[len(us.disable)-1].active,
		"最后一次停用必须以 active=false 调用；实际 %+v", us.disable)
}

// B4 守卫（预期绿）：系统管理员状态入口对 SetUserActive 的锁超时错误返回 5xx。
func TestP2R12CB4SetUserStatusLockTimeoutReturns5xx(t *testing.T) {
	svc := &setUserStatusService{
		err: errors.New("timed out acquiring owner provisioning lock (injected)"),
	}
	h := &SystemHandler{userSvc: svc}
	r := statusRouter(h, "admin-1")

	w := doStatusJSON(t, r, `{"user_id":"u2","is_active":false}`)
	require.GreaterOrEqual(t, w.Code, 400,
		"SetUserActive 锁超时必须映射为非 2xx；实际 %d body=%s", w.Code, w.Body.String())
}

// p2r12CB4RetryUserService 模拟 provision 锁争用：前 failRemaining 次
// SetUserActive 返回可重试错误，之后成功并记录本次 active 值。
type p2r12CB4RetryUserService struct {
	interfaces.UserService
	failRemaining int
	calls         []bool
}

func (s *p2r12CB4RetryUserService) SetUserActive(
	_ context.Context, userID, _ string, active bool,
) (*types.User, error) {
	s.calls = append(s.calls, active)
	if s.failRemaining > 0 {
		s.failRemaining--
		return nil, errors.New("timed out acquiring owner provisioning lock (injected)")
	}
	return &types.User{ID: userID, IsActive: active}, nil
}

// B4 真红（预期红）：停用兜底遇到 provision 锁超时这类可重试错误时必须有界
// 重试；只调一次就记日志会让新建账号仍可登录。
func TestP2R12CB4DisableNewlyCreatedUserRetriesRetryableLockError(t *testing.T) {
	svc := &p2r12CB4RetryUserService{failRemaining: 1}

	disableNewlyCreatedUser(svc, "u1")

	require.GreaterOrEqual(t, len(svc.calls), 2,
		"可重试的锁超时不得只调用一次 SetUserActive 就放弃；实际 calls=%v", svc.calls)
	require.False(t, svc.calls[len(svc.calls)-1],
		"重试成功后最后一次必须把账号置为不可登录（active=false）；实际 calls=%v", svc.calls)
}

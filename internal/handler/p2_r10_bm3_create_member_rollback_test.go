package handler

// P2 fix_round 10 红阶段（B-M3）：CreateMemberAccount 回滚兜底。
//
// 合并报告：handler/newly_created_user_rollback.go:45 已有 disableNewlyCreatedUser
// 兜底，但 CreateMemberAccount 的入组失败回滚分支仍只记日志——物理删除失败
// 后账号仍可登录，单租户登录会再把孤儿账号补进默认空间。期望：回滚删除失败
// 时复用 disableNewlyCreatedUser，把账号置为不可登录（SetUserActive false）。
//
// 守卫：回滚删除成功时不得额外停用账号。

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// p2r10RollbackUserService 复用 accountTestUserService 的建号行为，补上
// NewlyCreatedUserRemover 与 SetUserActive 的调用记录。
type p2r10RollbackUserService struct {
	accountTestUserService
	removeErr error
	disable   []p2r10DisableCall
}

type p2r10DisableCall struct {
	userID string
	active bool
}

func (s *p2r10RollbackUserService) RemoveNewlyCreatedUser(context.Context, string) error {
	return s.removeErr
}

func (s *p2r10RollbackUserService) SetUserActive(
	_ context.Context, userID, _ string, active bool,
) (*types.User, error) {
	s.disable = append(s.disable, p2r10DisableCall{userID: userID, active: active})
	return &types.User{ID: userID, IsActive: active}, nil
}

func p2r10CreateMemberRouter(h *TenantMemberHandler) *gin.Engine {
	return accountTestRouter(h)
}

// B-M3（预期红）：AddMember 失败且物理删除回滚失败时，必须停用新账号。
func TestP2R10BM3CreateMemberRollbackFailureDisablesUser(t *testing.T) {
	us := &p2r10RollbackUserService{
		removeErr: errors.New("hard delete failed (injected)"),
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
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("入组失败应返回 500，实际 %d body=%s", w.Code, w.Body.String())
	}
	if len(us.disable) != 1 {
		t.Fatalf("删除回滚失败时必须调用 disableNewlyCreatedUser 一次，实际 disable=%+v", us.disable)
	}
	if us.disable[0].userID != "u-new" {
		t.Fatalf("停用目标必须是新建账号 u-new，实际 %q", us.disable[0].userID)
	}
	if us.disable[0].active {
		t.Fatalf("兜底必须把账号置为不可登录（active=false），实际 %+v", us.disable[0])
	}
}

// B-M3 守卫：回滚删除成功时不得额外停用账号。
func TestP2R10BM3GuardSuccessfulRollbackDoesNotDisable(t *testing.T) {
	us := &p2r10RollbackUserService{}
	ms := &accountTestMemberService{add: func(
		context.Context, string, uint64, types.TenantRole, *string,
	) (*types.TenantMember, error) {
		return nil, errors.New("add member failed (injected)")
	}}
	h := NewTenantMemberHandler(ms, us)

	w := doAccountJSON(t, p2r10CreateMemberRouter(h), http.MethodPost, "/tenants/1/members/create",
		validCreateBody(types.TenantRoleViewer),
		accountCtxOpts{userID: "u-owner", role: types.TenantRoleOwner})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("入组失败应返回 500，实际 %d body=%s", w.Code, w.Body.String())
	}
	if len(us.disable) != 0 {
		t.Fatalf("删除成功后不得再停用账号，实际 disable=%+v", us.disable)
	}
}

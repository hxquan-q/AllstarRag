package handler

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：L-B1。
//
// 合并报告 Low（原 logic-backend L1）：删号回滚失败时没有兜底。外壳开启时，
// 残留账号下次登录会被自动加入默认空间。回滚失败必须退一步把账号置为
// 不可登录（IsActive=false），并用独立短时 ctx、记录日志。
//
// 本文件锁行为契约：删号（物理删除或 DeleteUser）失败后，回滚必须通过
// UpdateUser(IsActive=false) 或 SetUserActive(..., false) 使账号不可登录。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type p2ExtLb1CtxSnapshot struct {
	err         error
	hasDeadline bool
}

// p2ExtLb1Recorder 记录兜底调用；用组合而非嵌入，避免与
// interfaces.UserService 的同名方法产生选择歧义。
type p2ExtLb1Recorder struct {
	updated      []*types.User
	setActiveIDs []string
	setActiveVal []bool
	ctxSnapshots []p2ExtLb1CtxSnapshot
}

func (r *p2ExtLb1Recorder) record(ctx context.Context) {
	snap := p2ExtLb1CtxSnapshot{err: ctx.Err()}
	if _, ok := ctx.Deadline(); ok {
		snap.hasDeadline = true
	}
	r.ctxSnapshots = append(r.ctxSnapshots, snap)
}

func (r *p2ExtLb1Recorder) updateUser(ctx context.Context, user *types.User) error {
	r.record(ctx)
	cp := *user
	r.updated = append(r.updated, &cp)
	return nil
}

func (r *p2ExtLb1Recorder) setUserActive(
	ctx context.Context, userID, _ string, active bool,
) (*types.User, error) {
	r.record(ctx)
	r.setActiveIDs = append(r.setActiveIDs, userID)
	r.setActiveVal = append(r.setActiveVal, active)
	return &types.User{ID: userID, IsActive: active}, nil
}

// p2ExtLb1RemoverFailService 模拟生产路径：实现了 NewlyCreatedUserRemover，
// 物理删除失败。
type p2ExtLb1RemoverFailService struct {
	interfaces.UserService
	rec p2ExtLb1Recorder
}

func (s *p2ExtLb1RemoverFailService) RemoveNewlyCreatedUser(
	context.Context, string,
) error {
	return errors.New("hard delete newly created user failed (injected)")
}

func (s *p2ExtLb1RemoverFailService) UpdateUser(ctx context.Context, u *types.User) error {
	return s.rec.updateUser(ctx, u)
}

func (s *p2ExtLb1RemoverFailService) SetUserActive(
	ctx context.Context, userID, actorID string, active bool,
) (*types.User, error) {
	return s.rec.setUserActive(ctx, userID, actorID, active)
}

func (s *p2ExtLb1RemoverFailService) GetUserByID(_ context.Context, id string) (*types.User, error) {
	return &types.User{ID: id, IsActive: true}, nil
}

func (s *p2ExtLb1RemoverFailService) DeleteUser(context.Context, string) error {
	return errors.New("delete user failed (injected)")
}

// p2ExtLb1DeleteFailService 模拟没有物理删除能力的替身：退回 DeleteUser 也失败。
type p2ExtLb1DeleteFailService struct {
	interfaces.UserService
	rec p2ExtLb1Recorder
}

func (s *p2ExtLb1DeleteFailService) DeleteUser(context.Context, string) error {
	return errors.New("delete user failed (injected)")
}

func (s *p2ExtLb1DeleteFailService) UpdateUser(ctx context.Context, u *types.User) error {
	return s.rec.updateUser(ctx, u)
}

func (s *p2ExtLb1DeleteFailService) SetUserActive(
	ctx context.Context, userID, actorID string, active bool,
) (*types.User, error) {
	return s.rec.setUserActive(ctx, userID, actorID, active)
}

func (s *p2ExtLb1DeleteFailService) GetUserByID(_ context.Context, id string) (*types.User, error) {
	return &types.User{ID: id, IsActive: true}, nil
}

func requireP2ExtLb1Disabled(t *testing.T, rec *p2ExtLb1Recorder, userID string) {
	t.Helper()
	disabled := false
	for _, u := range rec.updated {
		if u.ID == userID && !u.IsActive {
			disabled = true
		}
	}
	for i, id := range rec.setActiveIDs {
		if id == userID && i < len(rec.setActiveVal) && !rec.setActiveVal[i] {
			disabled = true
		}
	}
	require.True(t, disabled,
		"删号回滚失败后必须把账号置为不可登录（UpdateUser IsActive=false 或 SetUserActive false）")
	require.NotEmpty(t, rec.ctxSnapshots, "兜底调用必须真实发生")
	last := rec.ctxSnapshots[len(rec.ctxSnapshots)-1]
	require.NoError(t, last.err,
		"兜底必须使用与请求生命周期解耦的独立 ctx")
	require.True(t, last.hasDeadline, "兜底 ctx 必须带短时超时")
}

// L-B1-1a（预期红）：物理删除失败 → 账号必须被置为不可登录。
func TestP2ExtL1RemoverFailureDisablesAccount(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	svc := &p2ExtLb1RemoverFailService{}
	rollbackNewlyCreatedUser(canceled, svc, "p2-ext-lb1-remover")

	requireP2ExtLb1Disabled(t, &svc.rec, "p2-ext-lb1-remover")
}

// L-B1-1b（预期红）：退回 DeleteUser 也失败 → 同样必须置为不可登录。
func TestP2ExtL1DeleteFailureDisablesAccount(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	svc := &p2ExtLb1DeleteFailService{}
	rollbackNewlyCreatedUser(canceled, svc, "p2-ext-lb1-delete")

	requireP2ExtLb1Disabled(t, &svc.rec, "p2-ext-lb1-delete")
}

// L-B1-1c（守卫，预期绿）：删除成功时不得也没有必要停用账号。
func TestP2ExtL1SuccessfulRemovalDoesNotDisable(t *testing.T) {
	svc := &p2ExtLb1RemoverOKService{}
	rollbackNewlyCreatedUser(context.Background(), svc, "p2-ext-lb1-ok")
	require.Empty(t, svc.rec.updated, "删除成功时不应再写用户行")
	require.Empty(t, svc.rec.setActiveIDs, "删除成功时不应再改账号状态")
}

type p2ExtLb1RemoverOKService struct {
	interfaces.UserService
	rec     p2ExtLb1Recorder
	removed []string
}

func (s *p2ExtLb1RemoverOKService) RemoveNewlyCreatedUser(_ context.Context, id string) error {
	s.removed = append(s.removed, id)
	return nil
}

func (s *p2ExtLb1RemoverOKService) UpdateUser(ctx context.Context, u *types.User) error {
	return s.rec.updateUser(ctx, u)
}

func (s *p2ExtLb1RemoverOKService) SetUserActive(
	ctx context.Context, userID, actorID string, active bool,
) (*types.User, error) {
	return s.rec.setUserActive(ctx, userID, actorID, active)
}

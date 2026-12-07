package handler

// P2 fix_round 12 R12-R3 红阶段（B4b）：停用兜底的单次尝试预算。
//
// 来源：Codex P2-R12-B4-BUDGET-37D1；06-review-fixes.md「P2 R12-R3」B4b。
//
// 现状 disableNewlyCreatedUser 让 3 次尝试共用一个 3s ctx：第一次尝试真的
// 耗尽预算（例如 SetUserActive 抢锁阻塞到 ctx 到期）后，后续重试拿到的
// ctx 已经过期，重试形同虚设。期望每次尝试有更短的独立时限，给后续留出
// 有效预算：首次耗尽单次预算后，第二次能成功停用。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2R12R3B4bUserService 第一次 SetUserActive 一直阻塞到 ctx 到期（模拟
// 真实耗尽单次预算），之后只要拿到未过期的 ctx 就成功。
type p2R12R3B4bUserService struct {
	interfaces.UserService

	calls            int
	firstExhausted   bool
	secondWithBudget bool
	success          bool
}

func (s *p2R12R3B4bUserService) SetUserActive(
	ctx context.Context, userID, _ string, active bool,
) (*types.User, error) {
	s.calls++
	if s.calls == 1 {
		<-ctx.Done()
		s.firstExhausted = true
		return nil, ctx.Err()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if active {
		return &types.User{ID: userID, IsActive: true}, nil
	}
	s.secondWithBudget = true
	s.success = true
	return &types.User{ID: userID, IsActive: false}, nil
}

// B4b-1（预期红）：首次尝试真实耗尽单次预算后，后续尝试必须仍有有效预算
// 并最终把账号停用。
func TestP2R12R3B4bFirstAttemptExhaustsOwnBudgetThenSucceeds(t *testing.T) {
	svc := &p2R12R3B4bUserService{}

	done := make(chan struct{})
	go func() {
		disableNewlyCreatedUser(svc, "u-r3-b4b")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("disableNewlyCreatedUser 超过 10s 未返回；单次尝试预算可能无界")
	}

	require.True(t, svc.firstExhausted, "前置：第一次尝试应真实耗尽自己的预算")
	require.GreaterOrEqual(t, svc.calls, 2,
		"首次耗尽单次预算后必须继续重试；实际 calls=%d", svc.calls)
	require.True(t, svc.success,
		"首次耗尽单次预算后，第二次必须拿到有效预算并成功停用；calls=%d secondWithBudget=%v",
		svc.calls, svc.secondWithBudget)
}

// B4b 守卫（预期绿）：第一次即成功的正常路径不受影响。
func TestP2R12R3B4bImmediateSuccessGuard(t *testing.T) {
	svc := &p2R12R3B4bUserServiceImmediate{}
	disableNewlyCreatedUser(svc, "u-r3-b4b-ok")
	require.Equal(t, 1, svc.calls, "第一次成功时不应无谓重试")
	require.False(t, svc.lastActive, "停用兜底必须传 active=false")
}

type p2R12R3B4bUserServiceImmediate struct {
	interfaces.UserService
	calls      int
	lastActive bool
}

func (s *p2R12R3B4bUserServiceImmediate) SetUserActive(
	_ context.Context, userID, _ string, active bool,
) (*types.User, error) {
	s.calls++
	s.lastActive = active
	return &types.User{ID: userID, IsActive: active}, nil
}

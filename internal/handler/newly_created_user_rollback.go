package handler

// P2 CP3（A7）：建号流程回滚统一用物理删除。
//
// 邀请注册等路径在「账号已建、成员关系/归属写入失败」时回滚新账号。
// 软删行仍占用 users.email / users.username 的全表唯一索引，同邮箱
// 重试会永久冲突；生产 UserService 实现了 NewlyCreatedUserRemover，
// 测试替身没有时退回软删保持既有行为。

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// rollbackNewlyCreatedUser 删除刚创建、尚未入组的用户行。
//
// 回滚必须与请求生命周期解耦：客户端断开或 ctx 取消时仍要完成清理，
// 否则会留下可登录的半成品账号。这里复用项目已有的短时清理模式
// （独立 3s 上下文，与邀请名额释放同口径）。
//
// L-B1：物理删除失败时不能只记日志。外壳开启后，残留账号下次登录会被
// 自动补进默认空间；这里退一步把账号置为不可登录（is_active=false），
// 同样使用独立短时 ctx。UpdateUser 对 tenantless 行会 Omit is_active，
// 所以必须走 SetUserActive。
func rollbackNewlyCreatedUser(_ context.Context, svc interfaces.UserService, userID string) {
	if userID == "" {
		return
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	if remover, ok := svc.(interfaces.NewlyCreatedUserRemover); ok {
		err = remover.RemoveNewlyCreatedUser(rollbackCtx, userID)
	} else {
		err = svc.DeleteUser(rollbackCtx, userID)
	}
	if err == nil {
		return
	}
	logger.Errorf(rollbackCtx,
		"rollback delete of newly created user failed: user=%s err=%v", userID, err)
	disableNewlyCreatedUser(svc, userID)
}

// 停用兜底的重试参数：SetUserActive 抢的是 pre provision 锁，争用/超时这类
// 可重试错误只尝试一次会让新建账号仍可登录（B4）。重试有界、间隔很短，
// 且共用同一个独立短时预算，不会长时间阻塞请求。
//
// B4b：每次尝试还有更短的单次时限。若三次共用 3s 上下文，第一次尝试真的
// 耗尽预算后，后续重试拿到的 ctx 已经过期，重试形同虚设；单次时限给后续
// 尝试留出有效预算。
const (
	disableUserAttempts       = 3
	disableUserRetryGap       = 100 * time.Millisecond
	disableUserTotalBudget    = 3 * time.Second
	disableUserAttemptTimeout = time.Second
)

// disableNewlyCreatedUser 是删除失败后的兜底：把账号置为不可登录。
// 用独立 ctx（删除失败可能已耗尽原回滚 ctx）；SetUserActive 会真正持久化
// is_active 并吊销既有会话。锁争用/超时等错误做有界重试（B4），每次尝试
// 用独立的更短时限（B4b），最终仍失败才记日志。
func disableNewlyCreatedUser(svc interfaces.UserService, userID string) {
	totalCtx, cancelTotal := context.WithTimeout(context.Background(), disableUserTotalBudget)
	defer cancelTotal()
	var lastErr error
	for attempt := 0; attempt < disableUserAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(disableUserRetryGap)
		}
		if totalCtx.Err() != nil {
			break
		}
		attemptCtx, cancelAttempt := context.WithTimeout(totalCtx, disableUserAttemptTimeout)
		_, err := svc.SetUserActive(attemptCtx, userID, "", false)
		cancelAttempt()
		if err == nil {
			return
		}
		lastErr = err
	}
	logger.Errorf(totalCtx,
		"disable rollback user failed after %d attempts: user=%s err=%v",
		disableUserAttempts, userID, lastErr)
}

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
func rollbackNewlyCreatedUser(_ context.Context, svc interfaces.UserService, userID string) {
	if userID == "" {
		return
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if remover, ok := svc.(interfaces.NewlyCreatedUserRemover); ok {
		if err := remover.RemoveNewlyCreatedUser(rollbackCtx, userID); err != nil {
			logger.Errorf(rollbackCtx,
				"hard-delete rollback of newly created user failed: user=%s err=%v", userID, err)
		}
		return
	}
	if err := svc.DeleteUser(rollbackCtx, userID); err != nil {
		logger.Warnf(rollbackCtx, "rollback of newly created user failed: user=%s err=%v", userID, err)
	}
}

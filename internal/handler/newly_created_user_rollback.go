package handler

// P2 CP3（A7）：建号流程回滚统一用物理删除。
//
// 邀请注册等路径在「账号已建、成员关系/归属写入失败」时回滚新账号。
// 软删行仍占用 users.email / users.username 的全表唯一索引，同邮箱
// 重试会永久冲突；生产 UserService 实现了 NewlyCreatedUserRemover，
// 测试替身没有时退回软删保持既有行为。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// rollbackNewlyCreatedUser 删除刚创建、尚未入组的用户行。
func rollbackNewlyCreatedUser(ctx context.Context, svc interfaces.UserService, userID string) {
	if userID == "" {
		return
	}
	if remover, ok := svc.(interfaces.NewlyCreatedUserRemover); ok {
		if err := remover.RemoveNewlyCreatedUser(ctx, userID); err != nil {
			logger.Errorf(ctx,
				"hard-delete rollback of newly created user failed: user=%s err=%v", userID, err)
		}
		return
	}
	if err := svc.DeleteUser(ctx, userID); err != nil {
		logger.Warnf(ctx, "rollback of newly created user failed: user=%s err=%v", userID, err)
	}
}

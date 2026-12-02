package service

// P2 R8b（D1）：邀请接受的补偿收尾。
//
// 接受路径先写成员、后消耗邀请。邀请状态更新失败时，函数会返回错误，
// 但成员写入已经提交；若不做补偿，用户会拿到未经验证的权限（新成员留
// 在 active，或既有成员被提前升级）。这里按接受前的成员行快照回滚：
//   - 新成员：软删刚写入的成员行；
//   - 既有成员：恢复接受前的角色 / 状态 / joined_at / invited_by。
// 邀请本身仍是 pending（MarkStatusIfPending 失败未写入），可直接重试。
// 补偿是尽力而为，失败只记日志，不覆盖原始错误。

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// invitationMembershipCompensator 是会员服务「补偿邀请接受」的可选窄接口。
// 真实会员服务实现它；只实现主接口的测试替身不会走到补偿分支。
type invitationMembershipCompensator interface {
	compensateInvitationMembership(
		ctx context.Context,
		userID string,
		tenantID uint64,
		previous *types.TenantMember,
	) error
}

// invitationMembershipRestorer 是仓储「恢复成员行快照」的可选窄接口。
type invitationMembershipRestorer interface {
	RestoreInvitationMembership(ctx context.Context, previous *types.TenantMember) error
}

// compensateAcceptedMembership 在 mark 失败后把成员行恢复到接受前状态。
// previous 为 nil 表示本次新建了成员行，需要移除。
func (s *tenantInvitationService) compensateAcceptedMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	previous *types.TenantMember,
) {
	compensator, ok := s.memberSvc.(invitationMembershipCompensator)
	if !ok {
		logger.Errorf(ctx,
			"invitation %d accepted but membership cannot be compensated: service lacks capability",
			inv.ID)
		return
	}
	if err := compensator.compensateInvitationMembership(ctx, userID, inv.TenantID, previous); err != nil {
		logger.Errorf(ctx,
			"invitation %d accepted but membership compensation failed: %v", inv.ID, err)
	}
}

// compensateInvitationMembership 把成员行恢复到接受邀请前的快照。
func (s *tenantMemberService) compensateInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
) error {
	if previous == nil {
		return s.repo.SoftDelete(ctx, userID, tenantID)
	}
	restorer, ok := s.repo.(invitationMembershipRestorer)
	if !ok {
		return errors.New("membership repository cannot restore invitation compensation state")
	}
	return restorer.RestoreInvitationMembership(ctx, previous)
}

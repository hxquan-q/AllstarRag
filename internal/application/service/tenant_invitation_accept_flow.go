package service

// P2 R8（C6/C7）：邀请接受的「先写成员、后消耗邀请」收尾逻辑。
//
// 独立成文件：tenant_invitation.go 已超过 500 行，把这些新流程放在这里，
// 避免在既有大文件里扩大切口。两条路径（加锁 / 无锁、收件箱 / token）
// 共用同一套语义：
//   - 成员写入或角色应用成功后才 MarkStatusIfPending；
//   - 失败时邀请保持 pending，用户可以重试。

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// acceptExistingInvitationMembership 把邀请应用到目标空间既有 active/invited
// 成员行，成功后才把邀请标记为 accepted。
func (s *tenantInvitationService) acceptExistingInvitationMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) (*types.TenantMember, error) {
	// D1：先留接受前快照；mark 失败时按快照回滚角色/状态。
	previous, err := s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
	if err != nil {
		return nil, err
	}
	member, err := s.applyToExistingMembershipForUser(ctx, inv, userID)
	if err != nil {
		logger.Errorf(ctx,
			"invitation %d accepted but existing membership update failed: %v", inv.ID, err)
		return nil, err
	}
	if err := s.markInvitationAccepted(ctx, inv); err != nil {
		s.compensateAcceptedMembership(ctx, inv, userID, previous)
		return nil, err
	}
	s.emitInvitationAccepted(ctx, inv)
	return member, nil
}

// acceptNewInvitationMembership 处理新建成员行的结果：写入失败时按「已是
// 成员」幂等处理（并发场景），最后统一 mark。
func (s *tenantInvitationService) acceptNewInvitationMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	member *types.TenantMember,
	addErr error,
) (*types.TenantMember, error) {
	// previous 记录接受前的成员行；nil 表示本次新建了成员行（D1 补偿用）。
	var previous *types.TenantMember
	if addErr != nil {
		if !errors.Is(addErr, ErrMembershipAlreadyExists) {
			logger.Errorf(ctx,
				"invitation %d accepted but tenant_members insert failed: %v", inv.ID, addErr)
			return nil, addErr
		}
		var getErr error
		previous, getErr = s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
		if getErr != nil {
			return nil, getErr
		}
		applied, applyErr := s.applyToExistingMembershipForUser(ctx, inv, userID)
		if applyErr != nil {
			logger.Errorf(ctx,
				"invitation %d accepted but existing membership update failed: %v", inv.ID, applyErr)
			return nil, applyErr
		}
		member = applied
	}
	if err := s.markInvitationAccepted(ctx, inv); err != nil {
		s.compensateAcceptedMembership(ctx, inv, userID, previous)
		return nil, err
	}
	s.emitInvitationAccepted(ctx, inv)
	return member, nil
}

// markInvitationAccepted 是 C6 的消费点：成员写入成功后才会走到这里。
func (s *tenantInvitationService) markInvitationAccepted(
	ctx context.Context,
	inv *types.TenantInvitation,
) error {
	if err := s.repo.MarkStatusIfPending(
		ctx, inv.ID, types.TenantInvitationStatusAccepted, s.now(),
	); err != nil {
		return ErrInvitationNotPending
	}
	return nil
}

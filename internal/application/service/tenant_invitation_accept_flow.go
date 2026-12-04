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
	member, written, err := s.applyToExistingMembershipForUser(ctx, inv, userID)
	if err != nil {
		logger.Errorf(ctx,
			"invitation %d accepted but existing membership update failed: %v", inv.ID, err)
		// H3：写入可能已经提交、随后回读失败；按接受前快照补偿，避免
		// 留下「权限已生效但邀请仍 pending」。H-B2：written 为 nil 表示
		// 本请求没有确认写入，补偿直接 no-op。
		s.compensateAcceptedMembership(ctx, inv, userID, previous, written)
		return nil, err
	}
	if err := s.markInvitationAccepted(ctx, inv); err != nil {
		s.compensateAcceptedMembership(ctx, inv, userID, previous, written)
		return nil, err
	}
	s.emitInvitationAccepted(ctx, inv)
	return member, nil
}

// acceptNewInvitationMembership 处理新建成员行的结果：写入失败时按「已是
// 成员」幂等处理（并发场景），最后统一 mark。
//
// previous 是调用方在写成员之前读取的接受前快照（含软删行）；nil 表示
// 本次新建了成员行，补偿时物理清理（E1）。
func (s *tenantInvitationService) acceptNewInvitationMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	previous *types.TenantMember,
	member *types.TenantMember,
	addErr error,
) (*types.TenantMember, error) {
	// H-B2：只有本请求确认发生的写入才进入补偿范围。
	written := membershipWriteFromAdd(inv, previous, member, addErr)
	if addErr != nil {
		if !errors.Is(addErr, ErrMembershipAlreadyExists) {
			logger.Errorf(ctx,
				"invitation %d accepted but tenant_members insert failed: %v", inv.ID, addErr)
			// H3：复活/写入可能已经提交、随后（回读等）报错；有接受前快照时
			// 按快照补偿，不能把未确认的权限留在 active。
			s.compensateAcceptedMembership(ctx, inv, userID, previous, written)
			return nil, addErr
		}
		// 快照为 nil 说明写入前该 pair 没有行；并发插入被唯一键拦下时
		// 补读当前行作为补偿快照。
		if previous == nil {
			var getErr error
			previous, getErr = s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
			if getErr != nil {
				return nil, getErr
			}
		}
		applied, applyWritten, applyErr := s.applyToExistingMembershipForUser(ctx, inv, userID)
		if applyErr != nil {
			logger.Errorf(ctx,
				"invitation %d accepted but existing membership update failed: %v", inv.ID, applyErr)
			// H3：与上面的写入失败同口径，回读失败也要按快照补偿。
			s.compensateAcceptedMembership(ctx, inv, userID, previous, applyWritten)
			return nil, applyErr
		}
		member = applied
		written = applyWritten
	}
	if err := s.markInvitationAccepted(ctx, inv); err != nil {
		s.compensateAcceptedMembership(ctx, inv, userID, previous, written)
		return nil, err
	}
	s.emitInvitationAccepted(ctx, inv)
	return member, nil
}

// membershipWriteFromAdd 推导「新增/复活路径本请求确认发生的写入」。
//   - AddMember 成功返回成员行时就是写后状态；
//   - 返回错误且带接受前快照时，复活旧行是「先写后读」，读失败可能已经
//     写入，按写后终态登记；条件补偿会再核对当前行，没写入时不会误回滚；
//   - 没有快照（纯新建）且返回错误时不登记：Create 失败没有单独的回读
//     环节，视为未写入。
func membershipWriteFromAdd(
	inv *types.TenantInvitation,
	previous *types.TenantMember,
	member *types.TenantMember,
	addErr error,
) *types.TenantMember {
	if member != nil {
		return member
	}
	if addErr == nil || errors.Is(addErr, ErrMembershipAlreadyExists) {
		return nil
	}
	if previous != nil {
		return writtenMembershipState(previous, inv.Role)
	}
	return nil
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

// finishTokenAcceptOnError 处理分享链接加入失败：既有 active/invited 行
// 按邀请角色复用（C7「只升不降 / 激活」），其它错误原样返回。
// （H2：从 tenant_invitation.go 移入，避免继续扩大上游大文件切口。）
func (s *tenantInvitationService) finishTokenAcceptOnError(
	ctx context.Context,
	inv *types.TenantInvitation,
	newUserID string,
	addErr error,
) (*types.TenantMember, error) {
	if !errors.Is(addErr, ErrMembershipAlreadyExists) {
		logger.Errorf(ctx,
			"share-link %d accept failed for user %s: %v",
			inv.ID, newUserID, addErr)
		return nil, addErr
	}
	if s.roleUpgradeEnabled() {
		applied, applyErr := s.applyTokenRoleToExisting(ctx, inv, newUserID)
		if applyErr != nil {
			// D2：激活/升级失败必须如实返回错误，不能回读旧成员冒充
			// 成功；也不调用 reconcile，避免把同租户实名邀请静默消费掉。
			logger.Errorf(ctx,
				"share-link %d role apply failed for user %s: %v", inv.ID, newUserID, applyErr)
			return nil, applyErr
		}
		if applied != nil {
			return applied, nil
		}
	}
	existing, getErr := s.memberSvc.GetMembership(ctx, newUserID, inv.TenantID)
	if getErr == nil && existing != nil {
		s.reconcilePendingInvitation(ctx, inv.TenantID, newUserID, existing.Role)
		return existing, nil
	}
	logger.Errorf(ctx,
		"share-link %d accept failed for user %s: %v",
		inv.ID, newUserID, addErr)
	return nil, addErr
}

// applyTokenRoleToExisting 把分享链接角色应用到既有 active/invited 行，
// 成功时同步关闭同租户 pending 的直接邀请。
// （H2：从 tenant_invitation.go 移入，避免继续扩大上游大文件切口。）
func (s *tenantInvitationService) applyTokenRoleToExisting(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) (*types.TenantMember, error) {
	applied, _, err := s.applyToExistingMembershipForUser(ctx, inv, userID)
	if err != nil {
		return nil, err
	}
	if applied != nil {
		s.reconcilePendingInvitation(ctx, inv.TenantID, userID, applied.Role)
	}
	return applied, nil
}

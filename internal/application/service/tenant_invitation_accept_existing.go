package service

// P2 CP3（A6/A11）：邀请接受时复用目标空间已有成员行。
//
// 单租户外壳开启后，既有账号登录会先被自动补成默认空间 viewer；历史
// 邀请也可能已经写过 invited 行。Accept 不能因为「已有成员行」把邀请
// 角色丢掉：
//   - active：按邀请角色升级（例如 viewer → admin）；
//   - invited：激活为 active 并写入邀请角色。
// 两种情况都算接受成功；其它非 active 状态（suspended/deleted）不走这里，
// 保持既有 AddMember 的语义。

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
)

// hasAcceptableMembership 判断目标空间是否已有可复用的 active/invited 行。
// 调用方在邀请仍是 pending 时调用；返回 true 后应在 MarkStatusIfPending
// 成功后再调用 applyToExistingMembership。
func (s *tenantInvitationService) hasAcceptableMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
) (bool, error) {
	existing, err := s.memberSvc.GetMembership(ctx, inv.InviteeUserID, inv.TenantID)
	if err != nil {
		return false, err
	}
	if existing == nil {
		return false, nil
	}
	return existing.Status == types.TenantMemberStatusActive ||
		existing.Status == types.TenantMemberStatusInvited, nil
}

// applyToExistingMembership 把邀请应用到目标空间的既有成员行，并回读
// 最新行。只处理 active/invited；其它状态返回错误（不应由调用方走到）。
func (s *tenantInvitationService) applyToExistingMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
) (*types.TenantMember, error) {
	existing, err := s.memberSvc.GetMembership(ctx, inv.InviteeUserID, inv.TenantID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errors.New("membership disappeared while accepting invitation")
	}
	switch existing.Status {
	case types.TenantMemberStatusActive:
		// 只升级「非 home 空间」的既有 active 关系：单租户登录会自动把
		// 默认空间补成 viewer，这类关系不是用户 home，接受邀请时应按邀请
		// 角色生效（A6）。用户 home 空间的真实成员关系保持原角色，沿用
		// 「邀请不覆盖真实成员」的既有幂等语义。
		if existing.Role != inv.Role && s.isNonHomeMembership(ctx, inv) {
			if err := s.memberSvc.UpdateRole(ctx, inv.InviteeUserID, inv.TenantID, inv.Role); err != nil {
				return nil, err
			}
		}
	case types.TenantMemberStatusInvited:
		if err := s.activateInvitedMembership(ctx, inv); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("membership is not active or invited")
	}
	updated, err := s.memberSvc.GetMembership(ctx, inv.InviteeUserID, inv.TenantID)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("membership disappeared after applying invitation")
	}
	return updated, nil
}

// isNonHomeMembership 判断邀请目标空间是否不是用户的 home 空间。能确认
// 「非 home」时才允许按邀请角色升级既有 active 关系；读不到 home（测试
// 替身无 userRepo 等）时返回 false，保持既有幂等语义。
func (s *tenantInvitationService) isNonHomeMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
) bool {
	reader, ok := s.memberSvc.(userHomeTenantReader)
	if !ok {
		return false
	}
	home, ok := reader.getUserHomeTenant(ctx, inv.InviteeUserID)
	return ok && home != inv.TenantID
}

// activateInvitedMembership 委托会员服务的可选能力把 invited 行激活。
// 真实会员服务实现该接口；测试替身没有时返回「已是成员」，由调用方按
// 幂等结局处理。
func (s *tenantInvitationService) activateInvitedMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
) error {
	activator, ok := s.memberSvc.(invitedMemberActivator)
	if !ok {
		return ErrMembershipAlreadyExists
	}
	_, err := activator.activateInvited(
		ctx, inv.InviteeUserID, inv.TenantID, inv.Role, inv.InvitedBy)
	return err
}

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
		// 单租户外壳开启时，既有 active 关系按邀请角色「只升不降」：
		// 登录自动补的 viewer 不会抢在邀请前面（A6），admin 也不会被历史
		// viewer 邀请降级。外壳关闭时保持旧幂等语义（角色不变）。
		if s.shouldUpgradeExistingRole(ctx, inv, existing) {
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

// shouldUpgradeExistingRole 判断是否把既有 active 行提升到邀请角色：
//   - 外壳关闭时不做任何改写（旧幂等语义）；
//   - 只升不降，viewer 邀请不得降级 admin/owner；
//   - 只在能确认用户上下文（会员服务可读 home 空间）时改写，测试替身
//     缺少用户仓储时保持既有「不覆盖真实成员」的幂等语义。
func (s *tenantInvitationService) shouldUpgradeExistingRole(
	ctx context.Context,
	inv *types.TenantInvitation,
	existing *types.TenantMember,
) bool {
	if !s.roleUpgradeEnabled() || inv.Role.Level() <= existing.Role.Level() {
		return false
	}
	reader, ok := s.memberSvc.(userHomeTenantReader)
	if !ok {
		return false
	}
	_, known := reader.getUserHomeTenant(ctx, inv.InviteeUserID)
	return known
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

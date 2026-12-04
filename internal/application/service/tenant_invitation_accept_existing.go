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
	"gorm.io/gorm"
)

// hasAcceptableMembership 判断目标空间是否已有可复用的 active/invited 行。
// 调用方在邀请仍是 pending 时调用；返回 true 后应先调用
// applyToExistingMembershipForUser 写入角色，成功后再 MarkStatusIfPending。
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

// applyToExistingMembershipForUser 把邀请应用到目标空间的既有成员行，并回读
// 最新行。只处理 active/invited；其它状态返回错误（不应由调用方走到）。
// userID 显式指定成员行所属用户：分享链接（token 接受）没有 InviteeUserID，
// 接受者是当前登录用户，不能沿用邀请行的空 invitee。
//
// 第二个返回值 written 是本请求确认发生的写入后的成员行状态（H-B2）：写成功
// 后即使回读失败也会返回它，补偿只能撤销这里记录过的写入；没有写入时返回
// nil，补偿必须 no-op，不得回退并发管理员随后写入的角色或复活已移除的行。
//
// 第三个返回值是角色升级路径的写前镜像：它来自 UpdateRoleWithResult 实际
// 读取的 result.Before，比调用方早先的快照更接近写入时刻；补偿恢复快照时
// 优先用它，避免把两次读取之间管理员的独立改动回退掉。其他路径返回 nil，
// 调用方沿用原有快照。
func (s *tenantInvitationService) applyToExistingMembershipForUser(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) (*types.TenantMember, *types.TenantMember, *types.TenantMember, error) {
	existing, err := s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
	if err != nil {
		return nil, nil, nil, err
	}
	if existing == nil {
		return nil, nil, nil, errors.New("membership disappeared while accepting invitation")
	}
	var written, previous *types.TenantMember
	switch existing.Status {
	case types.TenantMemberStatusActive:
		// 单租户外壳开启时，既有 active 关系按邀请角色「只升不降」：
		// 登录自动补的 viewer 不会抢在邀请前面（A6），admin 也不会被历史
		// viewer 邀请降级。外壳关闭时保持旧幂等语义（角色不变）。
		if s.shouldUpgradeExistingRole(ctx, inv, existing) {
			written, previous, err = s.upgradeExistingRoleForInvitation(ctx, inv, userID, existing)
			if err != nil {
				return nil, written, previous, err
			}
		}
	case types.TenantMemberStatusInvited:
		written, err = s.activateInvitedForInvitation(ctx, inv, userID, existing)
		if err != nil {
			if errors.Is(err, ErrMembershipAlreadyExists) {
				return nil, nil, nil, err
			}
			return nil, written, nil, err
		}
	default:
		return nil, nil, nil, errors.New("membership is not active or invited")
	}
	updated, err := s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
	if err != nil {
		return nil, written, previous, err
	}
	if updated == nil {
		return nil, written, previous, errors.New("membership disappeared after applying invitation")
	}
	return updated, written, previous, nil
}

// upgradeExistingRoleForInvitation 把既有 active 行提升到邀请角色，并同时
// 返回写后镜像与写入时刻的写前镜像。会员服务支持结果化写入时两者都来自
// 同一次 UpdateRoleWithResult；测试替身没有该能力时沿用既有行作为写前镜像。
func (s *tenantInvitationService) upgradeExistingRoleForInvitation(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	existing *types.TenantMember,
) (*types.TenantMember, *types.TenantMember, error) {
	if updater, ok := s.memberSvc.(membershipRoleUpdaterWithResult); ok {
		result, err := updater.UpdateRoleWithResult(ctx, userID, inv.TenantID, inv.Role)
		if err != nil {
			return nil, result.Before, err
		}
		if !result.Changed {
			return nil, nil, nil
		}
		return result.After, result.Before, nil
	}
	if err := s.memberSvc.UpdateRole(ctx, userID, inv.TenantID, inv.Role); err != nil {
		return nil, nil, err
	}
	return writtenMembershipState(existing, inv.Role), nil, nil
}

// activateInvitedForInvitation 激活 invited 行并返回本请求确认写入的写后镜像。
// 并发已激活（Changed=false）按「已是成员」交给幂等分支；回读失败但写入已
// 确认时仍返回写后镜像，供补偿使用。
func (s *tenantInvitationService) activateInvitedForInvitation(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	existing *types.TenantMember,
) (*types.TenantMember, error) {
	if activator, ok := s.memberSvc.(invitedMemberActivatorWithResult); ok {
		result, err := activator.activateInvitedWithResult(
			ctx, existing.ID, userID, inv.TenantID, inv.Role, inv.InvitedBy)
		if err != nil {
			return writtenAfterResult(result), err
		}
		if !result.Changed {
			return nil, ErrMembershipAlreadyExists
		}
		// 这里返回补偿指纹，必须是本次 UPDATE 写出的状态；回读结果只用于
		// 展示（resultMember），不能把并发改动当成自己的写入。
		return result.After, nil
	}
	if err := s.activateInvitedMembership(ctx, inv, userID); err != nil {
		if errors.Is(err, ErrMembershipAlreadyExists) {
			return nil, err
		}
		return writtenMembershipState(existing, inv.Role), err
	}
	return writtenMembershipState(existing, inv.Role), nil
}

// writtenMembershipState 构造「本请求写入成功后的成员行」快照：角色取邀请
// 角色，状态 active，deleted_at 清空（复活/激活/升级都是这个终态）。行 ID
// 与 user/tenant 沿用既有行，用于补偿时的条件更新。
func writtenMembershipState(
	existing *types.TenantMember,
	role types.TenantRole,
) *types.TenantMember {
	written := *existing
	written.Role = role
	written.Status = types.TenantMemberStatusActive
	written.DeletedAt = gorm.DeletedAt{}
	return &written
}

// shouldUpgradeExistingRole 判断是否把既有 active 行提升到邀请角色：
//   - 外壳未接线或关闭时不做任何改写（旧幂等语义）；
//   - 只升不降，viewer 邀请不得降级 admin/owner。
//
// C6：这里不再探测用户的 home 空间——该探测的结果从未参与角色判定，
// 反而会在测试替身/局部装配缺少用户仓储时静默丢掉邀请角色。只升不降
// 本身就足以保护既有成员，不需要额外上下文。
func (s *tenantInvitationService) shouldUpgradeExistingRole(
	_ context.Context,
	inv *types.TenantInvitation,
	existing *types.TenantMember,
) bool {
	return s.roleUpgradeEnabled() && inv.Role.Level() > existing.Role.Level()
}

// activateInvitedMembership 委托会员服务的可选能力把 invited 行激活。
// 真实会员服务实现该接口；测试替身没有时返回「已是成员」，由调用方按
// 幂等结局处理。
func (s *tenantInvitationService) activateInvitedMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) error {
	activator, ok := s.memberSvc.(invitedMemberActivator)
	if !ok {
		return ErrMembershipAlreadyExists
	}
	_, err := activator.activateInvited(
		ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy)
	return err
}

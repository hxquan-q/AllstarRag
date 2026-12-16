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
// 第三个返回值是角色升级/激活路径的写前镜像：它来自结果化写入实际读取的
// result.Before（UpdateRoleWithResult / ActivateInvitedWithResult），比调用方
// 早先的快照更接近写入时刻；补偿恢复快照时优先用它，避免把两次读取之间
// 管理员的独立改动回退掉（H4）。其他路径返回 nil，调用方沿用原有快照。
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
			// Cap：写前确认补偿能力可用，避免升级成功后才在补偿阶段发现
			// 无法恢复（写前报错，成员角色保持原值）。
			if err := s.ensureInvitationWriteCompensation(existing); err != nil {
				return nil, nil, existing, err
			}
			written, previous, err = s.upgradeExistingRoleForInvitation(ctx, inv, userID, existing)
			if err != nil {
				return nil, written, previous, err
			}
		}
	case types.TenantMemberStatusInvited:
		// Cap：激活同样需要条件恢复能力；缺失时写前报错，不得先激活再失败。
		if err := s.ensureInvitationWriteCompensation(existing); err != nil {
			return nil, nil, existing, err
		}
		var activatedPrevious *types.TenantMember
		written, activatedPrevious, err = s.activateInvitedForInvitationWithBefore(
			ctx, inv, userID, existing)
		if activatedPrevious != nil {
			previous = activatedPrevious
		}
		// 0 行/并发已在 activateInvitedForInvitationWithBefore 内回读区分：
		// 幂等成功返回 nil error（written=nil），不可用/被降级返回
		// ErrMembershipChanged；这里不再需要单独处理 ErrMembershipAlreadyExists。
		if err != nil {
			return nil, written, previous, err
		}
	default:
		return nil, nil, nil, errors.New("membership is not active or invited")
	}
	updated, err := s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
	if err != nil {
		return nil, written, previous, err
	}
	if updated == nil {
		// 并发移除：不能把「行已消失」当成功消费邀请（RED4-4 / H3）。
		return nil, written, previous, ErrMembershipChanged
	}
	// 消费邀请前的最后读必须仍满足接受条件（RED4-4 / H4）：
	//   - 行必须是 active；
	//   - 单租户「按邀请角色生效」开启时，角色不得低于邀请级别（并发降级
	//     后必须冲突重试）；外壳关闭时保留既有「角色不被覆盖」的幂等语义。
	if updated.Status != types.TenantMemberStatusActive {
		return nil, written, previous, ErrMembershipChanged
	}
	if s.roleUpgradeEnabled() && updated.Role.Level() < inv.Role.Level() {
		return nil, written, previous, ErrMembershipChanged
	}
	return updated, written, previous, nil
}

// upgradeExistingRoleForInvitation 把既有 active 行提升到邀请角色，并同时
// 返回写后镜像与写入时刻的写前镜像。两者来自同一次 UpdateRoleWithResult。
// 会员服务缺少结果化写入能力时写前报错，不再回落旧 UpdateRole 并伪造写后
// 镜像（H2 / PITFALLS D-7）。
func (s *tenantInvitationService) upgradeExistingRoleForInvitation(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	_ *types.TenantMember,
) (*types.TenantMember, *types.TenantMember, error) {
	updater, ok := s.memberSvc.(membershipRoleUpdaterWithResult)
	if !ok {
		return nil, nil, errMembershipWriteResultUnsupported
	}
	result, err := updater.UpdateRoleWithResult(ctx, userID, inv.TenantID, inv.Role)
	if err != nil {
		return nil, result.Before, err
	}
	if !result.Changed {
		return nil, nil, nil
	}
	return result.After, result.Before, nil
}

// activateInvitedForInvitation 是既有调用方的兼容入口：只返回写后镜像。
// 接受流程需要写前镜像（H4）时使用 activateInvitedForInvitationWithBefore。
func (s *tenantInvitationService) activateInvitedForInvitation(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	existing *types.TenantMember,
) (*types.TenantMember, error) {
	written, _, err := s.activateInvitedForInvitationWithBefore(ctx, inv, userID, existing)
	return written, err
}

// activateInvitedForInvitationWithBefore 激活 invited 行，返回本请求确认写入
// 的写后镜像与写入时刻被替换的原行（Before，H4）。0 行（服务层包装为
// ErrMembershipAlreadyExists）必须回读区分：并发已达成且角色达标按幂等成功，
// 行已移除/不可用/被降级则返回 ErrMembershipChanged（B7）。回读失败但写入已
// 确认时仍返回写后镜像与 Before 供补偿使用。缺少结果化激活能力时写前报错
// （Cap-1 / PITFALLS D-7）。
func (s *tenantInvitationService) activateInvitedForInvitationWithBefore(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	existing *types.TenantMember,
) (*types.TenantMember, *types.TenantMember, error) {
	activator, ok := s.memberSvc.(invitedMemberActivatorWithResult)
	if !ok {
		return nil, nil, errMembershipWriteResultUnsupported
	}
	result, err := activator.activateInvitedWithResult(
		ctx, existing.ID, userID, inv.TenantID, inv.Role, inv.InvitedBy)
	if err != nil && !errors.Is(err, ErrMembershipAlreadyExists) {
		return writtenAfterResult(result), result.Before, err
	}
	if err != nil || !result.Changed {
		// 0 行不等于「并发已激活」：另一请求可能已激活、移除或改成更低角色。
		// 只有当前行仍 active 且角色达到邀请级别才算并发已达成；否则按冲突
		// 返回可重试错误，邀请保持 pending（RED4 同源 medium / H9）。
		current, getErr := s.memberSvc.GetMembership(ctx, userID, inv.TenantID)
		if getErr != nil {
			return nil, result.Before, getErr
		}
		if current == nil ||
			current.Status != types.TenantMemberStatusActive ||
			current.Role.Level() < inv.Role.Level() {
			return nil, result.Before, ErrMembershipChanged
		}
		// 并发已达成：本请求没有写入，written=nil，补偿不得回退他人的写入。
		return nil, result.Before, nil
	}
	// 这里返回补偿指纹，必须是本次 UPDATE 写出的状态；回读结果只用于
	// 展示（resultMember），不能把并发改动当成自己的写入。
	return result.After, result.Before, nil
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

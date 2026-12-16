package service

// 单租户外壳：接受默认空间邀请（A14）。
//
// 过渡期既有账号仍可能属于其他空间；登录检测到默认空间的 pending 邀请后
// 签发受限会话，不抢先写 viewer。随后用户接受邀请时必须能成功加入默认
// 空间，不能被 T04 一号一空间守卫阻断——与 JoinDefaultSpace 同口径：保留
// 旧空间成员关系，由 P4 迁移统一收敛（D15/D23）。角色按邀请写入。

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// defaultSpaceInviteMemberWriter 是会员服务「默认空间邀请接受」的可选窄
// 接口。调用方必须已持有该用户的用户级锁；只有 tenantInvitationService
// 在确认是默认空间邀请时才会调用。
type defaultSpaceInviteMemberWriter interface {
	addMemberToDefaultSpaceLocked(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// addMemberToDefaultSpaceLocked 与 addMemberLocked 相同，但不执行一号一空间
// 守卫；只用于单租户默认空间的邀请接受路径。
func (s *tenantMemberService) addMemberToDefaultSpaceLocked(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	return s.addMemberLockedWithGuard(ctx, userID, tenantID, role, invitedBy, false)
}

// enforceSingleSpaceIfNeeded 在需要时执行一号一空间守卫。单独拆出是为了
// 让 addMemberLockedWithGuard 的默认空间例外不增加控制流嵌套。
func (s *tenantMemberService) enforceSingleSpaceIfNeeded(
	ctx context.Context,
	userID string,
	tenantID uint64,
	enforce bool,
) error {
	if !enforce {
		return nil
	}
	return s.assertSingleSpaceMembership(ctx, userID, tenantID)
}

// isDefaultSpaceInvite 判断目标空间是否为「外壳已开启的默认空间」。
// 只有明确开启且目标等于注入的 DefaultTenantID 时才成立；未接线或关闭
// 一律 false，让调用方继续执行一号一空间守卫（fail-safe）。
func (s *tenantInvitationService) isDefaultSpaceInvite(tenantID uint64) bool {
	if s.singleTenant == nil {
		return false
	}
	return s.singleTenant.IsEnabled() && tenantID == s.singleTenant.DefaultTenantID()
}

// acceptingDefaultSpaceInvite 判断本次邀请接受是否按默认空间处理。
//
// 只有外壳服务已注入且明确开启时才按默认空间识别；未接线（局部 DI /
// 测试夹具）或开关关闭一律返回 false，让调用方继续执行一号一空间守卫
// （fail-safe）。默认空间 ID 只认注入的 DefaultTenantID，不再用常量兜底。
func (s *tenantInvitationService) acceptingDefaultSpaceInvite(
	inv *types.TenantInvitation,
) bool {
	if inv == nil {
		return false
	}
	return s.isDefaultSpaceInvite(inv.TenantID)
}

// addInviteeMembership 写入被邀请人的成员关系。默认空间邀请走不带守卫的
// 窄接口；其它邀请（以及不支持该能力的替身）保持既有守卫路径。
//
// userID 由调用方显式传入：收件箱邀请用 InviteeUserID，分享链接（token
// 接受）没有 InviteeUserID，接受者是当前登录用户。
func (s *tenantInvitationService) addInviteeMembership(
	ctx context.Context,
	writer singleSpaceMemberWriter,
	inv *types.TenantInvitation,
	userID string,
) (*types.TenantMember, error) {
	if s.acceptingDefaultSpaceInvite(inv) {
		if joiner, ok := writer.(defaultSpaceInviteMemberWriter); ok {
			return joiner.addMemberToDefaultSpaceLocked(
				ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy)
		}
	}
	return writer.addMemberLocked(ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy)
}

// addInviteeMembershipWithResult 是 addInviteeMembership 的结果化版本：让
// 暂停解挂/新建的写入结果传到邀请接受补偿（A1-10）。结果化能力是必需契约，
// 缺失即报错，不再回落旧写入并伪造 Changed=true（R2 / PITFALLS D-7）。
func (s *tenantInvitationService) addInviteeMembershipWithResult(
	ctx context.Context,
	writer singleSpaceMemberWriter,
	inv *types.TenantInvitation,
	userID string,
) (types.MembershipWriteResult, error) {
	if s.acceptingDefaultSpaceInvite(inv) {
		joiner, ok := writer.(defaultSpaceInviteMemberWriterWithResult)
		if !ok {
			return types.MembershipWriteResult{}, errMembershipWriteResultUnsupported
		}
		result, err := joiner.addMemberToDefaultSpaceLockedWithWriteResult(
			ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy)
		return mapInvitationReadbackNotFound(result, err)
	}
	addable, ok := writer.(lockedMemberWriterWithResult)
	if !ok {
		return types.MembershipWriteResult{}, errMembershipWriteResultUnsupported
	}
	result, err := addable.addMemberLockedWithWriteResult(
		ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy, true)
	return mapInvitationReadbackNotFound(result, err)
}

// mapInvitationReadbackNotFound 保留锁内/默认空间写入路径的 409 语义（R5）：
// 解挂写入已提交、随后回读 ErrRecordNotFound 时映射为
// ErrMembershipAlreadyExists，不把裸 gorm 错误漏成 500；同时保留写入结果，
// 让邀请接受流程仍能决定是否补偿。其它错误原样返回。
func mapInvitationReadbackNotFound(
	result types.MembershipWriteResult,
	err error,
) (types.MembershipWriteResult, error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return result, ErrMembershipAlreadyExists
	}
	return result, err
}

// addMemberForInvitation 用于没有任何锁内写能力的路径：结果化 AddMember 是
// 必需契约，缺失即报错，不再回落公开 AddMember 并伪造 Changed（R2）。
func (s *tenantInvitationService) addMemberForInvitation(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) (types.MembershipWriteResult, error) {
	adder, ok := s.memberSvc.(membershipWriteResultAdder)
	if !ok {
		return types.MembershipWriteResult{}, errMembershipWriteResultUnsupported
	}
	return adder.addMemberWithWriteResult(ctx, userID, inv.TenantID, inv.Role, inv.InvitedBy)
}

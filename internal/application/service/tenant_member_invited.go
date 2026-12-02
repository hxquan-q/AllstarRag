package service

// P2 CP3（A4/A11）：默认空间成员行的任意状态读取与 invited 行激活。
//
// 这两个能力用可选窄接口 + 类型断言暴露给同一包内的登录/邀请逻辑，
// 不扩进 TenantMemberRepository / TenantMemberService 主接口，避免破坏
// 既有逐方法测试替身（PITFALLS D-7）。

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// archivedMembershipReader 是仓储「含软删行」读取能力的可选窄接口。
type archivedMembershipReader interface {
	GetIncludingDeleted(
		ctx context.Context,
		userID string,
		tenantID uint64,
	) (*types.TenantMember, error)
}

// getMembershipIncludingDeleted 优先用含软删行的读取；测试替身没有该能力
// 时回落到普通 Get（保持既有行为）。
func (s *tenantMemberService) getMembershipIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.repo.(archivedMembershipReader); ok {
		return reader.GetIncludingDeleted(ctx, userID, tenantID)
	}
	return s.repo.Get(ctx, userID, tenantID)
}

// invitedMemberActivator 是邀请接受路径「激活 invited 行」的可选窄接口。
// 调用方必须已持有该用户的用户级锁。
type invitedMemberActivator interface {
	activateInvited(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// invitedMemberActivatorRepo 是仓储层激活 invited 行能力的可选窄接口。
type invitedMemberActivatorRepo interface {
	ActivateInvited(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// activateInvited 把邀请行激活为 active，角色取邀请角色。收尾与
// reactivateSuspendedLocked 一致（member_added 审计 + home 回填）。
// 仓储不支持该能力时退回「已是成员」语义，由调用方幂等处理。
func (s *tenantMemberService) activateInvited(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	activator, ok := s.repo.(invitedMemberActivatorRepo)
	if !ok {
		return nil, ErrMembershipAlreadyExists
	}
	member, err := activator.ActivateInvited(ctx, userID, tenantID, role, invitedBy)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrMembershipAlreadyExists
		}
		return nil, err
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberAdded,
		TargetType:   "tenant_member",
		TargetUserID: userID,
		Outcome:      types.AuditOutcomeSuccess,
	})
	s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
	return member, nil
}

package service

// P2 R8b（D1）：邀请接受的补偿收尾。
// P2 R8c（E1）：补偿改用接受前快照（含软删行）、物理清理新行、复活软删行，
// 并用与请求 ctx 分离的短时 ctx，保证请求取消后仍能完成。
//
// 接受路径先写成员、后消耗邀请。成员写入或回读失败、以及邀请状态更新
// 失败时，函数会返回错误，但成员写入可能已经提交；若不做补偿，用户会
// 拿到未经验证的权限（新成员留在 active，或既有成员被提前升级）。这里
// 按接受前的成员行快照回滚：
//   - 无快照（本次新建）：物理删除刚写入的成员行；
//   - 有快照：恢复接受前的角色 / 状态 / joined_at / invited_by（含软删）；
//   - 预存软删快照：接受时复活旧行，失败时按快照重新写回软删状态。
// 邀请通常仍是 pending（MarkStatusIfPending 未写入），可直接重试；如果
// mark 失败的原因是并发撤销/拒绝，邀请已不是 pending，重试会按非 pending
// 处理，不会重复授予权限。
// 补偿是尽力而为，失败只记日志，不覆盖原始错误。

import (
	"context"
	"errors"
	"strconv"
	"time"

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

// invitationMembershipScopedCompensator 是 H-B2 的条件补偿窄接口：调用方把
// 「本请求写入后的成员行」一并传入，只恢复当前行仍等于该状态的行。真实
// 会员服务实现它；测试包装器只实现旧接口时，邀请服务先用含软删读取核对
// 当前行，再退回旧补偿。
type invitationMembershipScopedCompensator interface {
	compensateInvitationMembershipForWrite(
		ctx context.Context,
		userID string,
		tenantID uint64,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

// invitationMembershipRestorer 是仓储「恢复成员行快照」的可选窄接口。
type invitationMembershipRestorer interface {
	RestoreInvitationMembership(ctx context.Context, previous *types.TenantMember) error
}

// invitationMembershipPurger 是仓储「物理清理本次新建成员行」的可选窄接口。
type invitationMembershipPurger interface {
	PurgeInvitationMembership(ctx context.Context, userID string, tenantID uint64) error
}

// invitationMembershipConditionalRestorer 是仓储「当前行仍等于写后状态才恢复
// 快照」的可选窄接口（H-B2）。不改变主仓储接口，测试替身没有时退回无条件
// 恢复由上层先做核对。
type invitationMembershipConditionalRestorer interface {
	RestoreInvitationMembershipIfUnchanged(
		ctx context.Context,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

// invitationMembershipConditionalPurger 是仓储「当前行仍是本次新建行才物理
// 清理」的可选窄接口（H-B2）。
type invitationMembershipConditionalPurger interface {
	PurgeInvitationMembershipIfUnchanged(
		ctx context.Context,
		userID string,
		tenantID uint64,
		written *types.TenantMember,
	) error
}

// archivedMembershipServiceReader 是会员服务「含软删行读取」的可选窄接口。
// 测试替身没有该能力时，邀请服务回落到普通 GetMembership（保持旧行为）。
type archivedMembershipServiceReader interface {
	getMembershipIncludingDeleted(
		ctx context.Context,
		userID string,
		tenantID uint64,
	) (*types.TenantMember, error)
}

// invitationMembershipReviver 是会员服务「复活软删成员行」的可选窄接口。
type invitationMembershipReviver interface {
	reviveInvitationMembership(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// invitationMembershipReviverRepo 是仓储「复活软删成员行」的可选窄接口。
type invitationMembershipReviverRepo interface {
	ReviveInvitationMembership(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// compensateAcceptedMembership 在写入/回读/mark 失败后把成员行恢复到接受前
// 状态。previous 为 nil 表示本次新建了成员行，需要移除；written 是本请求
// 确认写入后的行状态（H-B2），为 nil 时说明没有本请求的写入，补偿直接
// no-op，避免回退并发管理员随后写入的角色或复活已移除的行。
//
// 补偿使用脱离请求取消的短时 ctx：处理函数返回时请求 ctx 可能已经取消，
// 沿用它会直接让清理/恢复失败（E1-4）。超时与注册补偿同口径（3s）。
func (s *tenantInvitationService) compensateAcceptedMembership(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
	previous *types.TenantMember,
	written *types.TenantMember,
) {
	if written == nil {
		logger.Warnf(ctx,
			"invitation %d: no confirmed membership write from this request, skip compensation",
			inv.ID)
		return
	}
	compCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	// AUD-61A7：先走既有条件补偿，再写失败审计。两者共享同一个脱离请求
	// 取消的 3s 预算，但审计放在补偿之后，避免审计的慢查询/锁等待抢占
	// 回退成员行的窗口；不引入重试或额外抽象。
	s.applyInvitationCompensation(compCtx, inv, userID, previous, written)
	// B-M2：角色/成员写入成功但最终没有接受成功（回读或 mark 失败、或随后
	// 被补偿回滚），必须补一条非 success 审计，不能只留下「升级成功」的假象。
	// AUD-61A7：审计与补偿同口径使用 compCtx；请求已取消时用原 ctx 写会
	// 直接失败，失败审计丢失。
	s.emitInvitationCompensationAudit(compCtx, inv, userID)
}

// applyInvitationCompensation 执行实际的成员行回退/清理；所有早返回都只结束
// 补偿本身，失败审计由调用方在其后统一写出。
func (s *tenantInvitationService) applyInvitationCompensation(
	compCtx context.Context,
	inv *types.TenantInvitation,
	userID string,
	previous *types.TenantMember,
	written *types.TenantMember,
) {
	if scoped, ok := s.memberSvc.(invitationMembershipScopedCompensator); ok {
		if err := scoped.compensateInvitationMembershipForWrite(
			compCtx, userID, inv.TenantID, previous, written,
		); err != nil {
			logger.Errorf(compCtx,
				"invitation %d accepted but membership compensation failed: %v", inv.ID, err)
		}
		return
	}
	// 测试包装器只实现旧接口：先用含软删读取核对当前行仍等于写后状态，
	// 不满足（并发改角色/移除）就不恢复；满足才走旧补偿。
	if !s.membershipWriteStillCurrent(compCtx, userID, inv.TenantID, written) {
		logger.Warnf(compCtx,
			"invitation %d: membership changed after this request's write, skip compensation",
			inv.ID)
		return
	}
	compensator, ok := s.memberSvc.(invitationMembershipCompensator)
	if !ok {
		logger.Errorf(compCtx,
			"invitation %d accepted but membership cannot be compensated: service lacks capability",
			inv.ID)
		return
	}
	if err := compensator.compensateInvitationMembership(compCtx, userID, inv.TenantID, previous); err != nil {
		logger.Errorf(compCtx,
			"invitation %d accepted but membership compensation failed: %v", inv.ID, err)
	}
}

// emitInvitationCompensationAudit 写一条非 success 的邀请接受审计：目标用户
// 与邀请 ID 都在事件里，Outcome=failed，方便与正常接受区分（B-M2）。
func (s *tenantInvitationService) emitInvitationCompensationAudit(
	ctx context.Context,
	inv *types.TenantInvitation,
	userID string,
) {
	targetUser := userID
	if targetUser == "" {
		targetUser = inv.InviteeUserID
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     inv.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationAccepted,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: targetUser,
		Outcome:      types.AuditOutcomeFailed,
		Details:      detailsFor(inv.ID, inv.Role),
	})
}

// membershipWriteStillCurrent 核对当前成员行（含软删）是否仍等于本请求写入
// 后的状态：行 ID、角色、状态与 deleted_at 是否有效。并发管理员改角色或
// RemoveMember 软删后不满足，补偿不得恢复/复活。
func (s *tenantInvitationService) membershipWriteStillCurrent(
	ctx context.Context,
	userID string,
	tenantID uint64,
	written *types.TenantMember,
) bool {
	current, err := s.membershipSnapshotIncludingDeleted(ctx, userID, tenantID)
	if err != nil {
		logger.Warnf(ctx,
			"invitation compensation: membership lookup failed, skip compensation: %v", err)
		return false
	}
	if current == nil {
		return false
	}
	return current.ID == written.ID &&
		current.Role == written.Role &&
		current.Status == written.Status &&
		current.DeletedAt.Valid == written.DeletedAt.Valid
}

// compensateInvitationMembershipForWrite 是条件补偿的生产实现：仓储支持条件
// 更新时只恢复/清理仍等于 written 的行；存储层能力缺失时退回旧的无条件
// 路径（测试替身/旧装配）。
func (s *tenantMemberService) compensateInvitationMembershipForWrite(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	if written == nil {
		return nil
	}
	if previous == nil {
		if purger, ok := s.repo.(invitationMembershipConditionalPurger); ok {
			return purger.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
		}
		return s.compensateInvitationMembership(ctx, userID, tenantID, previous)
	}
	if restorer, ok := s.repo.(invitationMembershipConditionalRestorer); ok {
		return restorer.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
	}
	return s.compensateInvitationMembership(ctx, userID, tenantID, previous)
}

// compensateInvitationMembership 把成员行恢复到接受邀请前的快照。
func (s *tenantMemberService) compensateInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
) error {
	if previous == nil {
		if purger, ok := s.repo.(invitationMembershipPurger); ok {
			return purger.PurgeInvitationMembership(ctx, userID, tenantID)
		}
		// 仓储没有物理清理能力时退回软删，保持旧测试替身可用。
		return s.repo.SoftDelete(ctx, userID, tenantID)
	}
	restorer, ok := s.repo.(invitationMembershipRestorer)
	if !ok {
		return errors.New("membership repository cannot restore invitation compensation state")
	}
	return restorer.RestoreInvitationMembership(ctx, previous)
}

// membershipSnapshotIncludingDeleted 读取接受前的成员行快照（含软删行）。
// 真实会员服务支持含软删读取；测试替身没有该能力时回落到普通读取。
func (s *tenantInvitationService) membershipSnapshotIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.memberSvc.(archivedMembershipServiceReader); ok {
		return reader.getMembershipIncludingDeleted(ctx, userID, tenantID)
	}
	return s.memberSvc.GetMembership(ctx, userID, tenantID)
}

// addMembershipFromSnapshot 按快照决定写入路径：预存软删行用复活旧行代替
// 新建（SQLite 普通唯一索引不接受软删行占键，且用户已裁决保留旧行 ID）。
// 会员服务没有复活能力（测试替身）时退回原有新建/恢复路径。
func (s *tenantInvitationService) addMembershipFromSnapshot(
	ctx context.Context,
	inv *types.TenantInvitation,
	previous *types.TenantMember,
	add func() (*types.TenantMember, error),
) (*types.TenantMember, error) {
	if previous != nil && previous.DeletedAt.Valid {
		if reviver, ok := s.memberSvc.(invitationMembershipReviver); ok {
			return reviver.reviveInvitationMembership(
				ctx, previous, inv.Role, inv.InvitedBy)
		}
	}
	return add()
}

// reviveInvitationMembership 是会员服务复活软删行的实现：仓储写回后补
// 成员新增审计与 home 回填，与新建/恢复挂起行同口径。
func (s *tenantMemberService) reviveInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	reviver, ok := s.repo.(invitationMembershipReviverRepo)
	if !ok {
		return nil, errors.New("membership repository cannot revive invitation row")
	}
	member, err := reviver.ReviveInvitationMembership(ctx, previous, role, invitedBy)
	if err != nil {
		return nil, err
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     previous.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberAdded,
		TargetType:   "tenant_member",
		TargetUserID: previous.UserID,
		Outcome:      types.AuditOutcomeSuccess,
	})
	s.adoptHomeTenantIfEmpty(ctx, previous.UserID, previous.TenantID)
	return member, nil
}

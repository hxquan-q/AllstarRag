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
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// invitationMembershipCompensator 是旧的补偿窄接口。生产补偿路径已改为
// invitationMembershipScopedCompensator（A1）；这里保留类型定义供既有测试
// 替身做编译期断言，不再有生产实现依赖它。
type invitationMembershipCompensator interface {
	compensateInvitationMembership(
		ctx context.Context,
		userID string,
		tenantID uint64,
		previous *types.TenantMember,
	) error
}

// invitationMembershipScopedCompensator 是条件补偿窄接口：调用方把「本请求
// 写入后的成员行」一并传入，只恢复当前行仍等于该状态的行（A1）。
type invitationMembershipScopedCompensator interface {
	compensateInvitationMembershipForWrite(
		ctx context.Context,
		userID string,
		tenantID uint64,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

// invitationMembershipConditionalRestorer 是仓储「当前行仍等于写后状态才恢复
// 快照」的可选窄接口（H-B2 / A1）。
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

// invitationWriteCompensationPreflighter 是邀请接受路径的「写前补偿能力预检」
// 契约：按本次写入将使用的写前镜像判断补偿能力是否齐备，缺失时在写库前
// 返回 errMembershipWriteResultUnsupported。
type invitationWriteCompensationPreflighter interface {
	ensureInvitationWriteCompensation(previous *types.TenantMember) error
}

// ensureInvitationWriteCompensation 是邀请服务侧的预检入口。会员服务未参与
// 结果化写入 / 条件补偿协议时保持既有行为（旧装配/局部替身）；参与协议但
// 缺少本次操作所需能力时必须在写前报错。
func (s *tenantInvitationService) ensureInvitationWriteCompensation(
	previous *types.TenantMember,
) error {
	preflighter, ok := s.memberSvc.(invitationWriteCompensationPreflighter)
	if !ok {
		return nil
	}
	return preflighter.ensureInvitationWriteCompensation(previous)
}

// ensureInvitationWriteCompensation 校验本次邀请写入所需的补偿能力：
//   - 新建成员（previous=nil）补偿会物理清理新行，需要条件清理能力；
//   - 既有行升级/激活/解挂/复活补偿会恢复快照，需要条件恢复能力。
//
// 生产仓储实现全部能力；只对「已参与结果化协议」的仓储强制校验，未实现任何
// 结果化/条件补偿能力的旧仓储（历史装配）保持既有尽力而为的补偿日志，避免
// 把兼容替身误判为生产缺陷。
func (s *tenantMemberService) ensureInvitationWriteCompensation(
	previous *types.TenantMember,
) error {
	if !participatesInMembershipWriteResultProtocol(s.repo) {
		return nil
	}
	if previous == nil {
		if _, ok := s.repo.(invitationMembershipConditionalPurger); !ok {
			return errMembershipWriteResultUnsupported
		}
		return nil
	}
	if _, ok := s.repo.(invitationMembershipConditionalRestorer); !ok {
		return errMembershipWriteResultUnsupported
	}
	return nil
}

// participatesInMembershipWriteResultProtocol 判断仓储是否参与 P2 fix_round 11
// 的结果化写入 / 条件补偿协议。参与方必须为每条路径提供完整补偿能力。
func participatesInMembershipWriteResultProtocol(
	repo interfaces.TenantMemberRepository,
) bool {
	switch repo.(type) {
	case invitationMembershipConditionalPurger,
		invitationMembershipConditionalRestorer,
		membershipRoleConditionalUpdater,
		invitedMemberActivatorWithResultRepo,
		suspendedMemberReactivatorWithResult,
		invitationMembershipReviverWithResultRepo:
		return true
	}
	return false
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
// 生产补偿已改用结果化复活（A1）；这里保留类型供既有测试替身做编译期断言。
type invitationMembershipReviver interface {
	reviveInvitationMembership(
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
//
// 主路径必须实现条件补偿（A1）：本次确认写入 → 只回退仍等于写后镜像的行。
// 没有该能力时补偿直接失败并记录错误，不再回落旧的无条件恢复路径
// （防御审计 #16–#21）。
func (s *tenantInvitationService) applyInvitationCompensation(
	compCtx context.Context,
	inv *types.TenantInvitation,
	userID string,
	previous *types.TenantMember,
	written *types.TenantMember,
) {
	scoped, ok := s.memberSvc.(invitationMembershipScopedCompensator)
	if !ok {
		logger.Errorf(compCtx,
			"invitation %d accepted but membership service cannot compensate confirmed write",
			inv.ID)
		return
	}
	if err := scoped.compensateInvitationMembershipForWrite(
		compCtx, userID, inv.TenantID, previous, written,
	); err != nil {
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

// compensateInvitationMembershipForWrite 是条件补偿的生产实现：只恢复/清理仍
// 等于 written 的行。仓储缺条件能力时返回错误（防御审计 #16–#21：不再回落
// 无条件恢复/清理）。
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
		purger, ok := s.repo.(invitationMembershipConditionalPurger)
		if !ok {
			return errors.New("membership repository cannot conditionally purge invitation compensation row")
		}
		return purger.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
	}
	restorer, ok := s.repo.(invitationMembershipConditionalRestorer)
	if !ok {
		return errors.New("membership repository cannot conditionally restore invitation compensation row")
	}
	return restorer.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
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
// 返回 (成员, 本请求确认写入的状态, 补偿用写前镜像, 错误)：written 为 nil
// 表示没有本请求的写入（含并发复活/激活），失败时补偿必须 no-op。
//
// 补偿用写前镜像（R3）：用结果化写入的 Before，而不是接受流程更早读取的
// 快照。Create 的 Before=nil → 补偿清理本次新行；reactivation 的 Before 是
// 写入时刻被替换的原行 → 补偿恢复它，不会被早快照恢复进新行 ID。
//
// add 是结果化写入：暂停行恢复/新建都会返回 Changed 与写后镜像，写入成功但
// 回读失败时仍能把 written 交给补偿（A1-10）。复活必须走结果化能力，不再
// 保留「替身没有结果能力 → 旧推断」回落（A1-11）。
func (s *tenantInvitationService) addMembershipFromSnapshot(
	ctx context.Context,
	inv *types.TenantInvitation,
	previous *types.TenantMember,
	add func() (types.MembershipWriteResult, error),
) (*types.TenantMember, *types.TenantMember, *types.TenantMember, error) {
	// Cap：写库前确认本次写入可补偿。新建（previous=nil）需要条件清理，
	// 软删复活需要条件恢复；缺失时不得先写入再发现无法回滚。
	if err := s.ensureInvitationWriteCompensation(previous); err != nil {
		return nil, nil, previous, err
	}
	if previous != nil && previous.DeletedAt.Valid {
		reviver, ok := s.memberSvc.(invitationMembershipReviverWithResult)
		if !ok {
			return nil, nil, previous, errMembershipWriteResultUnsupported
		}
		result, err := reviver.reviveInvitationMembershipWithResult(
			ctx, previous, inv.Role, inv.InvitedBy)
		if err != nil {
			return nil, writtenAfterResult(result), compensationSnapshot(result, previous), err
		}
		if !result.Changed {
			// 并发已复活：按「已是成员」交给既有幂等分支回读。
			return nil, nil, previous, ErrMembershipAlreadyExists
		}
		return resultMember(result), result.After, compensationSnapshot(result, previous), nil
	}
	result, err := add()
	if err != nil {
		return nil, writtenAfterResult(result), compensationSnapshot(result, previous), err
	}
	return resultMember(result), result.After, compensationSnapshot(result, previous), nil
}

// compensationSnapshot 选补偿用的写前镜像：本请求确认写入时用结果化写入的
// Before（Create 为 nil），未写入时保留调用方快照（补偿本就不会执行）。
func compensationSnapshot(
	result types.MembershipWriteResult,
	fallback *types.TenantMember,
) *types.TenantMember {
	if result.Changed {
		return result.Before
	}
	return fallback
}

// writtenAfterResult 把写入结果转换成补偿用的写后镜像：只有确认写入时返回。
func writtenAfterResult(result types.MembershipWriteResult) *types.TenantMember {
	if !result.Changed {
		return nil
	}
	return result.After
}

// reviveInvitationMembership 保留旧签名：条件更新与结果判断在
// reviveInvitationMembershipWithResult（A1）。
func (s *tenantMemberService) reviveInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	result, err := s.reviveInvitationMembershipWithResult(ctx, previous, role, invitedBy)
	if err != nil {
		return nil, err
	}
	if !result.Changed {
		return nil, gorm.ErrRecordNotFound
	}
	return resultMember(result), nil
}

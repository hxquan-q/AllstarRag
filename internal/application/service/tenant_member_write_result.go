package service

// P2 fix_round 11（A1）：成员写入的结果化方法。
//
// 旧方法（UpdateRole / activateInvited / reactivateSuspendedLocked /
// reviveInvitationMembership）保留原签名并转调这里，忽略 Changed，减少既有
// 调用方改动。邀请接受路径通过下方窄接口优先使用结果化方法，只在 Changed=true
// 时登记「本请求写入」，补偿据此决定是否回退。
//
// 按操作分条件（设计 v4 §2.2）：改角色额外排除 role<>目标（RowsAffected 语义），
// 激活/恢复/复活只看自己的状态条件，绝不套 role<>目标。

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// membershipRoleUpdaterWithResult 是会员服务「改角色并报告是否写入」的窄接口。
type membershipRoleUpdaterWithResult interface {
	UpdateRoleWithResult(
		ctx context.Context,
		userID string,
		tenantID uint64,
		newRole types.TenantRole,
	) (types.MembershipWriteResult, error)
}

// invitedMemberActivatorWithResult 是「激活 invited 行并报告是否写入」的窄接口。
type invitedMemberActivatorWithResult interface {
	activateInvitedWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// invitationMembershipReviverWithResult 是「复活软删行并报告是否写入」的窄接口。
type invitationMembershipReviverWithResult interface {
	reviveInvitationMembershipWithResult(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// 仓储层结果化写入的可选窄接口（真实仓储实现；测试替身没有时走旧路径）。
type membershipRoleConditionalUpdater interface {
	UpdateRoleWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		expectedRole, newRole types.TenantRole,
	) (types.MembershipWriteResult, error)
}

// membershipRoleExpectedUpdater 是通用改角色入口依赖的仓储能力：按写前角色
// 条件更新，但不要求 status=active（R1）。结果化能力是必需契约，缺失即报错。
type membershipRoleExpectedUpdater interface {
	UpdateRoleByExpectedRole(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		expectedRole, newRole types.TenantRole,
	) (bool, error)
}

// errMembershipWriteResultUnsupported 表示会员服务或仓储缺少本路径必需的
// 结果化写入能力。生产实现必须提供；测试替身缺失时如实报错，不得回落旧
// 写入并伪造 Changed（PITFALLS D-7 / R2）。
var errMembershipWriteResultUnsupported = errors.New(
	"membership write result capability is required")

// errSuspendedReactivationIncomplete 表示解挂写入自称 Changed=true，但写后镜像
// 仍是 suspended：仓储返回值自相矛盾，调用方不得当作加入成功（medium）。
var errSuspendedReactivationIncomplete = errors.New(
	"suspended membership was not reactivated")

type invitedMemberActivatorWithResultRepo interface {
	ActivateInvitedWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

type suspendedMemberReactivatorWithResult interface {
	ReactivateSuspendedWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

type invitationMembershipReviverWithResultRepo interface {
	ReviveInvitationMembershipWithResult(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// lockedMemberWriterWithResult 是「已持有用户锁的会员服务」写入成员并报告
// 写入结果的窄接口。邀请接受路径在锁内直接使用，不再重复加锁。
type lockedMemberWriterWithResult interface {
	addMemberLockedWithWriteResult(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
		enforceSingleSpace bool,
	) (types.MembershipWriteResult, error)
}

// defaultSpaceInviteMemberWriterWithResult 是默认空间邀请接受的结果化窄接口
// （不执行一号一空间守卫，与 addMemberToDefaultSpaceLocked 同口径）。
type defaultSpaceInviteMemberWriterWithResult interface {
	addMemberToDefaultSpaceLockedWithWriteResult(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// membershipWriteResultAdder 是会员服务「自行加锁写入并报告结果」的窄接口。
type membershipWriteResultAdder interface {
	addMemberWithWriteResult(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

// addMemberLockedWithWriteResult 是 addMemberLockedWithGuard 的实现体，额外
// 返回本请求确认的写入结果。回读失败时仍返回 Changed=true 与写入终态镜像，
// 供邀请接受路径补偿。调用方必须已持有该用户的用户级锁。
func (s *tenantMemberService) addMemberLockedWithWriteResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
	enforceSingleSpace bool,
) (types.MembershipWriteResult, error) {
	if !role.IsValid() {
		return types.MembershipWriteResult{}, ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, role); err != nil {
		return types.MembershipWriteResult{}, err
	}
	existing, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return types.MembershipWriteResult{}, err
	}
	if existing != nil {
		// 挂起的旧关系按「恢复」处理，并把确认写入的结果一并返回；回读失败
		// 时 result.Changed/After 仍可交给补偿使用（A1-10）。
		if existing.Status == types.TenantMemberStatusSuspended {
			if err := s.enforceSingleSpaceIfNeeded(
				ctx, userID, tenantID, enforceSingleSpace); err != nil {
				return types.MembershipWriteResult{}, err
			}
			return s.reactivateSuspendedWithResult(
				ctx, existing.ID, userID, tenantID, role, invitedBy)
		}
		return types.MembershipWriteResult{}, ErrMembershipAlreadyExists
	}
	// 同租户已有成员关系不触发跨空间拒绝（幂等/重复错误交给上面）；这里
	// 只拦「已属于其他空间」。
	if err := s.enforceSingleSpaceIfNeeded(ctx, userID, tenantID, enforceSingleSpace); err != nil {
		return types.MembershipWriteResult{}, err
	}
	member := &types.TenantMember{
		UserID:    userID,
		TenantID:  tenantID,
		Role:      role,
		Status:    types.TenantMemberStatusActive,
		InvitedBy: invitedBy,
		JoinedAt:  time.Now(),
	}
	if err := s.repo.Create(ctx, member); err != nil {
		// TOCTOU race: a concurrent AddMember / EnsureOwner slipped past
		// the Get above. The DB's partial unique index on
		// (user_id, tenant_id) WHERE deleted_at IS NULL caught it; map
		// to the same sentinel the in-service check would have returned
		// so callers get a clean 409 instead of an opaque 500.
		if isDuplicateMembership(err) {
			return types.MembershipWriteResult{}, ErrMembershipAlreadyExists
		}
		return types.MembershipWriteResult{}, err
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
	return types.MembershipWriteResult{Changed: true, After: member}, nil
}

// addMemberToDefaultSpaceLockedWithWriteResult 与 addMemberToDefaultSpaceLocked
// 同口径，但不执行一号一空间守卫，并返回写入结果。
func (s *tenantMemberService) addMemberToDefaultSpaceLockedWithWriteResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	return s.addMemberLockedWithWriteResult(
		ctx, userID, tenantID, role, invitedBy, false)
}

// addMemberWithWriteResult 自行加锁写入并报告结果，供没有锁内写能力的调用
// 路径使用；外部调用语义与 AddMember 一致。
func (s *tenantMemberService) addMemberWithWriteResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	release, err := s.lockUser(ctx, userID)
	if err != nil {
		return types.MembershipWriteResult{}, err
	}
	defer release()
	return s.addMemberLockedWithWriteResult(
		ctx, userID, tenantID, role, invitedBy, true)
}

// resultMember 返回调用方展示用的成员行：优先回读结果，没有回读时用写入
// 终态。补偿路径只认 result.After，不经过这里。
func resultMember(result types.MembershipWriteResult) *types.TenantMember {
	if result.Readback != nil {
		return result.Readback
	}
	return result.After
}

// UpdateRoleWithResult 是邀请升级路径的专用结果化方法：只在核对后确实提升
// 角色时写库。保留既有权限保护（角色合法性、API key 不得授 owner、owner
// 提升目标守卫），并且只在真的写库时发 rbac.member_role_changed 审计。
//
// 只升不降（R4）：「已满足/高于邀请角色」的判断与随后的条件 UPDATE 使用
// 同一次读取（current），避免两次读取之间发生所有权转移后误走降级分支。
// 该方法不用于通用改角色入口（UpdateRole），仍保持 active-only。
func (s *tenantMemberService) UpdateRoleWithResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	var result types.MembershipWriteResult
	if !newRole.IsValid() {
		return result, ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, newRole); err != nil {
		return result, err
	}
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return result, err
	}
	if current == nil {
		return result, ErrMembershipNotFound
	}
	result.Before = current
	// 只升不降：同一次读取既做判断又做 CAS 的写前镜像。已满足（含 owner
	// 高于邀请角色）直接 no-op，不进入降级分支、不返回 ErrLastOwner。
	if current.Role.Level() >= newRole.Level() {
		return result, nil
	}
	if err := s.guardOwnerPromotionTarget(ctx, userID, tenantID, newRole); err != nil {
		return result, err
	}
	oldRole := current.Role
	changed, err := s.updateRoleActiveConditional(ctx, current, newRole)
	if err != nil {
		return result, err
	}
	if !changed {
		// H3 / medium：CAS 影响 0 行不等于「角色已满足」。必须重读确认并发
		// 写入确实让行处于 active 且达到邀请级别；否则按冲突报错，避免接受
		// 流程静默消费邀请。
		return s.confirmRoleUpgradeApplied(ctx, userID, tenantID, newRole, result)
	}
	result.Changed = true
	result.After = membershipAfterWrite(current, newRole)
	s.emitRoleChangeAudit(ctx, tenantID, userID, oldRole, newRole)
	return result, nil
}

// confirmRoleUpgradeApplied 在条件改角色影响 0 行时重读确认：只有当前行仍是
// active 且角色不低于目标，才视为并发写入已达成；其它情况返回
// ErrMembershipChanged，由调用方保持邀请 pending（H3 / medium）。
func (s *tenantMemberService) confirmRoleUpgradeApplied(
	ctx context.Context,
	userID string,
	tenantID uint64,
	newRole types.TenantRole,
	result types.MembershipWriteResult,
) (types.MembershipWriteResult, error) {
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return result, err
	}
	if current == nil {
		return result, ErrMembershipNotFound
	}
	if current.Status != types.TenantMemberStatusActive ||
		current.Role.Level() < newRole.Level() {
		return result, ErrMembershipChanged
	}
	return result, nil
}

// updateRoleActiveConditional 按「写前角色 + 目标不同 + active + 未软删」
// 条件改角色，是邀请升级路径的 active-only 专用能力。缺失结果化能力时报错。
func (s *tenantMemberService) updateRoleActiveConditional(
	ctx context.Context,
	current *types.TenantMember,
	newRole types.TenantRole,
) (bool, error) {
	updater, ok := s.repo.(membershipRoleConditionalUpdater)
	if !ok {
		return false, errMembershipWriteResultUnsupported
	}
	result, err := updater.UpdateRoleWithResult(
		ctx, current.ID, current.UserID, current.TenantID, current.Role, newRole)
	return result.Changed, err
}

// updateRoleConditional 按「写前角色 + 目标不同 + 未软删」条件改角色，不
// 限制 status：通用 UpdateRole 恢复旧语义，suspended/invited 行也必须能改。
// 结果化能力是必需契约，缺失即报错，不再回落旧 UpdateRole（R2）。
func (s *tenantMemberService) updateRoleConditional(
	ctx context.Context,
	current *types.TenantMember,
	newRole types.TenantRole,
) (bool, error) {
	updater, ok := s.repo.(membershipRoleExpectedUpdater)
	if !ok {
		return false, errMembershipWriteResultUnsupported
	}
	return updater.UpdateRoleByExpectedRole(
		ctx, current.ID, current.UserID, current.TenantID, current.Role, newRole)
}

// activateInvitedWithResult 激活 invited 行；0 行按「已是成员」返回，
// 与旧 activateInvited 的并发语义一致。
func (s *tenantMemberService) activateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result, err := s.activateInvitedRawWithResult(ctx, memberID, userID, tenantID, role, invitedBy)
	if err != nil {
		return result, err
	}
	if !result.Changed {
		return result, ErrMembershipAlreadyExists
	}
	s.emitMemberAddedAudit(ctx, tenantID, userID)
	s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
	return result, nil
}

func (s *tenantMemberService) activateInvitedRawWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	// 结果化能力是必需契约：缺失即报错，不再回落旧 ActivateInvited 并伪造
	// Changed=true（R2 / H2 / Cap-1 / PITFALLS D-7）。
	activator, ok := s.repo.(invitedMemberActivatorWithResultRepo)
	if !ok {
		return types.MembershipWriteResult{}, errMembershipWriteResultUnsupported
	}
	return activator.ActivateInvitedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
}

// reactivateSuspendedWithResult 恢复 suspended 行；0 行按并发已恢复处理。
func (s *tenantMemberService) reactivateSuspendedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result, err := s.reactivateSuspendedRawWithResult(ctx, memberID, userID, tenantID, role, invitedBy)
	if err != nil {
		return result, err
	}
	if !result.Changed {
		return result, ErrMembershipAlreadyExists
	}
	// medium：仓储自称写入成功却仍返回 suspended 写后镜像时，不得当作加入
	// 成功——接受流程会据此把权限当成已生效。
	if result.After == nil || result.After.Status != types.TenantMemberStatusActive {
		return result, errSuspendedReactivationIncomplete
	}
	s.emitMemberAddedAudit(ctx, tenantID, userID)
	s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
	return result, nil
}

func (s *tenantMemberService) reactivateSuspendedRawWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	// 结果化能力是必需契约：缺失即报错，不再回落旧 ReactivateSuspended 并
	// 伪造 Changed=true / Before=nil（H1 / Cap-1 / PITFALLS D-7）。
	reactivator, ok := s.repo.(suspendedMemberReactivatorWithResult)
	if !ok {
		return types.MembershipWriteResult{}, errMembershipWriteResultUnsupported
	}
	return reactivator.ReactivateSuspendedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
}

// reviveInvitationMembershipWithResult 复活接受前的软删行。Changed=false 表示
// 已被并发复活/改动，调用方不得按旧快照补偿。
func (s *tenantMemberService) reviveInvitationMembershipWithResult(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result := types.MembershipWriteResult{Before: previous}
	reviver, ok := s.repo.(invitationMembershipReviverWithResultRepo)
	if !ok {
		return result, errMembershipWriteResultUnsupported
	}
	written, err := reviver.ReviveInvitationMembershipWithResult(ctx, previous, role, invitedBy)
	if err != nil {
		return written, err
	}
	if !written.Changed {
		return written, nil
	}
	s.emitMemberAddedAudit(ctx, previous.TenantID, previous.UserID)
	s.adoptHomeTenantIfEmpty(ctx, previous.UserID, previous.TenantID)
	return written, nil
}

// emitMemberAddedAudit 是新建/激活/恢复/复活共用的 member_added 审计。
func (s *tenantMemberService) emitMemberAddedAudit(
	ctx context.Context,
	tenantID uint64,
	userID string,
) {
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberAdded,
		TargetType:   "tenant_member",
		TargetUserID: userID,
		Outcome:      types.AuditOutcomeSuccess,
	})
}

// membershipAfterWrite 构造改角色成功后的成员行镜像（active、未软删）。
func membershipAfterWrite(current *types.TenantMember, newRole types.TenantRole) *types.TenantMember {
	after := *current
	after.Role = newRole
	after.Status = types.TenantMemberStatusActive
	after.DeletedAt = gorm.DeletedAt{}
	return &after
}

// 编译期确认真实会员服务实现结果化窄接口。
var (
	_ membershipRoleUpdaterWithResult          = (*tenantMemberService)(nil)
	_ invitedMemberActivatorWithResult         = (*tenantMemberService)(nil)
	_ invitationMembershipReviverWithResult    = (*tenantMemberService)(nil)
	_ lockedMemberWriterWithResult             = (*tenantMemberService)(nil)
	_ defaultSpaceInviteMemberWriterWithResult = (*tenantMemberService)(nil)
	_ membershipWriteResultAdder               = (*tenantMemberService)(nil)
)

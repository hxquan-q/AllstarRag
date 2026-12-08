package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Sentinel errors returned by tenantInvitationService. Callers compare
// with errors.Is to render the appropriate HTTP responses.
var (
	// ErrInvitationNotFound is returned when no invitation row matches
	// the supplied id.
	ErrInvitationNotFound = errors.New("invitation not found")

	// ErrPendingInvitationExists is returned by Create when a pending
	// invitation for (tenant, invitee) is already in flight. The
	// handler maps this to 409.
	ErrPendingInvitationExists = errors.New("a pending invitation for this user already exists")

	// ErrAlreadyMember is returned by Create when the invitee is
	// already an active member of the tenant; sending an invite would
	// be a no-op at best and a confusing UX at worst.
	ErrAlreadyMember = errors.New("user is already an active member of the tenant")

	// ErrInvitationNotPending is returned by Accept / Decline / Revoke
	// when the row exists but has already been finalised. Maps to 409.
	ErrInvitationNotPending = errors.New("invitation is no longer pending")

	// ErrInvitationExpired is returned by Accept / Decline when the
	// pending row has aged past its expires_at. Maps to 410.
	ErrInvitationExpired = errors.New("invitation has expired")

	// ErrInvitationForbidden is returned by Accept / Decline when the
	// caller is not the invitee. Owner-driven Revoke is gated at the
	// route layer so this error only surfaces on the /me/ paths.
	ErrInvitationForbidden = errors.New("only the invitee can accept or decline this invitation")

	// ErrInvitationTokenInvalid is returned by LookupByToken /
	// AcceptByToken when the supplied plaintext token does not match
	// any active share-link row. The handler maps this to 410 Gone.
	// We deliberately collapse "unknown" / "expired" / "revoked" into
	// a single sentinel so an attacker can't probe which slots used
	// to exist.
	ErrInvitationTokenInvalid = errors.New("invitation token is invalid or has been revoked")

	// ErrInvitationRoleNotAssignable 表示邀请/分享链接使用了产品层不再分配
	// 的角色（owner / contributor）。T05：只分配 admin / viewer；历史邀请
	// 在接受时同样拒绝，并提示重新邀请。handler 映射为 400。
	ErrInvitationRoleNotAssignable = errors.New(
		"this invitation role is no longer assignable; invite the user as admin or viewer")
)

// defaultInvitationTTL is the lifetime of a pending invitation before
// the lazy sweep transitions it to expired. Operator override is via
// the WEKNORA_INVITATION_TTL env var (Go duration: "168h", "7d-ish");
// keeping this out of TenantConfig avoids a yaml migration for a knob
// that almost nobody is going to tweak.
const defaultInvitationTTL = 7 * 24 * time.Hour

// invitationTTL resolves the effective TTL at call time so an operator
// can hot-reload the override without restarting. The env var is parsed
// once per call; cost is negligible and beats a goroutine watching the
// environment.
func invitationTTL() time.Duration {
	raw := os.Getenv("WEKNORA_INVITATION_TTL")
	if raw == "" {
		return defaultInvitationTTL
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	// Allow "604800" seconds for callers that don't like Go duration
	// syntax — same shape as the rest of our int env knobs.
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return defaultInvitationTTL
}

// tenantInvitationService implements interfaces.TenantInvitationService.
type tenantInvitationService struct {
	repo      interfaces.TenantInvitationRepository
	memberSvc interfaces.TenantMemberService
	audit     interfaces.AuditLogService // optional; nil ⇒ no audit, business ops still succeed
	now       func() time.Time           // injection seam for tests
	// singleTenant 是单租户外壳开关的只读入口；未接线时保持上游多空间
	// 语义（enabled=false 的旧幂等行为）。
	singleTenant interfaces.SingleTenantService
}

// NewTenantInvitationService wires the dependencies. memberSvc is
// required (Accept must create the tenant_members row); audit is
// optional and matches the same nil-safe pattern tenantMemberService
// uses.
func NewTenantInvitationService(
	repo interfaces.TenantInvitationRepository,
	memberSvc interfaces.TenantMemberService,
	audit interfaces.AuditLogService,
) interfaces.TenantInvitationService {
	return &tenantInvitationService{
		repo:      repo,
		memberSvc: memberSvc,
		audit:     audit,
		now:       time.Now,
	}
}

// WithSingleTenantService 注入单租户外壳开关（A6）。用可选 setter 保持
// 构造函数签名不变；未接线时按关闭处理，行为与上游一致。
func (s *tenantInvitationService) WithSingleTenantService(svc interfaces.SingleTenantService) {
	s.singleTenant = svc
}

// roleUpgradeEnabled 表示接受邀请时是否允许按邀请角色调整既有成员行。
// 只有外壳已注入且明确开启时才改写；未接线（测试替身 / 旧装配）按关闭
// 处理，保持上游多空间「既有成员角色不被邀请覆盖」的幂等语义。生产容器
// 一定会注入外壳。
func (s *tenantInvitationService) roleUpgradeEnabled() bool {
	return s.singleTenant != nil && s.singleTenant.IsEnabled()
}

// emitAudit is the best-effort audit hook; mirrors tenantMemberService.
func (s *tenantInvitationService) emitAudit(ctx context.Context, entry *types.AuditLog) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Log(ctx, entry)
}

// detailsFor packs the role + invitation id into the audit Details so a
// reader can reconstruct "Alice invited Bob as Admin (inv #42)" without
// joining back to the invitations table.
func detailsFor(invID uint64, role types.TenantRole) types.JSON {
	b, _ := json.Marshal(map[string]any{
		"invitation_id": invID,
		"role":          string(role),
	})
	return types.JSON(b)
}

// sweep transitions overdue pending rows to expired before any List/
// Accept/Decline/Count read. Failures are logged and swallowed — a
// transient sweep error must not block a user from reading their
// inbox; the next call will sweep again.
func (s *tenantInvitationService) sweep(ctx context.Context) {
	if _, err := s.repo.SweepExpired(ctx, s.now()); err != nil {
		logger.Warnf(ctx, "tenant_invitation lazy sweep failed: %v", err)
	}
}

// Create issues a new pending invitation. Returns the standard
// conflict sentinels for the duplicate-pending and already-member
// cases.
func (s *tenantInvitationService) Create(
	ctx context.Context,
	tenantID uint64,
	inviteeUserID string,
	role types.TenantRole,
	invitedBy *string,
	message string,
) (*types.TenantInvitation, error) {
	if !role.IsValid() {
		return nil, ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, role); err != nil {
		return nil, err
	}
	// T05：产品层只分配 admin / viewer。owner 走开通/交接，contributor 停用。
	if !IsAssignableMemberRole(role) {
		return nil, ErrInvitationRoleNotAssignable
	}
	// Reject early if the invitee is already an active member; the
	// handler renders this as "they're already in" rather than the
	// generic conflict.
	existing, err := s.memberSvc.GetMembership(ctx, inviteeUserID, tenantID)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.Status == types.TenantMemberStatusActive {
		return nil, ErrAlreadyMember
	}
	// 一号一空间（T04 / AC-16）：邀请对象已属于其他空间（active/invited）
	// 时拒绝，避免发出注定无法接受的跨空间邀请。分享链接没有 invitee，
	// 不做用户级校验。
	//
	// C5：单租户外壳开启且目标是默认空间时豁免——实名邀请的发出必须与
	// 「默认空间邀请接受绕守卫」的已批准例外一致，否则管理界面永远发不出
	// 这类邀请。其它空间与关闭外壳时保持旧规则。
	if checker, ok := s.memberSvc.(singleSpaceMemberChecker); ok && !s.isDefaultSpaceInvite(tenantID) {
		if err := checker.assertSingleSpaceMembership(ctx, inviteeUserID, tenantID); err != nil {
			return nil, err
		}
	}

	now := s.now()
	inv := &types.TenantInvitation{
		TenantID:      tenantID,
		InviteeUserID: inviteeUserID,
		InvitedBy:     invitedBy,
		Role:          role,
		Status:        types.TenantInvitationStatusPending,
		Message:       message,
		ExpiresAt:     now.Add(invitationTTL()),
	}
	if err := s.repo.Create(ctx, inv); err != nil {
		if errors.Is(err, apprepo.ErrPendingInvitationExists) {
			return nil, ErrPendingInvitationExists
		}
		return nil, err
	}

	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationSent,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: inviteeUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      detailsFor(inv.ID, role),
	})
	return inv, nil
}

// Accept 把一条 pending 邀请转为 accepted，并在同一流程里创建 active 的
// tenant_members 行。两次写入不包在同一个数据库事务里：TenantMemberService.AddMember
// 自己负责写入与审计事件，跨服务包事务会强迫审计日志与之同提交/回滚。
// 因此用顺序保证用户可见的失败语义是「这次接受没成功」：先写成员关系，
// 成功后才把邀请标记为 accepted。若标记时竞争失败，对方已把该行推进到
// pending/accepted，稍后重试会看到 ErrInvitationNotPending，由处理器返回 409。
func (s *tenantInvitationService) Accept(
	ctx context.Context,
	invID uint64,
	callerUserID string,
) (*types.TenantMember, error) {
	s.sweep(ctx)

	inv, err := s.repo.GetByID(ctx, invID)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, ErrInvitationNotFound
	}
	if inv.InviteeUserID != callerUserID {
		return nil, ErrInvitationForbidden
	}
	if inv.Status != types.TenantInvitationStatusPending {
		return nil, ErrInvitationNotPending
	}
	if inv.IsExpired(s.now()) {
		// The sweep above should have flipped it already, but a row
		// can age past expires_at between the sweep and this read.
		// Treat it as expired regardless.
		return nil, ErrInvitationExpired
	}
	// T05：历史 owner / contributor 邀请不能写入成员行。校验必须在
	// MarkStatusIfPending 之前，拒绝时邀请保持 pending。
	if !IsAssignableMemberRole(inv.Role) {
		return nil, ErrInvitationRoleNotAssignable
	}
	// R7-4：外壳开启时跨空间实名邀请按不存在处理（404），在锁内写入与
	// MarkStatusIfPending 之前返回；默认空间邀请照常。
	if s.roleUpgradeEnabled() && inv.TenantID != s.singleTenant.DefaultTenantID() {
		return nil, ErrInvitationNotFound
	}

	// 一号一空间（T04 / AC-15/16）：真实会员服务能共享按用户锁时，
	// 归属校验与邀请状态更新、成员写入必须在同一把锁内完成，且校验
	// 必须先于 MarkStatusIfPending（拒绝时邀请保持 pending）。
	if writer, ok := s.memberSvc.(singleSpaceMemberWriter); ok {
		return s.acceptUnderUserLock(ctx, inv, writer)
	}
	return s.acceptWithoutUserLock(ctx, inv)
}

// acceptUnderUserLock 是 Accept 的加锁路径。调用方已确认会员服务支持
// 锁内写入，避免在 PG advisory lock 上重复加锁自锁。
func (s *tenantInvitationService) acceptUnderUserLock(
	ctx context.Context,
	inv *types.TenantInvitation,
	writer singleSpaceMemberWriter,
) (*types.TenantMember, error) {
	release, err := writer.lockUser(ctx, inv.InviteeUserID)
	if err != nil {
		return nil, err
	}
	defer release()

	// 锁内重读邀请行（N7 / N18）：等待用户锁期间邀请可能已被撤销/过期，
	// 预读快照不能作为写成员行的依据。失败的返回值与既有撤销/过期一致。
	fresh, err := s.repo.GetByID(ctx, inv.ID)
	if err != nil {
		return nil, err
	}
	if fresh == nil || fresh.Status != types.TenantInvitationStatusPending {
		return nil, ErrInvitationNotPending
	}
	if fresh.IsExpired(s.now()) {
		return nil, ErrInvitationExpired
	}
	if !IsAssignableMemberRole(fresh.Role) {
		return nil, ErrInvitationRoleNotAssignable
	}
	inv = fresh

	// C2：一号一空间守卫必须先于「复用已有 active/invited 行」执行，
	// 否则收件箱里的 invited 行会绕过归属检查、提前激活跨空间邀请。
	// 只有外壳开启且目标是默认空间时才保留已批准的例外（A14）。
	if !s.acceptingDefaultSpaceInvite(inv) {
		if err := writer.assertSingleSpaceMembership(ctx, inv.InviteeUserID, inv.TenantID); err != nil {
			return nil, err
		}
	}

	// 目标空间已有 active/invited 行时，接受邀请按邀请角色生效，不能
	// 因 ErrMembershipAlreadyExists 把角色丢掉（A6/A11）。
	if handled, err := s.hasAcceptableMembership(ctx, inv); err != nil {
		return nil, err
	} else if handled {
		return s.acceptExistingInvitationMembership(ctx, inv, inv.InviteeUserID)
	}

	// 接受前快照（含软删行）：既有 suspended 行恢复、预存软删行复活、
	// mark 失败后的补偿都依赖它（R8c / E1）。
	previous, err := s.membershipSnapshotIncludingDeleted(ctx, inv.InviteeUserID, inv.TenantID)
	if err != nil {
		return nil, err
	}
	member, written, compensationPrevious, addErr := s.addMembershipFromSnapshot(
		ctx, inv, previous, func() (types.MembershipWriteResult, error) {
			return s.addInviteeMembershipWithResult(ctx, writer, inv, inv.InviteeUserID)
		})
	return s.acceptNewInvitationMembership(
		ctx, inv, inv.InviteeUserID, compensationPrevious, member, written, addErr)
}

// acceptWithoutUserLock 是会员服务替身不支持锁内写入时的回退路径。
// 与加锁路径同口径：守卫先行，成员写入/激活成功后才消耗邀请。
func (s *tenantInvitationService) acceptWithoutUserLock(
	ctx context.Context,
	inv *types.TenantInvitation,
) (*types.TenantMember, error) {
	// C2：与加锁路径同口径，一号一空间守卫先于既有成员行复用。
	if !s.acceptingDefaultSpaceInvite(inv) {
		if checker, ok := s.memberSvc.(singleSpaceMemberChecker); ok {
			if err := checker.assertSingleSpaceMembership(ctx, inv.InviteeUserID, inv.TenantID); err != nil {
				return nil, err
			}
		}
	}

	// 与加锁路径同口径：已有 active/invited 行时按邀请角色生效。
	if handled, err := s.hasAcceptableMembership(ctx, inv); err != nil {
		return nil, err
	} else if handled {
		return s.acceptExistingInvitationMembership(ctx, inv, inv.InviteeUserID)
	}

	previous, err := s.membershipSnapshotIncludingDeleted(ctx, inv.InviteeUserID, inv.TenantID)
	if err != nil {
		return nil, err
	}
	member, written, compensationPrevious, addErr := s.addMembershipFromSnapshot(
		ctx, inv, previous, func() (types.MembershipWriteResult, error) {
			return s.addMemberForInvitation(ctx, inv, inv.InviteeUserID)
		})
	return s.acceptNewInvitationMembership(
		ctx, inv, inv.InviteeUserID, compensationPrevious, member, written, addErr)
}

// MarkPendingAcceptedIfExists reconciles a stale per-user pending row when
// tenant.auto_accept_invitation joins the invitee directly. member_added
// audit from AddMember is the authoritative trail; we only flip status here.
func (s *tenantInvitationService) MarkPendingAcceptedIfExists(
	ctx context.Context,
	tenantID uint64,
	inviteeUserID string,
) error {
	s.sweep(ctx)
	inv, err := s.repo.GetPendingByPair(ctx, tenantID, inviteeUserID)
	if err != nil {
		return err
	}
	if inv == nil {
		return nil
	}
	return s.repo.MarkStatusIfPending(ctx, inv.ID, types.TenantInvitationStatusAccepted, s.now())
}

// reconcilePendingInvitation closes a per-user invitation after another
// successful join path (for example a multi-use share link) has already
// established the membership. This keeps the invitation inbox consistent
// without turning a bookkeeping failure into a failed join after the member
// row has already been committed.
//
// C7：只有本次加入的实际角色不低于实名邀请角色时才关闭它。低权限分享
// 链接不得静默消费更高权限的实名邀请（例如 admin 实名邀请 + viewer 链接），
// 否则用户会失去一次已获批准的升级机会；这类邀请保持 pending 供用户接受。
func (s *tenantInvitationService) reconcilePendingInvitation(
	ctx context.Context,
	tenantID uint64,
	inviteeUserID string,
	acceptedRole types.TenantRole,
) {
	s.sweep(ctx)
	inv, err := s.repo.GetPendingByPair(ctx, tenantID, inviteeUserID)
	if err != nil {
		logger.Warnf(ctx,
			"failed to look up pending invitation for tenant %d user %s: %v",
			tenantID, inviteeUserID, err)
		return
	}
	if inv == nil || inv.Role.Level() > acceptedRole.Level() {
		return
	}
	if err := s.repo.MarkStatusIfPending(
		ctx, inv.ID, types.TenantInvitationStatusAccepted, s.now(),
	); err != nil {
		logger.Warnf(ctx,
			"failed to reconcile pending invitation %d for tenant %d user %s: %v",
			inv.ID, tenantID, inviteeUserID, err)
	}
}

// emitInvitationAccepted writes the rbac.invitation_accepted audit row.
// Actor is the invitee (acting on their own inbox); target is the same
// user since the action is self-directed.
func (s *tenantInvitationService) emitInvitationAccepted(ctx context.Context, inv *types.TenantInvitation) {
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     inv.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationAccepted,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: inv.InviteeUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      detailsFor(inv.ID, inv.Role),
	})
}

// Decline transitions the pending row into declined. Only the invitee
// themselves can call this.
func (s *tenantInvitationService) Decline(
	ctx context.Context,
	invID uint64,
	callerUserID string,
) error {
	s.sweep(ctx)

	inv, err := s.repo.GetByID(ctx, invID)
	if err != nil {
		return err
	}
	if inv == nil {
		return ErrInvitationNotFound
	}
	if inv.InviteeUserID != callerUserID {
		return ErrInvitationForbidden
	}
	if inv.Status != types.TenantInvitationStatusPending {
		return ErrInvitationNotPending
	}
	if inv.IsExpired(s.now()) {
		return ErrInvitationExpired
	}

	if err := s.repo.MarkStatusIfPending(ctx, invID, types.TenantInvitationStatusDeclined, s.now()); err != nil {
		return ErrInvitationNotPending
	}

	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     inv.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationDeclined,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: inv.InviteeUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      detailsFor(inv.ID, inv.Role),
	})
	return nil
}

// Revoke transitions the pending row into revoked. Route-layer Owner
// gate guarantees the caller is allowed to act on this tenant; this
// method does not re-check role.
func (s *tenantInvitationService) Revoke(ctx context.Context, invID uint64) error {
	s.sweep(ctx)

	inv, err := s.repo.GetByID(ctx, invID)
	if err != nil {
		return err
	}
	if inv == nil {
		return ErrInvitationNotFound
	}
	if inv.Status != types.TenantInvitationStatusPending {
		return ErrInvitationNotPending
	}

	if err := s.repo.MarkStatusIfPending(ctx, invID, types.TenantInvitationStatusRevoked, s.now()); err != nil {
		return ErrInvitationNotPending
	}

	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     inv.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationRevoked,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: inv.InviteeUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      detailsFor(inv.ID, inv.Role),
	})
	return nil
}

// GetByID returns the row or (nil, nil) without sweeping. The handler
// uses this for narrow per-row checks where running a full sweep just
// to read one row would be wasted work; List* paths still sweep.
func (s *tenantInvitationService) GetByID(
	ctx context.Context,
	invID uint64,
) (*types.TenantInvitation, error) {
	return s.repo.GetByID(ctx, invID)
}

// ListByTenant sweeps then returns. The tenant-side management UI
// expects expired rows to surface correctly; running the sweep here
// guarantees the page reflects reality even if no other code path has
// touched the table recently.
func (s *tenantInvitationService) ListByTenant(
	ctx context.Context,
	tenantID uint64,
	includeTerminal bool,
) ([]*types.TenantInvitation, error) {
	s.sweep(ctx)
	return s.repo.ListByTenant(ctx, tenantID, includeTerminal)
}

// ListTenantInvitationsPage sweeps then returns a page plus total rows
// matching the same filter as ListByTenant.
func (s *tenantInvitationService) ListTenantInvitationsPage(
	ctx context.Context,
	tenantID uint64,
	includeTerminal bool,
	page, pageSize int,
) ([]*types.TenantInvitation, int64, error) {
	const (
		defSize = 20
		maxSize = 100
	)
	s.sweep(ctx)
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = defSize
	}
	if pageSize > maxSize {
		pageSize = maxSize
	}
	total, err := s.repo.CountByTenantList(ctx, tenantID, includeTerminal)
	if err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	rows, err := s.repo.ListByTenantPage(ctx, tenantID, includeTerminal, offset, pageSize)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// ListByInvitee sweeps then returns. Same reasoning as ListByTenant.
func (s *tenantInvitationService) ListByInvitee(
	ctx context.Context,
	inviteeUserID string,
	includeTerminal bool,
) ([]*types.TenantInvitation, error) {
	s.sweep(ctx)
	return s.repo.ListByInvitee(ctx, inviteeUserID, includeTerminal)
}

// CountPendingByInvitee sweeps then counts. The avatar-row badge polls
// this endpoint so a stale sweep would manifest as a phantom "1" on
// the bell icon for the full polling interval; sweeping inline is
// worth the extra UPDATE.
func (s *tenantInvitationService) CountPendingByInvitee(
	ctx context.Context,
	inviteeUserID string,
) (int64, error) {
	s.sweep(ctx)
	return s.repo.CountPendingByInvitee(ctx, inviteeUserID)
}

// invitationTokenBytes is the raw entropy length for share-link
// tokens before base64url encoding. 32 bytes -> 256 bits, well above
// the 128-bit floor for unguessable opaque tokens.
const invitationTokenBytes = 32

// generateShareLinkToken returns a freshly-randomised plaintext token
// (base64url, no padding) for a new share-link invitation.
func generateShareLinkToken() (string, error) {
	buf := make([]byte, invitationTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// CreateShareLink issues a multi-use share-link invitation. The token
// is generated server-side and persisted plaintext on the row so the
// management UI can re-display it on demand. Per-user invitation
// constraints (already-member, duplicate-pending) do NOT apply here:
// share-link rows have no specific invitee, multiple can coexist on
// the same tenant, and consumption is non-destructive (see
// AcceptByToken).
func (s *tenantInvitationService) CreateShareLink(
	ctx context.Context,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
	message string,
) (*types.TenantInvitation, string, error) {
	if !role.IsValid() {
		return nil, "", ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, role); err != nil {
		return nil, "", err
	}
	// T05：分享链接同样只分配 admin / viewer。
	if !IsAssignableMemberRole(role) {
		return nil, "", ErrInvitationRoleNotAssignable
	}
	token, err := generateShareLinkToken()
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	inv := &types.TenantInvitation{
		TenantID:      tenantID,
		InviteeUserID: "", // share-link rows have no specific invitee
		Token:         token,
		InvitedBy:     invitedBy,
		Role:          role,
		Status:        types.TenantInvitationStatusPending,
		Message:       message,
		ExpiresAt:     now.Add(invitationTTL()),
	}
	if err := s.repo.Create(ctx, inv); err != nil {
		return nil, "", err
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:    tenantID,
		ActorUserID: auditActor(ctx),
		ActorRole:   auditActorRole(ctx),
		Action:      types.AuditActionInvitationSent,
		TargetType:  "tenant_invitation",
		TargetID:    strconv.FormatUint(inv.ID, 10),
		// TargetUserID intentionally empty — share-link has no invitee yet.
		Outcome: types.AuditOutcomeSuccess,
		Details: detailsFor(inv.ID, role),
	})
	return inv, token, nil
}

// LookupByToken resolves a plaintext share-link token to its row.
// Sweeps overdue rows first so an expired link is reflected as
// expired rather than letting the registration page accept it for a
// few extra seconds. Multi-use semantics: a successful lookup does
// not consume or modify the row.
func (s *tenantInvitationService) LookupByToken(
	ctx context.Context,
	plainToken string,
) (*types.TenantInvitation, error) {
	plainToken = strings.TrimSpace(plainToken)
	if plainToken == "" {
		return nil, ErrInvitationTokenInvalid
	}
	s.sweep(ctx)
	inv, err := s.repo.GetActiveByToken(ctx, plainToken)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, ErrInvitationTokenInvalid
	}
	if inv.IsExpired(s.now()) {
		return nil, ErrInvitationTokenInvalid
	}
	// B3b/OQ3：外壳开启时跨空间邀请预览与接受同口径按失效处理，避免
	// 在登录页泄露租户名/角色/可用预览；默认空间邀请照常返回。
	if s.roleUpgradeEnabled() && inv.TenantID != s.singleTenant.DefaultTenantID() {
		return nil, ErrInvitationTokenInvalid
	}
	return inv, nil
}

// AcceptByToken adds newUserID to the share-link's tenant + role.
// Unlike Accept, the invitation row itself is NOT mutated — share-link
// rows stay pending across uses. Idempotent: an existing membership
// is returned untouched (callers shouldn't see role downgrade just
// because they clicked the same link twice from different devices).
func (s *tenantInvitationService) AcceptByToken(
	ctx context.Context,
	plainToken string,
	newUserID string,
) (*types.TenantMember, error) {
	if newUserID == "" {
		return nil, errors.New("newUserID is required")
	}
	inv, err := s.LookupByToken(ctx, plainToken)
	if err != nil {
		return nil, err
	}
	// T05：历史 owner / contributor 分享链接不能写入成员行。
	if !IsAssignableMemberRole(inv.Role) {
		return nil, ErrInvitationRoleNotAssignable
	}
	// B3/OQ3：单租户外壳开启时跨空间分享链接直接按失效处理，且必须在
	// 写任何成员行之前返回（handler 映射为 410，前端显示「链接已失效」）。
	if s.roleUpgradeEnabled() && inv.TenantID != s.singleTenant.DefaultTenantID() {
		return nil, ErrInvitationTokenInvalid
	}
	// 一号一空间（T04 / AC-15/16）：分享链接加入同样在按用户锁内做归属
	// 校验再写成员行；拒绝时不产生成员关系。
	if writer, ok := s.memberSvc.(singleSpaceMemberWriter); ok {
		release, lockErr := writer.lockUser(ctx, newUserID)
		if lockErr != nil {
			return nil, lockErr
		}
		defer release()
		// 锁内重读分享链接（N18）：LookupByToken 只是锁前快速失败；等待
		// 期间链接可能已被撤销/过期，撤销成功后不能再写成员行。无效/过期
		// /撤销统一返回 ErrInvitationTokenInvalid（与 LookupByToken 一致）。
		fresh, freshErr := s.repo.GetByID(ctx, inv.ID)
		if freshErr != nil {
			return nil, freshErr
		}
		if fresh == nil ||
			fresh.Status != types.TenantInvitationStatusPending ||
			fresh.IsExpired(s.now()) {
			return nil, ErrInvitationTokenInvalid
		}
		if !IsAssignableMemberRole(fresh.Role) {
			return nil, ErrInvitationRoleNotAssignable
		}
		inv = fresh
		// R7-5：默认空间已有 suspended/软删成员行的用户不得凭分享链接自行
		// 恢复访问；必须在任何成员写入/复活之前拒绝。
		if err := s.rejectDefaultSpaceTokenRevival(ctx, inv, newUserID); err != nil {
			return nil, err
		}
		// A15：与收件箱 Accept 同口径——单租户默认空间的邀请链接/分享链接
		// 接受绕一号一空间守卫（保留旧空间关系，角色按邀请行写入）；其它
		// 邀请保持 fail-closed 校验。
		if !s.acceptingDefaultSpaceInvite(inv) {
			if err := writer.assertSingleSpaceMembership(ctx, newUserID, inv.TenantID); err != nil {
				return nil, err
			}
		}
		member, addErr := s.addInviteeMembership(ctx, writer, inv, newUserID)
		return s.finishTokenAccept(ctx, inv, newUserID, member, addErr)
	}
	// R7-5：替身/无锁路径同口径，在写入前拒绝 suspended/软删行的自助恢复。
	if err := s.rejectDefaultSpaceTokenRevival(ctx, inv, newUserID); err != nil {
		return nil, err
	}
	member, err := s.memberSvc.AddMember(ctx, newUserID, inv.TenantID, inv.Role, inv.InvitedBy)
	return s.finishTokenAccept(ctx, inv, newUserID, member, err)
}

// rejectDefaultSpaceTokenRevival 阻止默认空间的分享链接复活 suspended 或
// 软删成员行（R7-5）。只作用于外壳开启的默认空间；其它空间/外壳关闭保持
// 既有行为。读取失败原样返回（fail-closed），不写成员行。
func (s *tenantInvitationService) rejectDefaultSpaceTokenRevival(
	ctx context.Context, inv *types.TenantInvitation, userID string,
) error {
	if !s.acceptingDefaultSpaceInvite(inv) {
		return nil
	}
	previous, err := s.membershipSnapshotIncludingDeleted(ctx, userID, inv.TenantID)
	if err != nil {
		return err
	}
	if previous == nil {
		return nil
	}
	if previous.DeletedAt.Valid || previous.Status == types.TenantMemberStatusSuspended {
		return ErrInvitationTokenInvalid
	}
	return nil
}

// finishTokenAccept 收敛分享链接加入成功/失败后的簿记：幂等返回已有
// 成员、用量计数、关闭 direct invitation、审计。
func (s *tenantInvitationService) finishTokenAccept(
	ctx context.Context,
	inv *types.TenantInvitation,
	newUserID string,
	member *types.TenantMember,
	addErr error,
) (*types.TenantMember, error) {
	if addErr != nil {
		return s.finishTokenAcceptOnError(ctx, inv, newUserID, addErr)
	}
	// Bump usage counter so the management UI can show "N 人已加入".
	// Best-effort: a failure here doesn't undo the membership the user
	// just earned — log and move on. The counter is for display only;
	// audit log + tenant_members rows are the authoritative trail.
	if incErr := s.repo.IncrementAcceptedCount(ctx, inv.ID); incErr != nil {
		logger.Warnf(ctx,
			"share-link %d accepted_count bump failed (membership still created): %v",
			inv.ID, incErr)
	}
	// A user may have received a direct invitation and then joined through
	// a share link first. Close that direct invitation now so its notification
	// cannot be accepted a second time and produce a misleading audit event.
	// C7：仅当本次加入角色不低于实名邀请角色时才关闭。
	s.reconcilePendingInvitation(ctx, inv.TenantID, newUserID, member.Role)
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     inv.TenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionInvitationAccepted,
		TargetType:   "tenant_invitation",
		TargetID:     strconv.FormatUint(inv.ID, 10),
		TargetUserID: newUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      detailsFor(inv.ID, inv.Role),
	})
	return member, nil
}

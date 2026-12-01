package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// isDuplicateMembership recognises the unique-constraint violation that
// the tenant_members partial unique index throws when two concurrent
// AddMember / EnsureOwner calls race past the in-service Get() check.
// We map this to ErrMembershipAlreadyExists so handlers can return 409
// instead of an opaque 500; the underlying DB still rejects the second
// insert, so this is purely about error-translation, not weakening any
// invariant.
//
// gorm.ErrDuplicatedKey covers the dialect-translated case (gorm ≥1.25
// with TranslateError enabled). The string match on "duplicate" /
// "unique" is the fallback for raw drivers that don't surface the
// sentinel — Postgres "duplicate key value violates unique constraint",
// SQLite "UNIQUE constraint failed", MySQL "Duplicate entry" all
// contain at least one of those tokens.
func isDuplicateMembership(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate") || strings.Contains(msg, "unique constraint")
}

// Sentinel errors returned by tenantMemberService. Callers compare with
// errors.Is to render appropriate HTTP responses (404 / 409 / 403).
var (
	// ErrMembershipNotFound is returned when no active membership row
	// matches the (user, tenant) pair the caller requested.
	ErrMembershipNotFound = errors.New("tenant membership not found")

	// ErrMembershipAlreadyExists is returned by AddMember when the
	// (user, tenant) pair already has an active membership.
	ErrMembershipAlreadyExists = errors.New("tenant membership already exists")

	// ErrInvalidTenantRole is returned when the caller passes a role
	// value that is not one of the four defined TenantRole constants.
	ErrInvalidTenantRole = errors.New("invalid tenant role")

	// ErrAPIKeyCannotAssignOwner is returned when an API-key principal
	// attempts to persist the Owner role through member or invitation
	// management. manage_members deliberately excludes ownership transfer:
	// a machine principal may manage lower roles, but must never mint a
	// durable human Owner who could subsequently manage API keys or delete
	// the tenant.
	ErrAPIKeyCannotAssignOwner = errors.New("API keys cannot assign the owner role")

	// ErrLastOwner is returned when an operation would leave the tenant
	// without an active Owner. Demoting the last Owner or removing them
	// is forbidden; an explicit ownership transfer must happen first.
	ErrLastOwner = errors.New("cannot demote or remove the last active owner of the tenant")

	// ErrMembershipChanged 表示事务内复核发现目标角色已与调用方预读的
	// expectedRole 不一致（并发提权/降级），应让调用方刷新后重试（T32）。
	ErrMembershipChanged = errors.New("tenant membership role changed")

	// ErrOwnerDemotionRequiresTransfer 表示直接降级 owner；必须先走
	// transfer-owner 交接（T32 / AC-13 / AC-20）。
	ErrOwnerDemotionRequiresTransfer = errors.New("owner demotion requires ownership transfer")

	// ErrTargetPrivileged 表示目标账号是系统管理员或跨空间超管。
	// 非系统管理员不能修改其角色（AC-5）。
	ErrTargetPrivileged = errors.New("target is a platform administrator")

	// ErrTargetOwnsWorkspace 表示目标在别的空间持有 active owner。
	// 非系统管理员不能修改其角色（AC-6）。
	ErrTargetOwnsWorkspace = errors.New("target owns another workspace")
)

const (
	listMembersDefaultPageSize = 20
	listMembersMaxPageSize     = 100
)

// tenantMemberService implements interfaces.TenantMemberService.
type tenantMemberService struct {
	repo      interfaces.TenantMemberRepository
	audit     interfaces.AuditLogService     // optional; nil ⇒ no audit, business ops still succeed
	userRepo  interfaces.UserRepository      // optional; used to clear stale home-tenant pointers
	tokenRepo interfaces.AuthTokenRepository // optional; used to revoke sessions after removal
}

// NewTenantMemberService constructs the service. Wired up via the DI
// container alongside the other application services. The auditService
// is optional — passing nil disables durable audit but keeps the
// underlying mutations working, so a container reshuffle that
// constructs tenant_member before audit_log won't crash and tests
// don't need to stub the dependency unless they care about audit
// behaviour.
//
// userRepo / tokenRepo are also optional and only used by RemoveMember
// cleanup: after a membership is soft-deleted we best-effort clear a
// dangling users.tenant_id / LastActiveTenantID and revoke outstanding
// sessions so the removed user cannot keep a JWT scoped to a workspace
// they no longer belong to. Passing nil keeps unit tests that only
// exercise membership invariants free of extra stubs.
func NewTenantMemberService(
	repo interfaces.TenantMemberRepository,
	audit interfaces.AuditLogService,
	userRepo interfaces.UserRepository,
	tokenRepo interfaces.AuthTokenRepository,
) interfaces.TenantMemberService {
	return &tenantMemberService{
		repo:      repo,
		audit:     audit,
		userRepo:  userRepo,
		tokenRepo: tokenRepo,
	}
}

// emitAudit is the per-mutation audit hook. Best-effort: a nil audit
// service or a write failure is logged inside the audit service itself
// and never bubbles up to the caller. RBAC mutations succeed even if
// audit is unavailable; the alternative (failing the business op when
// the audit table is down) is far worse.
func (s *tenantMemberService) emitAudit(ctx context.Context, entry *types.AuditLog) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Log(ctx, entry)
}

// auditActorRole picks up the caller's role at write-time. Empty if
// auth middleware didn't set it (e.g. service-internal flows like
// EnsureOwner during register, where there is no "caller").
func auditActorRole(ctx context.Context) string {
	return string(types.TenantRoleFromContext(ctx))
}

// auditActor returns the calling user id from context, "" when no
// authenticated caller is present (service-internal paths).
func auditActor(ctx context.Context) string {
	uid, _ := types.UserIDFromContext(ctx)
	return uid
}

// rejectAPIKeyOwnerAssignment is the service-layer boundary shared by
// direct membership writes and both invitation creation paths. Route RBAC
// intentionally defers API-key authorization to APIKeyGate, so checking the
// authenticated principal in the service is required to preserve the
// manage_members "no ownership transfer" contract across every caller.
func rejectAPIKeyOwnerAssignment(ctx context.Context, role types.TenantRole) error {
	if role != types.TenantRoleOwner {
		return nil
	}
	if _, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		return ErrAPIKeyCannotAssignOwner
	}
	return nil
}

// AddMember inserts a new active membership row. Returns
// ErrMembershipAlreadyExists if the user is already an active member of
// the tenant, and ErrInvalidTenantRole for unknown roles.
//
// 一号一空间（T04）：整个「查归属 + 写成员 + 回填 home」在同一把按用户
// 的锁内完成，避免并发的 AddMember / 邀请接受 / 开通 owner 空间互相
// 越过归属检查。锁与 ProvisionOwnerSpace 同名（LockUserProvision）。
func (s *tenantMemberService) AddMember(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	release, err := s.lockUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.addMemberLocked(ctx, userID, tenantID, role, invitedBy)
}

// addMemberLocked 是 AddMember 的锁内实现。调用方必须已持有 userID 的
// 用户级锁；邀请接受等路径借此避免重复加锁（PG advisory lock 自锁）。
func (s *tenantMemberService) addMemberLocked(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	return s.addMemberLockedWithGuard(ctx, userID, tenantID, role, invitedBy, true)
}

// addMemberLockedWithGuard 是 addMemberLocked 的实现体。只有单租户默认空间
// 的邀请接受路径会传 enforceSingleSpace=false（A14）：过渡期保留旧空间成员
// 关系、由 P4 统一收敛，与 JoinDefaultSpace 同口径（D15/D23）。其余路径
// 必须保持一号一空间守卫（AC-15/16）。
func (s *tenantMemberService) addMemberLockedWithGuard(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
	enforceSingleSpace bool,
) (*types.TenantMember, error) {
	if !role.IsValid() {
		return nil, ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, role); err != nil {
		return nil, err
	}
	existing, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		// 挂起的旧关系不等于「已是成员」：重新邀请/重新加入要恢复该行，
		// 否则邀请侧会把邀请标成 accepted 后拿到已挂起的旧成员（假成功）。
		// 恢复同样受一号一空间约束：用户若已 active/invited 在别的空间，
		// 不能借恢复挂起行变成两个空间。
		if existing.Status == types.TenantMemberStatusSuspended {
			if enforceSingleSpace {
				if err := s.assertSingleSpaceMembership(ctx, userID, tenantID); err != nil {
					return nil, err
				}
			}
			return s.reactivateSuspendedLocked(ctx, userID, tenantID, role, invitedBy)
		}
		return nil, ErrMembershipAlreadyExists
	}
	// 同租户已有成员关系不触发跨空间拒绝（幂等/重复错误交给上面）；这里
	// 只拦「已属于其他空间」。
	if enforceSingleSpace {
		if err := s.assertSingleSpaceMembership(ctx, userID, tenantID); err != nil {
			return nil, err
		}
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

// suspendedMemberReactivator 是「挂起后重新加入」依赖的可选仓储能力。
// 单独定义窄接口，让只实现 TenantMemberRepository 的既有测试替身继续可
// 编译；真实仓储实现它，生产路径因此总能恢复挂起行。
type suspendedMemberReactivator interface {
	ReactivateSuspended(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

// reactivateSuspendedLocked 恢复被挂起的旧成员行：status→active、role 取
// 本次请求角色、joined_at 记为本次重新加入时间、invited_by 取本次值。
// 收尾与新建一致（member_added 审计 + home 回填）。调用方必须已持有该
// 用户的用户级锁。
//
// 并发请求已先把行恢复为 active 时按「已是成员」返回，由邀请侧幂等分支
// 回读最新成员。
func (s *tenantMemberService) reactivateSuspendedLocked(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	reactivator, ok := s.repo.(suspendedMemberReactivator)
	if !ok {
		// 测试替身没有恢复能力：保持旧的「已是成员」语义。
		return nil, ErrMembershipAlreadyExists
	}
	member, err := reactivator.ReactivateSuspended(ctx, userID, tenantID, role, invitedBy)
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

// EnsureOwner is idempotent: if the user already has an active membership
// in the tenant it is returned unchanged; otherwise a new owner row is
// created. Used by Register/OIDC paths so re-running Register on an
// existing user (e.g. after a partial failure) does not double-insert.
//
// 一号一空间（T04）：整段逻辑在按用户锁内执行；ProvisionOwnerSpace 等
// 已持锁路径改用 ensureOwnerLocked，避免重复加锁。
func (s *tenantMemberService) EnsureOwner(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	release, err := s.lockUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.ensureOwnerLocked(ctx, userID, tenantID)
}

// ensureOwnerLocked 是 EnsureOwner 的锁内实现。调用方必须已持有 userID
// 的用户级锁。
func (s *tenantMemberService) ensureOwnerLocked(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	existing, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		// 同租户已有成员关系原样返回；只有 active 才作为 home。
		if existing.Status == types.TenantMemberStatusActive {
			s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
		}
		return existing, nil
	}
	// 非超管已属于其他空间时拒绝，不能把 owner 身份发到第二个空间。
	if err := s.assertSingleSpaceMembership(ctx, userID, tenantID); err != nil {
		return nil, err
	}
	// 唯一 owner 模型：空间已有任意未删除 owner 行（不限 status）时不再
	// 创建第二个 owner，直接返回已有 owner。suspended owner 仍占唯一索引
	// 的位，不能被绕过；需要恢复/交接时走对应流程。
	members, err := s.repo.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if m.Role == types.TenantRoleOwner {
			logger.Infof(ctx,
				"EnsureOwner skipped: tenant=%d already has owner user=%s status=%s",
				tenantID, m.UserID, m.Status)
			return m, nil
		}
	}
	member := &types.TenantMember{
		UserID:   userID,
		TenantID: tenantID,
		Role:     types.TenantRoleOwner,
		Status:   types.TenantMemberStatusActive,
		JoinedAt: time.Now(),
	}
	if err := s.repo.Create(ctx, member); err != nil {
		// Idempotent contract: if a concurrent Ensure/AddMember beat us
		// (two simultaneous registrations of the same user, or the
		// orphan-tenant self-heal path firing on parallel JWTs), the
		// partial unique index rejects the second insert. Re-read and
		// return the winning row so EnsureOwner stays observably
		// idempotent.
		if isDuplicateMembership(err) {
			if winner, getErr := s.repo.Get(ctx, userID, tenantID); getErr == nil && winner != nil {
				logger.Infof(ctx,
					"EnsureOwner lost race for user=%s tenant=%d, returning winning row (role=%s)",
					userID, tenantID, winner.Role)
				return winner, nil
			}
		}
		return nil, err
	}
	s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
	logger.Infof(ctx, "Bootstrapped owner membership for user=%s tenant=%d", userID, tenantID)
	return member, nil
}

// GetMembership returns the active membership or (nil, nil) when absent.
func (s *tenantMemberService) GetMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	return s.repo.Get(ctx, userID, tenantID)
}

// AuditMemberPasswordReset 落一条重置成功的 rbac.member_password_reset
// 审计。handler 在 userService.AdminResetPassword 成功后，通过可选的
// interfaces.MemberPasswordResetAuditor 窄接口调用本方法。
//
// Details 只记目标用户与目标角色：新密码（以及它的哈希）绝不进审计、
// 不进日志。审计本身是尽力而为，失败不影响已经完成的密码重置。
func (s *tenantMemberService) AuditMemberPasswordReset(
	ctx context.Context,
	tenantID uint64,
	targetUserID string,
	targetRole types.TenantRole,
) {
	details, _ := json.Marshal(map[string]string{
		"target_user_id": targetUserID,
		"target_role":    string(targetRole),
	})
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberPasswordReset,
		TargetType:   "tenant_member",
		TargetUserID: targetUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      types.JSON(details),
	})
}

// ListByUser proxies to the repository; included on the service so HTTP
// handlers depend only on the service interface.
func (s *tenantMemberService) ListByUser(ctx context.Context, userID string) ([]*types.TenantMember, error) {
	return s.repo.ListByUser(ctx, userID)
}

// ListByTenant proxies to the repository.
func (s *tenantMemberService) ListByTenant(ctx context.Context, tenantID uint64) ([]*types.TenantMember, error) {
	return s.repo.ListByTenant(ctx, tenantID)
}

// ListMembersPage returns a slice plus total matching query (handlers parse
// page/page_size; defensive clamps here mirror list handler limits).
func (s *tenantMemberService) ListMembersPage(
	ctx context.Context,
	tenantID uint64,
	query string,
	page, pageSize int,
) ([]*types.TenantMember, int64, error) {
	query = strings.TrimSpace(query)
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = listMembersDefaultPageSize
	}
	if pageSize > listMembersMaxPageSize {
		pageSize = listMembersMaxPageSize
	}
	total, err := s.repo.CountFilteredByTenant(ctx, tenantID, query)
	if err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	members, err := s.repo.ListPagedByTenant(ctx, tenantID, query, offset, pageSize)
	if err != nil {
		return nil, 0, err
	}
	return members, total, nil
}

// HasAnyMembers proxies to the repository.
func (s *tenantMemberService) HasAnyMembers(ctx context.Context, tenantID uint64) (bool, error) {
	return s.repo.HasAnyMembers(ctx, tenantID)
}

// CountActiveOwners proxies to the repository。认证中间件的孤儿空间自愈
// 按「active owner 数」判断，而不是「是否已有任意成员」。
func (s *tenantMemberService) CountActiveOwners(ctx context.Context, tenantID uint64) (int64, error) {
	return s.repo.CountActiveOwners(ctx, tenantID)
}

// HasRevokedAccess 判断用户是否被移出了所有曾加入的空间:
// 活跃成员关系为 0,但存在至少一条软删成员关系。
//
// 系统管理员与跨租户超管不受该限制(CreateTenant 对他们本就走
// catalog 管理路径);任一活跃成员关系存在也立即返回 false。
// userRepo 未注入(部分单测/局部 DI)时跳过超管豁免,只按成员关系判断。
func (s *tenantMemberService) HasRevokedAccess(ctx context.Context, userID string) (bool, error) {
	if strings.TrimSpace(userID) == "" {
		return false, nil
	}

	if s.userRepo != nil {
		user, err := s.userRepo.GetUserByID(ctx, userID)
		if err != nil {
			return false, err
		}
		if user != nil && (user.IsSystemAdmin || user.CanAccessAllTenants) {
			return false, nil
		}
	}

	active, err := s.repo.ListByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	if len(active) > 0 {
		return false, nil
	}

	deleted, err := s.repo.CountDeletedByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	return deleted > 0, nil
}

// UpdateRole enforces the "cannot demote the last Owner" invariant before
// delegating to the repository. Re-promoting an existing Owner is a no-op
// from the invariant's perspective.
func (s *tenantMemberService) UpdateRole(
	ctx context.Context,
	userID string,
	tenantID uint64,
	newRole types.TenantRole,
) error {
	if !newRole.IsValid() {
		return ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, newRole); err != nil {
		return err
	}
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return err
	}
	if current == nil {
		return ErrMembershipNotFound
	}
	if current.Role == newRole {
		return nil
	}
	if err := s.guardOwnerPromotionTarget(ctx, userID, tenantID, newRole); err != nil {
		return err
	}
	oldRole := current.Role
	// Owner demotion is the dangerous path: two concurrent demotions of
	// two different Owners with the old "Get → Count → Update" sequence
	// could each observe count=2 and both commit, leaving the tenant
	// ownerless. Route through the repo's atomic helper instead, which
	// takes a row-level UPDATE lock on every other active Owner before
	// committing the role change.
	if current.Role == types.TenantRoleOwner && newRole != types.TenantRoleOwner {
		err := s.repo.DemoteOwnerAtomically(ctx, userID, tenantID, newRole)
		switch {
		case errors.Is(err, apprepo.ErrLastOwner):
			return ErrLastOwner
		case err != nil:
			return err
		}
		s.emitRoleChangeAudit(ctx, tenantID, userID, oldRole, newRole)
		return nil
	}
	if err := s.repo.UpdateRole(ctx, userID, tenantID, newRole); err != nil {
		return err
	}
	s.emitRoleChangeAudit(ctx, tenantID, userID, oldRole, newRole)
	return nil
}

// guardedRoleUpdater 是 UpdateRoleGuarded 依赖的可选仓储能力。单独定义
// 窄接口，让只实现 TenantMemberRepository 的既有测试替身继续可编译。
type guardedRoleUpdater interface {
	UpdateRoleGuarded(
		ctx context.Context,
		userID string,
		tenantID uint64,
		expectedRole, newRole types.TenantRole,
		allowOwnerDemotion bool,
	) error
}

// UpdateRoleGuarded 在事务内按 expectedRole 做 CAS 角色变更（T32）。
// 直接把 owner 降为非 owner 一律拒绝，除非 allowOwnerDemotion 为真，
// 而该参数只允许 transfer-owner 交接流程设置。“最后一个 owner”约束在
// 仓储事务内执行；expectedRole 过期时返回 ErrMembershipChanged。
func (s *tenantMemberService) UpdateRoleGuarded(
	ctx context.Context,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
	allowOwnerDemotion bool,
) error {
	if !newRole.IsValid() {
		return ErrInvalidTenantRole
	}
	if err := rejectAPIKeyOwnerAssignment(ctx, newRole); err != nil {
		return err
	}
	// T06 目标保护先于最后 owner 原子保护：普通管理员不能改 owner 或同级
	// 管理员，拒绝返回 403 AppError（而不是 ErrLastOwner 的 409）。
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return err
	}
	if current == nil {
		return ErrMembershipNotFound
	}
	if err := memberTargetProtection(ctx, userID, current.Role, false); err != nil {
		return err
	}
	if expectedRole == types.TenantRoleOwner && newRole != types.TenantRoleOwner && !allowOwnerDemotion {
		return ErrOwnerDemotionRequiresTransfer
	}
	if newRole == types.TenantRoleOwner {
		if err := s.guardOwnerPromotionTarget(ctx, userID, tenantID, newRole); err != nil {
			return err
		}
	}

	if updater, ok := s.repo.(guardedRoleUpdater); ok {
		err := updater.UpdateRoleGuarded(ctx, userID, tenantID, expectedRole, newRole, allowOwnerDemotion)
		switch {
		case err == nil:
			if expectedRole != newRole {
				s.emitRoleChangeAudit(ctx, tenantID, userID, expectedRole, newRole)
			}
			return nil
		case errors.Is(err, apprepo.ErrLastOwner):
			return ErrLastOwner
		case errors.Is(err, apprepo.ErrRoleChanged):
			return ErrMembershipChanged
		case errors.Is(err, apprepo.ErrOwnerDemotionRequiresTransfer):
			return ErrOwnerDemotionRequiresTransfer
		case errors.Is(err, gorm.ErrRecordNotFound):
			return ErrMembershipNotFound
		default:
			return err
		}
	}

	// 仓储替身不支持 guarded 能力时的回退（仅测试路径）。
	// 真实仓储始终走上面的分支；此处复用上面已读到的 current。
	if current.Role != expectedRole {
		return ErrMembershipChanged
	}
	return s.UpdateRole(ctx, userID, tenantID, newRole)
}

// ValidateRoleChangeTarget 校验改角色的目标保护（AC-5/AC-6）：非系统
// 管理员不能修改系统管理员、跨空间超管、或在别处持有 owner 的账号。
//
// handler 在调用 UpdateRole 前通过 interfaces.RoleChangeTargetValidator
// 窄接口调用；UpdateRole 在"提升为 owner"时也会复用同一套判定，覆盖
// transfer-owner 内部的提升。查询失败一律失败关闭。
func (s *tenantMemberService) ValidateRoleChangeTarget(
	ctx context.Context,
	tenantID uint64,
	targetUserID string,
) error {
	if types.IsSystemAdminFromContext(ctx) {
		return nil
	}
	if s.userRepo != nil {
		target, err := s.userRepo.GetUserByID(ctx, targetUserID)
		if err != nil {
			if errors.Is(err, apprepo.ErrUserNotFound) {
				return ErrMembershipNotFound
			}
			return err
		}
		if target == nil {
			return ErrMembershipNotFound
		}
		if target.IsSystemAdmin || target.CanAccessAllTenants {
			return ErrTargetPrivileged
		}
	}
	members, err := s.repo.ListByUser(ctx, targetUserID)
	if err != nil {
		return err
	}
	for _, member := range members {
		if member.Role == types.TenantRoleOwner &&
			member.Status == types.TenantMemberStatusActive &&
			member.TenantID != tenantID {
			return ErrTargetOwnsWorkspace
		}
	}
	return nil
}

// guardOwnerPromotionTarget 在提升为 owner 时应用同一套目标保护。
func (s *tenantMemberService) guardOwnerPromotionTarget(
	ctx context.Context,
	userID string,
	tenantID uint64,
	newRole types.TenantRole,
) error {
	if newRole != types.TenantRoleOwner {
		return nil
	}
	return s.ValidateRoleChangeTarget(ctx, tenantID, userID)
}

// compile-time 断言：真实服务实现 handler 依赖的可选窄接口。
var _ interfaces.RoleChangeTargetValidator = (*tenantMemberService)(nil)

// emitRoleChangeAudit packs the old/new role into Details so the
// audit-log UI can render "promoted Alice from contributor to admin"
// without a separate column per role transition.
func (s *tenantMemberService) emitRoleChangeAudit(
	ctx context.Context,
	tenantID uint64,
	targetUserID string,
	oldRole, newRole types.TenantRole,
) {
	details, _ := json.Marshal(map[string]string{
		"old_role": string(oldRole),
		"new_role": string(newRole),
	})
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberRoleChanged,
		TargetType:   "tenant_member",
		TargetUserID: targetUserID,
		Outcome:      types.AuditOutcomeSuccess,
		Details:      types.JSON(details),
	})
}

// guardedMemberRemover 是按 expectedRole 做 CAS 软删的可选仓储能力。
// 单独定义窄接口，让只实现 TenantMemberRepository 的既有测试替身继续可
// 编译；真实仓储实现它，生产路径因此总走 CAS。
type guardedMemberRemover interface {
	SoftDeleteWithRole(
		ctx context.Context,
		userID string,
		tenantID uint64,
		expectedRole types.TenantRole,
	) error
}

// RemoveMember enforces the "cannot remove the last Owner" invariant
// before soft-deleting the membership. For Owner removals it routes
// through the repo's transactional helper so the count + delete commit
// atomically (no TOCTOU between checking owner count and deleting).
//
// The audit row distinguishes "voluntary leave" (caller == target,
// driven by POST /leave) from "kicked" (caller != target, driven by
// DELETE /tenants/:id/members/:user_id). Both go through this same
// service method but the recorded action differs so an audit reader
// can tell the two apart.
//
// Self-leave is idempotent: when the membership row is already gone
// (concurrent removal) it succeeds instead of returning NotFound. The
// role-CAS used by the admin DELETE path is retried against a fresh
// row for self-leave, because leave has no target-protection need.
//
// After a successful soft-delete, best-effort cleanup clears any
// dangling users.tenant_id / LastActiveTenantID that still points at
// the removed workspace and revokes outstanding auth tokens. Without
// this, a tenantless→invited→removed user keeps a stale home pointer
// and the login path synthesises the removed workspace back into the
// space switcher (see issue #2586). Cleanup failures are logged but
// never fail the removal itself: the membership row is already gone
// and the login-path membership checks act as a second line of defence.
func (s *tenantMemberService) RemoveMember(ctx context.Context, userID string, tenantID uint64) error {
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return err
	}
	actorID, _ := types.UserIDFromContext(ctx)
	// 自助离开（POST /leave）等价于 caller == target。它没有目标保护需求，
	// 而且必须幂等：成员行已被并发移除时视为「已经离开」，不返回 404/500。
	selfLeave := actorID != "" && actorID == userID
	if current == nil {
		if selfLeave {
			return nil
		}
		return ErrMembershipNotFound
	}
	// T06 目标保护先于最后 owner 原子保护：普通管理员不能移除 owner
	// 或同级管理员（403，而不是 ErrLastOwner 的 409）。自己移除自己
	// 是 LEAVE 路径（POST /leave），保持既有行为，不套用调用者角色保护。
	if !selfLeave {
		if err := memberTargetProtection(ctx, userID, current.Role, false); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		if current.Role == types.TenantRoleOwner {
			err := s.repo.RemoveOwnerAtomically(ctx, userID, tenantID)
			switch {
			case errors.Is(err, apprepo.ErrLastOwner):
				return ErrLastOwner
			case errors.Is(err, gorm.ErrRecordNotFound) && selfLeave:
				// 自助离开期间行被并发移除：幂等成功。
				return nil
			case err != nil:
				return err
			}
			break
		}
		err := s.deleteMembershipRow(ctx, userID, tenantID, current.Role)
		if err == nil {
			break
		}
		if !errors.Is(err, apprepo.ErrRoleChanged) {
			return err
		}
		// 管理用移除保留 CAS 语义：角色被并发变化时返回 409。
		if !selfLeave || attempt >= selfLeaveRetryLimit {
			return ErrMembershipChanged
		}
		// 自助离开没有目标保护需求：角色被并发调整后按最新行重试。
		// 行已消失即幂等成功；被提升为 owner 则回到最后 owner 保护。
		current, err = s.repo.Get(ctx, userID, tenantID)
		if err != nil {
			return err
		}
		if current == nil {
			return nil
		}
	}
	s.emitRemovalAudit(ctx, tenantID, userID)
	s.cleanupRemovedMemberState(ctx, userID, tenantID)
	return nil
}

// selfLeaveRetryLimit 限制自助离开在角色并发变化时的重试次数；正常情况
// 一次即可成功，多次失败只可能是极端持续竞争，交给 409 让客户端重试。
const selfLeaveRetryLimit = 3

// deleteMembershipRow 走 CAS 软删（真实仓储），仓储替身不支持 CAS 时
// 回退旧的删除路径（仅测试）。
func (s *tenantMemberService) deleteMembershipRow(
	ctx context.Context,
	userID string,
	tenantID uint64,
	expectedRole types.TenantRole,
) error {
	if remover, ok := s.repo.(guardedMemberRemover); ok {
		return remover.SoftDeleteWithRole(ctx, userID, tenantID, expectedRole)
	}
	return s.repo.SoftDelete(ctx, userID, tenantID)
}

// userColumnUpdater 是「按列更新用户行」的窄接口，由真实 user repository
// 实现。cleanupRemovedMemberState 用它只写 tenant_id / preferences 列，不整行
// Save——整行 Save 会把读到的旧用户快照（含 password_hash）写回，覆盖并发
// 完成的密码重置（F2 安全热修）。测试替身未实现时回退旧的整行更新路径，
// 保持既有行为。
type userColumnUpdater interface {
	UpdateUserColumns(ctx context.Context, userID string, updates map[string]any) error
}

// cleanupRemovedMemberState drops stale home/preference pointers that
// reference the removed tenant and revokes the user's sessions so any
// JWT still scoped to that tenant cannot keep serving 403-only UI.
// All steps are best-effort and nil-safe for partial DI graphs in tests.
//
// F2 安全热修：指针清理只 UPDATE 需要改的列（tenant_id / preferences /
// updated_at），不再 Save 完整 User 行——移除流程读到的用户快照可能早于
// 一次并发密码重置，整行写回会把旧 password_hash 复活。
func (s *tenantMemberService) cleanupRemovedMemberState(ctx context.Context, userID string, tenantID uint64) {
	if s.userRepo != nil {
		user, err := s.userRepo.GetUserByID(ctx, userID)
		if err != nil {
			logger.Warnf(ctx,
				"RemoveMember cleanup: failed to load user %s after removing tenant %d: %v",
				userID, tenantID, err)
		} else if user != nil {
			updates := map[string]any{}
			if user.TenantID == tenantID {
				// tenant_id 是可空列：写 NULL（写 0 会违反 PostgreSQL 的
				// tenant 外键，与 UpdateUser 的空值口径一致）。
				updates["tenant_id"] = nil
				user.TenantID = 0
			}
			if user.Preferences.LastActiveTenantID != nil && *user.Preferences.LastActiveTenantID == tenantID {
				user.Preferences.LastActiveTenantID = nil
				// UserPreferences 实现 driver.Valuer，GORM 自动序列化 jsonb 列。
				updates["preferences"] = user.Preferences
			}
			if len(updates) > 0 {
				now := time.Now()
				updates["updated_at"] = now
				writeErr := func() error {
					if colUpdater, ok := s.userRepo.(userColumnUpdater); ok {
						return colUpdater.UpdateUserColumns(ctx, user.ID, updates)
					}
					// 兼容路径（测试替身）：沿用整行更新。
					user.UpdatedAt = now
					return s.userRepo.UpdateUser(ctx, user)
				}()
				if writeErr != nil {
					logger.Warnf(ctx,
						"RemoveMember cleanup: failed to clear stale tenant pointers for user %s tenant %d: %v",
						userID, tenantID, writeErr)
				}
			}
		}
	}

	if s.tokenRepo == nil {
		return
	}
	if err := s.tokenRepo.RevokeTokensByUserID(ctx, userID); err != nil {
		logger.Warnf(ctx,
			"RemoveMember cleanup: failed to revoke tokens for user %s after removing tenant %d: %v",
			userID, tenantID, err)
	}
}

// emitRemovalAudit picks AuditActionMemberLeft when the caller is
// removing themselves, AuditActionMemberRemoved otherwise. Caller
// detection uses the user-id from the request context — the same
// source the LeaveTenant handler uses to derive its `userID` arg.
func (s *tenantMemberService) emitRemovalAudit(
	ctx context.Context,
	tenantID uint64,
	targetUserID string,
) {
	action := types.AuditActionMemberRemoved
	if actor := auditActor(ctx); actor != "" && actor == targetUserID {
		action = types.AuditActionMemberLeft
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       action,
		TargetType:   "tenant_member",
		TargetUserID: targetUserID,
		Outcome:      types.AuditOutcomeSuccess,
	})
}

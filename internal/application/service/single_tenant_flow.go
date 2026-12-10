package service

// 单租户外壳的注册/登录落地逻辑（T08）。
//
// 外壳开关只由注入的 interfaces.SingleTenantService 读取；ACL 不在这里，
// 也不读这个开关（D41）。未接线（nil）时保持上游多空间语义，生产容器
// 一定会注入（provideUserService 内断言，漏接即启动失败）。

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// defaultSpaceJoiner 是会员服务「不删旧空间、直接补一条默认空间成员」的
// 可选能力，仅单租户外壳登录自动加入默认空间时使用。
//
// 为什么不走 AddMember：AddMember 带 T04 一号一空间守卫，会让仍属于其他
// 空间的账号无法加入 10024。用户 2026-11-30 裁决要求保留旧成员关系，
// 由 P4 删除旧空间时统一处理（D15/D23）。
type defaultSpaceJoiner interface {
	JoinDefaultSpace(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
	) (*types.TenantMember, error)
}

// singleTenantEnabled 表示外壳行为是否生效。未接线时按未开启处理，保持
// 上游多空间行为；能力投影的 D47 默认 true 只在 handler 的只读包装里用。
func (s *userService) singleTenantEnabled() bool {
	return s.singleTenant != nil && s.singleTenant.IsEnabled()
}

// singleTenantDefault 返回默认空间与注册/自动加入角色。
func (s *userService) singleTenantDefault() (uint64, types.TenantRole, error) {
	if s.singleTenant == nil {
		return 0, "", errors.New("single tenant shell is not wired")
	}
	tenantID := s.singleTenant.DefaultTenantID()
	if tenantID == 0 {
		return 0, "", errors.New("single tenant default workspace is not configured")
	}
	// D52 只允许 viewer（Validate 已锁死）；这里直接返回最小权限。原先
	// 读取 DefaultRole() 再判断恒等于 viewer 的分支没有任何作用。
	return tenantID, types.TenantRoleViewer, nil
}

// singleTenantLoginTenantID 返回重新签发 token（登录/换发）应落到的空间。
//
// A18：只有默认空间存在未软删的 active 成员行时才返回默认空间；invited、
// suspended、无成员行、软删行一律返回 0，保持受限会话。这里只读库状态，
// 不补成员、不激活邀请——否则 tenant_id=0 的 refresh token 会被洗成默认
// 空间身份（尤其是 enable_rbac=false 时会 fail-open 成 Admin）。
func (s *userService) singleTenantLoginTenantID(
	ctx context.Context,
	user *types.User,
) uint64 {
	if user == nil {
		return 0
	}
	tenantID, _, err := s.singleTenantDefault()
	if err != nil {
		logger.Warnf(ctx,
			"single-tenant token issuance: default workspace unavailable for user %s: %v",
			user.ID, err)
		return 0
	}
	if s.memberService == nil {
		logger.Warnf(ctx,
			"single-tenant token issuance: membership service unavailable for user %s",
			user.ID)
		return 0
	}
	member, err := s.defaultSpaceMembership(ctx, user.ID, tenantID)
	if err != nil {
		logger.Warnf(ctx,
			"single-tenant token issuance: membership lookup failed for user %s workspace %d: %v",
			user.ID, tenantID, err)
		return 0
	}
	if member == nil || member.DeletedAt.Valid ||
		member.Status != types.TenantMemberStatusActive {
		return 0
	}
	// D56：refresh 与登录同判定，已有 active admin 行且空间无 owner 时提升。
	promoted, promoteErr := s.promoteDefaultSpaceSystemAdmin(ctx, user, member, tenantID)
	if promoteErr != nil {
		logger.Warnf(ctx,
			"single-tenant token issuance: owner promotion failed for user %s workspace %d: %v",
			user.ID, tenantID, promoteErr)
		return 0
	}
	if promoted == nil || promoted.DeletedAt.Valid ||
		promoted.Status != types.TenantMemberStatusActive {
		return 0
	}
	return tenantID
}

// singleTenantSession 把登录落到默认空间：补成员关系 → 用默认空间签发
// token → 返回默认空间与过滤后的成员列表。
//
// 已有默认空间成员行但不是 active（suspended/invited）或已被软删时，
// 不签发默认空间身份：返回空 tenant + tenant_id=0 的受限会话，成员列表
// 为空。这样被移除/未接受邀请的账号既不会拿到可用的 10024 JWT，也不会
// 把邀请行激活。
func (s *userService) singleTenantSession(
	ctx context.Context,
	user *types.User,
) (*types.Tenant, []types.Membership, string, string, error) {
	tenantID, role, err := s.singleTenantDefault()
	if err != nil {
		return nil, nil, "", "", err
	}
	member, pendingInvitation, err := s.ensureDefaultSpaceMembership(ctx, user, tenantID, role)
	if err != nil {
		return nil, nil, "", "", err
	}
	if pendingInvitation || (member != nil &&
		(member.DeletedAt.Valid || member.Status != types.TenantMemberStatusActive)) {
		status := "pending invitation"
		if member != nil {
			status = string(member.Status)
		}
		logger.Warnf(ctx,
			"single-tenant login: user %s has %s in workspace %d; issuing restricted session",
			user.ID, status, tenantID)
		accessToken, refreshToken, tokErr := s.generateTokensForTenant(ctx, user, 0)
		if tokErr != nil {
			return nil, nil, "", "", tokErr
		}
		return nil, []types.Membership{}, accessToken, refreshToken, nil
	}
	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, tenantID)
	if err != nil {
		return nil, nil, "", "", err
	}
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		return nil, nil, "", "", err
	}
	return tenant, s.buildMembershipsForUser(ctx, user, tenant), accessToken, refreshToken, nil
}

// defaultSpaceLoginGate 供云之家等非密码登录入口在开号/修复成员关系之前
// 判断默认空间状态（C4）：成员被暂停或软删时必须直接签受限会话，不能先
// 通过 AddMember 把成员复活/重建后再拿到默认空间完整访问。
type defaultSpaceLoginGate interface {
	defaultSpaceLoginRestricted(ctx context.Context, userID string) (bool, error)
}

// defaultSpaceLoginRestricted 返回该用户在默认空间是否应受限。
// 只有外壳开启且存在非 active（含软删）的默认空间成员行时为 true；
// 完全没有成员行（新员工）或 active 行返回 false，由调用方继续正常开号。
func (s *userService) defaultSpaceLoginRestricted(
	ctx context.Context,
	userID string,
) (bool, error) {
	if !s.singleTenantEnabled() || s.memberService == nil || strings.TrimSpace(userID) == "" {
		return false, nil
	}
	tenantID, _, err := s.singleTenantDefault()
	if err != nil {
		return false, err
	}
	member, err := s.defaultSpaceMembership(ctx, userID, tenantID)
	if err != nil {
		return false, err
	}
	if member == nil {
		return false, nil
	}
	return member.DeletedAt.Valid || member.Status != types.TenantMemberStatusActive, nil
}

// singleTenantSessionIssuer 是可选的单租户外壳会话能力，供云之家等
// 非密码登录入口复用同一套默认空间落点逻辑。未实现或外壳关闭时返回
// enabled=false，调用方保持原路径。
type singleTenantSessionIssuer interface {
	SingleTenantSession(
		ctx context.Context,
		user *types.User,
	) (
		tenant *types.Tenant,
		memberships []types.Membership,
		accessToken string,
		refreshToken string,
		enabled bool,
		err error,
	)
}

// SingleTenantSession 对外暴露外壳会话。开关关闭时 enabled=false 且
// 其余返回值为零值，调用方按上游多空间语义继续。
func (s *userService) SingleTenantSession(
	ctx context.Context,
	user *types.User,
) (*types.Tenant, []types.Membership, string, string, bool, error) {
	if !s.singleTenantEnabled() {
		return nil, nil, "", "", false, nil
	}
	tenant, memberships, accessToken, refreshToken, err := s.singleTenantSession(ctx, user)
	if err != nil {
		return nil, nil, "", "", true, err
	}
	return tenant, memberships, accessToken, refreshToken, true, nil
}

// ensureDefaultSpaceMembership 在登录时保证默认空间成员关系。
//
// 已有成员行（active/suspended/invited/deleted）一律原样返回、不复活，
// 由调用方决定是否签发默认空间身份。只有完全没有该行、且不存在待接受
// 邀请时才补一条成员关系；有 pending 邀请、或邀请查询失败时返回
// pendingInvitation = true，由调用方签发受限会话，让用户先接受邀请
// （A6/A11/B-M1）。
//
// 用户 2026-12-04 Q2 / 2026-12-10 D56：系统管理员在默认空间完全没有行时
// 自动加入 admin（不是 viewer），密码登录、OIDC、refresh 三处一致；普通
// 用户仍是 viewer。D56 在 Q2 之上再收紧 owner 唯一性：默认空间无 owner 时
// 首个登录的系统管理员成为 owner（已有 active admin 行则提升），已有 owner
// 时新加入的系统管理员仍是 admin；owner 唯一索引冲突只回退 admin。
func (s *userService) ensureDefaultSpaceMembership(
	ctx context.Context,
	user *types.User,
	tenantID uint64,
	role types.TenantRole,
) (*types.TenantMember, bool, error) {
	if user == nil {
		return nil, false, errors.New("user is required")
	}
	if s.memberService == nil {
		return nil, false, errors.New("membership service unavailable")
	}
	member, err := s.defaultSpaceMembership(ctx, user.ID, tenantID)
	if err != nil {
		return nil, false, err
	}
	if member != nil {
		// D56：已有 active admin 行且空间无 owner 时提升为 owner；其它状态
		// （viewer/invited/suspended/软删）原样返回，不复活、不强制改。
		promoted, promoteErr := s.promoteDefaultSpaceSystemAdmin(ctx, user, member, tenantID)
		if promoteErr != nil {
			return nil, false, promoteErr
		}
		return promoted, false, nil
	}
	// B-M1：查询失败不能按「无邀请」处理——那会让系统管理员被补成
	// admin，之后接受 viewer 邀请也降不回来。失败按「可能待接受」处理，
	// 保持受限会话，等查询恢复后再自动加入。
	pendingInvitation, err := s.hasPendingDefaultInvitation(ctx, user.ID, tenantID)
	if err != nil {
		return nil, true, nil
	}
	if pendingInvitation {
		return nil, true, nil
	}
	joined, err := s.joinDefaultSpaceForLogin(ctx, user, tenantID, role)
	return joined, false, err
}

// activeOwnerCounter 是会员服务「只数 active、未软删 owner」的可选窄接口。
// 真实服务实现它；测试替身只实现 ListByTenant 时回落到列表统计。
type activeOwnerCounter interface {
	CountActiveOwners(ctx context.Context, tenantID uint64) (int64, error)
}

// defaultSpaceHasActiveOwner 判断默认空间是否已有 active owner。
// D56 的「无 owner」只数 active、未软删 owner。计数不可用时记录告警并
// 按「已有 owner」处理：登录不阻断，但系统管理员保持 admin，绝不冒发
// 第二个 owner（fail-closed）。
func (s *userService) defaultSpaceHasActiveOwner(ctx context.Context, tenantID uint64) bool {
	if s.memberService == nil {
		return true
	}
	if counter, ok := s.memberService.(activeOwnerCounter); ok {
		count, err := counter.CountActiveOwners(ctx, tenantID)
		if err != nil {
			logger.Warnf(ctx,
				"single-tenant login: active owner count failed for workspace %d, fall back to admin: %v",
				tenantID, err)
			return true
		}
		return count > 0
	}
	members, err := s.memberService.ListByTenant(ctx, tenantID)
	if err != nil {
		logger.Warnf(ctx,
			"single-tenant login: owner list failed for workspace %d, fall back to admin: %v",
			tenantID, err)
		return true
	}
	for _, member := range members {
		if member == nil || member.DeletedAt.Valid {
			continue
		}
		if member.Role == types.TenantRoleOwner &&
			member.Status == types.TenantMemberStatusActive {
			return true
		}
	}
	return false
}

// promoteDefaultSpaceSystemAdmin 把系统管理员已有的 active admin 行提升为
// owner（D56）。仅当空间无 active owner 时尝试，用 UpdateRole 做条件更新；
// 派生 system 身份上下文，让目标保护放行且审计 actor 记为 system。
// owner 唯一索引冲突时重读成员行按实际角色（通常 admin）返回，不阻断登录；
// 其它错误上抛。
func (s *userService) promoteDefaultSpaceSystemAdmin(
	ctx context.Context,
	user *types.User,
	member *types.TenantMember,
	tenantID uint64,
) (*types.TenantMember, error) {
	if user == nil || member == nil || !user.IsSystemAdmin {
		return member, nil
	}
	if member.DeletedAt.Valid || member.Status != types.TenantMemberStatusActive ||
		member.Role != types.TenantRoleAdmin {
		return member, nil
	}
	if s.defaultSpaceHasActiveOwner(ctx, tenantID) {
		return member, nil
	}
	err := s.memberService.UpdateRole(
		singleTenantSystemContext(ctx), user.ID, tenantID, types.TenantRoleOwner)
	if err == nil {
		promoted := *member
		promoted.Role = types.TenantRoleOwner
		return &promoted, nil
	}
	if !isDuplicateMembership(err) {
		return nil, err
	}
	// 并发已有 owner：重读当前行，按实际角色（admin）返回。
	refreshed, readErr := s.defaultSpaceMembership(ctx, user.ID, tenantID)
	if readErr != nil {
		return nil, readErr
	}
	if refreshed != nil {
		return refreshed, nil
	}
	return member, nil
}

// singleTenantSystemContext 为系统发起的成员提升派生 system 身份上下文：
// SystemAdminContextKey 让目标保护放行，UserIDContextKey="system" 让
// emitRoleChangeAudit 记为 system 操作者（D56 用例 13）。
func singleTenantSystemContext(ctx context.Context) context.Context {
	systemCtx := context.WithValue(ctx, types.SystemAdminContextKey, true)
	return context.WithValue(systemCtx, types.UserIDContextKey, "system")
}

// joinDefaultSpaceForLogin 在默认空间补一条成员关系（D56）：普通用户用
// 传入的默认角色（viewer）；系统管理员在无 owner 时写 owner，已有 owner
// 时写 admin。写 owner 撞唯一索引只回退 admin，其它错误上抛。
func (s *userService) joinDefaultSpaceForLogin(
	ctx context.Context,
	user *types.User,
	tenantID uint64,
	fallback types.TenantRole,
) (*types.TenantMember, error) {
	joiner, ok := s.memberService.(defaultSpaceJoiner)
	if !ok {
		return nil, errors.New("membership service cannot join the default workspace")
	}
	role := fallback
	if user.IsSystemAdmin {
		if s.defaultSpaceHasActiveOwner(ctx, tenantID) {
			role = types.TenantRoleAdmin
		} else {
			role = types.TenantRoleOwner
		}
	}
	joined, err := joiner.JoinDefaultSpace(ctx, user.ID, tenantID, role)
	if err == nil || role != types.TenantRoleOwner || !isDuplicateMembership(err) {
		return joined, err
	}
	return joiner.JoinDefaultSpace(ctx, user.ID, tenantID, types.TenantRoleAdmin)
}

// hasPendingDefaultInvitation 检查默认空间是否有待接受邀请。未接线邀请
// 仓储时按「无邀请」处理（保持既有自动加入）。查询失败时返回错误，由
// 调用方保持受限会话：绝不能把读失败当成「没有邀请」去补 admin（B-M1）。
func (s *userService) hasPendingDefaultInvitation(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (bool, error) {
	if s.invitationRepo == nil {
		return false, nil
	}
	inv, err := s.invitationRepo.GetPendingByPair(ctx, tenantID, userID)
	if err != nil {
		logger.Warnf(ctx,
			"single-tenant login: pending invitation lookup failed for user %s workspace %d: %v",
			userID, tenantID, err)
		return false, err
	}
	return inv != nil && !inv.IsExpired(time.Now()), nil
}

// defaultSpaceMembershipReader 是会员服务「含软删行」读取的可选窄接口。
type defaultSpaceMembershipReader interface {
	getMembershipIncludingDeleted(
		ctx context.Context,
		userID string,
		tenantID uint64,
	) (*types.TenantMember, error)
}

// defaultSpaceMembership 优先走含软删行的读取，测试替身没有该能力时
// 回落到普通 GetMembership（保持既有行为）。
func (s *userService) defaultSpaceMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.memberService.(defaultSpaceMembershipReader); ok {
		return reader.getMembershipIncludingDeleted(ctx, userID, tenantID)
	}
	return s.memberService.GetMembership(ctx, userID, tenantID)
}

// joinDefaultSpaceForRegistration 在注册时加入默认空间。注册路径已持有
// 用户级锁（锁内写入）或由 AddMember 自己加锁；新账号没有任何其他空间，
// 因此不需要绕过一号一空间守卫。
func (s *userService) joinDefaultSpaceForRegistration(
	ctx context.Context,
	user *types.User,
	writer singleSpaceMemberWriter,
	locked bool,
) error {
	tenantID, role, err := s.singleTenantDefault()
	if err != nil {
		return err
	}
	if s.memberService == nil {
		return errors.New("membership service unavailable")
	}
	if locked && writer != nil {
		_, err = writer.addMemberLocked(ctx, user.ID, tenantID, role, nil)
	} else {
		_, err = s.memberService.AddMember(ctx, user.ID, tenantID, role, nil)
	}
	if err != nil {
		return err
	}
	user.TenantID = tenantID
	return nil
}

// singleTenantOnlyMemberships 只保留默认空间的成员关系（AC-4）。
func (s *userService) singleTenantOnlyMemberships(
	memberships []types.Membership,
	tenantID uint64,
) []types.Membership {
	out := make([]types.Membership, 0, len(memberships))
	for _, m := range memberships {
		if m.TenantID == tenantID {
			out = append(out, m)
		}
	}
	return out
}

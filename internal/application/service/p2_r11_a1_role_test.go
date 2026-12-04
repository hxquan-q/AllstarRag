package service

// P2 fix_round 11 红阶段（A1 写入结果契约）：角色已等于目标 / 并发管理员改角色。
//
// 复审判定 7 条 high 同根因：接受邀请的补偿依赖「推断的写入」，把「本请求没有
// 实际写库」误当成本请求写入。A1 设计 v4 要求写入方按操作返回 MembershipWrite
// Result（Changed/Before/After），补偿只在 Changed=true 且写后镜像仍匹配时执行。
//
// 本文件用公开 Accept 行为断言，不引用尚未存在的结果方法：
//   - A1-1 角色已等于目标：接受前快照 viewer，Accept 读取快照后、UpdateRole 前
//     另一位管理员独立把行改为 admin；邀请角色 admin，mark 失败。补偿必须
//     no-op，行保持 admin，不发 member_role_changed 审计，邀请 pending。
//   - A1-2 并发管理员改角色：写前镜像不匹配（快照 viewer，实际已 admin）时
//     不得覆盖、不得补偿回退。
//
// 当前实现会把并发生效的 admin 回退到 viewer（预期红）。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// p2r11ActivateHook / p2r11ReviveHook 把较长的函数类型拆成具名类型，
// 避免结构体字段行超过 120 列（lint lll）。
type p2r11ActivateHook func(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error)

type p2r11ReviveHook func(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error)

// p2r11MemberService 包住真实会员服务，用于在 Accept 流程的精确时点注入
// 「另一位管理员」的并发写入。未设置的钩子一律转发真实服务。
type p2r11MemberService struct {
	interfaces.TenantMemberService
	real                interfaces.TenantMemberService
	getMembershipHook   func(call int, ctx context.Context, userID string, tenantID uint64) (*types.TenantMember, error)
	updateRoleHook      func(ctx context.Context, userID string, tenantID uint64, role types.TenantRole) error
	activateInvitedHook p2r11ActivateHook
	reviveHook          p2r11ReviveHook
	getCalls            int
}

func (s *p2r11MemberService) GetMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	s.getCalls++
	if s.getMembershipHook != nil {
		return s.getMembershipHook(s.getCalls, ctx, userID, tenantID)
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2r11MemberService) AddMember(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	return s.real.AddMember(ctx, userID, tenantID, role, invitedBy)
}

func (s *p2r11MemberService) UpdateRole(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) error {
	if s.updateRoleHook != nil {
		return s.updateRoleHook(ctx, userID, tenantID, role)
	}
	return s.real.UpdateRole(ctx, userID, tenantID, role)
}

// p2r11ConcurrentAlreadyApplied 区分钩子返回的「并发已达成」与「写库前真实
// 失败」：前者要继续走真实结果方法，由 Changed=false 判定 no-op；后者必须
// 原样返回，不能把未发生的写入补上。
func p2r11ConcurrentAlreadyApplied(err error) bool {
	return errors.Is(err, ErrMembershipAlreadyExists) || errors.Is(err, gorm.ErrRecordNotFound)
}

// UpdateRoleWithResult 在真实结果方法内同样触发 updateRoleHook：钩子只负责
// 制造并发写入的副作用，本请求是否真的写库仍由真实结果的 Changed 判定。
func (s *p2r11MemberService) UpdateRoleWithResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) (types.MembershipWriteResult, error) {
	if s.updateRoleHook != nil {
		if err := s.updateRoleHook(ctx, userID, tenantID, role); err != nil &&
			!p2r11ConcurrentAlreadyApplied(err) {
			return types.MembershipWriteResult{}, err
		}
	}
	updater, ok := s.real.(membershipRoleUpdaterWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot update role with result")
	}
	return updater.UpdateRoleWithResult(ctx, userID, tenantID, role)
}

func (s *p2r11MemberService) activateInvited(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	if s.activateInvitedHook != nil {
		return s.activateInvitedHook(ctx, userID, tenantID, role, invitedBy)
	}
	activator, ok := s.real.(invitedMemberActivator)
	if !ok {
		return nil, errors.New("real member service cannot activate invited membership")
	}
	return activator.activateInvited(ctx, userID, tenantID, role, invitedBy)
}

// activateInvitedWithResult 在真实结果方法内触发 activateInvitedHook；钩子
// 的「并发已达成」错误继续由真实结果的 Changed=false 表达（A1-4）。
func (s *p2r11MemberService) activateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	if s.activateInvitedHook != nil {
		if _, err := s.activateInvitedHook(ctx, userID, tenantID, role, invitedBy); err != nil &&
			!p2r11ConcurrentAlreadyApplied(err) {
			return types.MembershipWriteResult{}, err
		}
	}
	activator, ok := s.real.(invitedMemberActivatorWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot activate invited membership with result")
	}
	return activator.activateInvitedWithResult(ctx, memberID, userID, tenantID, role, invitedBy)
}

func (s *p2r11MemberService) reviveInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	if s.reviveHook != nil {
		return s.reviveHook(ctx, previous, role, invitedBy)
	}
	reviver, ok := s.real.(invitationMembershipReviver)
	if !ok {
		return nil, errors.New("real member service cannot revive invitation membership")
	}
	return reviver.reviveInvitationMembership(ctx, previous, role, invitedBy)
}

// reviveInvitationMembershipWithResult 在真实结果方法内触发 reviveHook；
// 并发已复活（旧路径返回 gorm.ErrRecordNotFound）必须继续由真实结果判定
// Changed=false（A1-5b），不能当作写库前失败跳过。
func (s *p2r11MemberService) reviveInvitationMembershipWithResult(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	if s.reviveHook != nil {
		if _, err := s.reviveHook(ctx, previous, role, invitedBy); err != nil &&
			!p2r11ConcurrentAlreadyApplied(err) {
			return types.MembershipWriteResult{Before: previous}, err
		}
	}
	reviver, ok := s.real.(invitationMembershipReviverWithResult)
	if !ok {
		return types.MembershipWriteResult{Before: previous},
			errors.New("real member service cannot revive invitation membership with result")
	}
	return reviver.reviveInvitationMembershipWithResult(ctx, previous, role, invitedBy)
}

func (s *p2r11MemberService) getMembershipIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.real.(archivedMembershipServiceReader); ok {
		return reader.getMembershipIncludingDeleted(ctx, userID, tenantID)
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2r11MemberService) compensateInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
) error {
	compensator, ok := s.real.(invitationMembershipCompensator)
	if !ok {
		return errors.New("real member service cannot compensate invitation membership")
	}
	return compensator.compensateInvitationMembership(ctx, userID, tenantID, previous)
}

// compensateInvitationMembershipForWrite 转发真实服务的条件补偿（A1 主路径）。
func (s *p2r11MemberService) compensateInvitationMembershipForWrite(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	compensator, ok := s.real.(invitationMembershipScopedCompensator)
	if !ok {
		return errors.New("real member service cannot compensate confirmed invitation write")
	}
	return compensator.compensateInvitationMembershipForWrite(
		ctx, userID, tenantID, previous, written)
}

// 编译期确认包装类型满足生产可选窄接口，避免 ② 调整接口后测试静默跳过。
var (
	_ invitedMemberActivator                = (*p2r11MemberService)(nil)
	_ invitationMembershipReviver           = (*p2r11MemberService)(nil)
	_ archivedMembershipServiceReader       = (*p2r11MemberService)(nil)
	_ invitationMembershipCompensator       = (*p2r11MemberService)(nil)
	_ membershipRoleUpdaterWithResult       = (*p2r11MemberService)(nil)
	_ invitedMemberActivatorWithResult      = (*p2r11MemberService)(nil)
	_ invitationMembershipReviverWithResult = (*p2r11MemberService)(nil)
	_ invitationMembershipScopedCompensator = (*p2r11MemberService)(nil)
)

// A1-1（预期红）：接受前快照 viewer；Accept 读取快照后、UpdateRole 前，另一位
// 管理员独立把行改为 admin。本请求的 UpdateRole 实际未写库，mark 失败后的补偿
// 必须 no-op，保留并发管理员授予的 admin。
func TestP2R11A1RoleAlreadyTargetKeepsConcurrentAdmin(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-1"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.getMembershipHook = func(
		call int, ctx context.Context, uid string, tenantID uint64,
	) (*types.TenantMember, error) {
		row, err := env.members.GetMembership(ctx, uid, tenantID)
		if err != nil {
			return nil, err
		}
		// 第 3 次读取是 applyToExistingMembershipForUser 的写前快照：返回
		// viewer 后立即让另一位管理员独立把角色改为 admin，再进入 UpdateRole。
		if call == 3 {
			require.NoError(t, env.db.Model(&types.TenantMember{}).
				Where("id = ?", seeded.ID).
				Update("role", string(types.TenantRoleAdmin)).Error)
		}
		return row, nil
	}

	audit := &capturingAuditLogService{}
	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := p2r10AuditInviteService(t, repo, wrapped, audit)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"本请求 UpdateRole 未写库，补偿不得把并发管理员授予的 admin 回退到 viewer，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.False(t, row.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")

	for _, entry := range audit.entries {
		require.NotEqual(t, types.AuditActionMemberRoleChanged, entry.Action,
			"角色未由本请求改变时不得写 member_role_changed 审计，实际审计=%+v", entry)
	}
}

// A1-2（预期红）：写前镜像不匹配——快照 viewer，进入 UpdateRole 前实际已被
// 另一位管理员改为 admin。本请求不得覆盖并发写入，也不得在 mark 失败后补偿回退。
func TestP2R11A1ConcurrentAdminChangeNotOverwritten(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-2"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.updateRoleHook = func(
		ctx context.Context, uid string, tenantID uint64, role types.TenantRole,
	) error {
		// 写前镜像已过期：另一位管理员先一步把角色改为 admin（独立写入）。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("role", string(types.TenantRoleAdmin)).Error)
		return env.members.UpdateRole(ctx, uid, tenantID, role)
	}

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, wrapped)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"写前镜像不匹配时不得覆盖并发写入，也不得补偿回退，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.False(t, row.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

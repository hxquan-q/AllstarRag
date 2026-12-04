package service

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：H3。
//
// 合并报告 H3（Codex P2-R8C-6B17）：实名邀请恢复旧成员时「先写 active，
// 回读失败后在补偿前返回」，邀请仍 pending 但权限已经生效。
//
// 本轮锁定「回读失败走快照补偿」这一修法（队长指定的优先修法）：
//   - H3-1 ReviveInvitationMembership 写成功、回读失败 → 恢复软删快照；
//   - H3-2 UpdateRole 写成功、回读失败 → 恢复角色/状态快照。
// 两条都必须保持邀请 pending、可重试，不得留下「权限已生效但邀请未接受」。
// 若实现方改选「写成功直接返回结果、不依赖回读」，本文件断言需同步改写，
// 已在 05-tests.md 记录锁定的契约。

import (
	"context"
	"errors"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2ExtReviveRepo 与 p2ExtRestoreRepo 对应生产仓储的可选窄接口。
type p2ExtReviveRepo interface {
	ReviveInvitationMembership(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (*types.TenantMember, error)
}

type p2ExtRestoreRepo interface {
	RestoreInvitationMembership(ctx context.Context, previous *types.TenantMember) error
}

type p2ExtArchivedRepo interface {
	GetIncludingDeleted(
		ctx context.Context,
		userID string,
		tenantID uint64,
	) (*types.TenantMember, error)
}

// p2ExtReviveWithResultRepo / p2ExtConditionalRestoreRepo / p2ExtConditionalPurger
// 对应 R11 A1 新增的生产可选窄接口；替身必须转发，才能让接受路径走真实结果
// 语义与条件补偿（PITFALLS D-7），而不是因为替身缺能力退回旧路径。
type p2ExtReviveWithResultRepo interface {
	ReviveInvitationMembershipWithResult(
		ctx context.Context,
		previous *types.TenantMember,
		role types.TenantRole,
		invitedBy *string,
	) (types.MembershipWriteResult, error)
}

type p2ExtConditionalRestoreRepo interface {
	RestoreInvitationMembershipIfUnchanged(
		ctx context.Context,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

type p2ExtConditionalPurgeRepo interface {
	PurgeInvitationMembershipIfUnchanged(
		ctx context.Context,
		userID string,
		tenantID uint64,
		written *types.TenantMember,
	) error
}

// p2ExtReadbackFailRepo 包住真实仓储：Revive 真实写入（含真实回读）后，
// 对前 N 次调用返回「回读失败」，模拟「写已提交、随后回读报错」。
// 补偿所需的 Restore / GetIncludingDeleted 转发真实仓储。
type p2ExtReadbackFailRepo struct {
	interfaces.TenantMemberRepository
	revive             p2ExtReviveRepo
	reviveWithResult   p2ExtReviveWithResultRepo
	restore            p2ExtRestoreRepo
	conditionalRestore p2ExtConditionalRestoreRepo
	conditionalPurge   p2ExtConditionalPurgeRepo
	archived           p2ExtArchivedRepo
	failRemaining      int
}

func (r *p2ExtReadbackFailRepo) ReviveInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	member, err := r.revive.ReviveInvitationMembership(ctx, previous, role, invitedBy)
	if err != nil {
		return nil, err
	}
	if r.failRemaining > 0 {
		r.failRemaining--
		// 写入已经成功（真实仓储已完成 update），这里只伪造回读失败。
		return nil, errors.New("revive invitation membership read-back failed (injected)")
	}
	return member, nil
}

func (r *p2ExtReadbackFailRepo) RestoreInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembership(ctx, previous)
}

// ReviveInvitationMembershipWithResult 转发真实仓储的结果化复活；写入已提交
// 后注入一次性回读错误，但仍返回 Changed=true 与 After（终态镜像），让
// 生产补偿按写后状态条件恢复。
func (r *p2ExtReadbackFailRepo) ReviveInvitationMembershipWithResult(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result, err := r.reviveWithResult.ReviveInvitationMembershipWithResult(
		ctx, previous, role, invitedBy)
	if err != nil {
		return result, err
	}
	if r.failRemaining > 0 {
		r.failRemaining--
		// 写入已经成功（真实仓储已完成 update），这里只伪造回读失败。
		return result, errors.New("revive invitation membership read-back failed (injected)")
	}
	return result, nil
}

func (r *p2ExtReadbackFailRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	return r.conditionalRestore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2ExtReadbackFailRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context,
	userID string,
	tenantID uint64,
	written *types.TenantMember,
) error {
	return r.conditionalPurge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

func (r *p2ExtReadbackFailRepo) GetIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	return r.archived.GetIncludingDeleted(ctx, userID, tenantID)
}

// H3-1（预期红）：接受前是软删行，复活写入成功、回读失败时必须按快照
// 恢复软删状态；邀请保持 pending，重试可成功。
func TestP2ExtH3ReviveReadbackFailureCompensates(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-ext-h3-1"
	env.seedUser(t, userID)

	originalJoinedAt := time.Now().Add(-96 * time.Hour).UTC().Truncate(time.Second)
	originalInviter := "p2-ext-h3-1-inviter"
	old := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		originalJoinedAt, &originalInviter)
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("id = ?", old.ID).
		Update("deleted_at", time.Now().Add(-time.Hour)).Error)
	oldID := old.ID
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	revive, ok := realRepo.(p2ExtReviveRepo)
	require.True(t, ok, "真实仓储必须实现 ReviveInvitationMembership")
	restore, ok := realRepo.(p2ExtRestoreRepo)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembership")
	archived, ok := realRepo.(p2ExtArchivedRepo)
	require.True(t, ok, "真实仓储必须能读取含软删行")
	reviveWithResult, ok := realRepo.(p2ExtReviveWithResultRepo)
	require.True(t, ok, "真实仓储必须实现 ReviveInvitationMembershipWithResult")
	conditionalRestore, ok := realRepo.(p2ExtConditionalRestoreRepo)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembershipIfUnchanged")
	conditionalPurge, ok := realRepo.(p2ExtConditionalPurgeRepo)
	require.True(t, ok, "真实仓储必须实现 PurgeInvitationMembershipIfUnchanged")

	wrapped := &p2ExtReadbackFailRepo{
		TenantMemberRepository: realRepo,
		revive:                 revive,
		reviveWithResult:       reviveWithResult,
		restore:                restore,
		conditionalRestore:     conditionalRestore,
		conditionalPurge:       conditionalPurge,
		archived:               archived,
		failRemaining:          1,
	}
	members := NewTenantMemberService(
		wrapped, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "回读失败时接受必须报错，不能把未确认的结果当成功")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "补偿不得删除/新建成员行")
	row := rows[0]
	require.Equal(t, oldID, row.ID, "补偿必须写回同一行 ID，不得删旧建新")
	require.True(t, row.DeletedAt.Valid,
		"复活后回读失败必须把 deleted_at 按接受前快照写回，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status,
		"状态必须回到接受前快照")
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"角色必须回到接受前快照 viewer，不得留下邀请角色 admin")
	require.WithinDuration(t, originalJoinedAt, row.JoinedAt, time.Second,
		"joined_at 必须回到接受前快照")
	require.NotNil(t, row.InvitedBy)
	require.Equal(t, originalInviter, *row.InvitedBy, "invited_by 必须回到接受前快照")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, oldID, member.ID, "重试必须复活同一行（保留旧 ID）")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.False(t, member.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// p2ExtReadbackFailMemberService 包住真实会员服务：只在第一次 UpdateRole
// 真实写入后，让随后的 GetMembership（回读）返回一次错误；后续调用（含
// 补偿后的重试）正常成功。补偿能力转发真实服务。
type p2ExtReadbackFailMemberService struct {
	interfaces.TenantMemberService
	real              interfaces.TenantMemberService
	injected          bool
	readbackRemaining int
}

func (s *p2ExtReadbackFailMemberService) UpdateRole(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) error {
	if err := s.real.UpdateRole(ctx, userID, tenantID, role); err != nil {
		return err
	}
	// 一次性注入：只有第一次成功写入后的回读失败；补偿后的重试正常成功。
	if !s.injected {
		s.injected = true
		s.readbackRemaining++
	}
	return nil
}

// UpdateRoleWithResult 转发真实服务的结果化改角色；首次成功写入后仍注入
// 一次性回读失败，保持与旧 UpdateRole 相同的夹具语义（断言不变）。
func (s *p2ExtReadbackFailMemberService) UpdateRoleWithResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) (types.MembershipWriteResult, error) {
	updater, ok := s.real.(membershipRoleUpdaterWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot update role with result")
	}
	result, err := updater.UpdateRoleWithResult(ctx, userID, tenantID, role)
	if err != nil {
		return result, err
	}
	// 一次性注入：只有第一次成功写入后的回读失败；补偿后的重试正常成功。
	if !s.injected {
		s.injected = true
		s.readbackRemaining++
	}
	return result, nil
}

func (s *p2ExtReadbackFailMemberService) GetMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if s.readbackRemaining > 0 {
		s.readbackRemaining--
		return nil, errors.New("membership read-back failed (injected)")
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2ExtReadbackFailMemberService) compensateInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
) error {
	compensator, ok := s.real.(interface {
		compensateInvitationMembership(
			context.Context, string, uint64, *types.TenantMember,
		) error
	})
	if !ok {
		return errors.New("real member service cannot compensate")
	}
	return compensator.compensateInvitationMembership(ctx, userID, tenantID, previous)
}

// compensateInvitationMembershipForWrite 转发真实服务的条件补偿（A1 主路径）：
// 只恢复仍等于写后镜像的行。
func (s *p2ExtReadbackFailMemberService) compensateInvitationMembershipForWrite(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	compensator, ok := s.real.(invitationMembershipScopedCompensator)
	if !ok {
		return errors.New("real member service cannot compensate confirmed write")
	}
	return compensator.compensateInvitationMembershipForWrite(
		ctx, userID, tenantID, previous, written)
}

// H3-2（预期红）：既有 active viewer 按邀请升级 admin，UpdateRole 写入
// 成功、回读失败时必须把角色/状态恢复到快照；邀请 pending，重试成功。
func TestP2ExtH3ExistingRoleReadbackFailureCompensates(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-ext-h3-2"
	env.seedUser(t, userID)

	originalJoinedAt := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	originalInviter := "p2-ext-h3-2-inviter"
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		originalJoinedAt, &originalInviter)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	members := &p2ExtReadbackFailMemberService{real: env.members}
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "回读失败时接受必须报错，不能把未确认的结果当成功")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"UpdateRole 写入后回读失败必须把角色恢复到接受前 viewer，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status,
		"状态必须恢复到接受前快照")
	require.False(t, row.DeletedAt.Valid, "既有 active 行不得因补偿被软删")
	require.WithinDuration(t, originalJoinedAt, row.JoinedAt, time.Second,
		"joined_at 必须恢复到接受前快照")
	require.NotNil(t, row.InvitedBy)
	require.Equal(t, originalInviter, *row.InvitedBy, "invited_by 必须恢复到接受前快照")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

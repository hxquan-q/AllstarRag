package service

// P2 fix_round 11 RED3（监管者 R11 最终复审「能力检查」）：
// 邀请路径的四项结果化能力（改角色/激活/解挂/复活）与补偿两项条件能力
// （条件清理/条件恢复）缺失时，都必须在写库前返回
// errMembershipWriteResultUnsupported；用缺能力的测试替身断言，不得回落旧
// 写入、不得跳过补偿后留下不可回滚的写入。
//
// 本文件只改测试，不碰实现。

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

// p2r11Red3OldActivateRepo 只有旧激活能力，没有 ActivateInvitedWithResult。
type p2r11Red3OldActivateRepo struct {
	interfaces.TenantMemberRepository
	activateCalls int
}

func (r *p2r11Red3OldActivateRepo) ActivateInvited(
	_ context.Context, userID string, tenantID uint64,
	role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	r.activateCalls++
	return &types.TenantMember{
		ID: 41, UserID: userID, TenantID: tenantID,
		Role: role, Status: types.TenantMemberStatusActive,
	}, nil
}

// Cap-1（预期红）：会员服务缺激活结果化能力时必须写前报 errUnsupported，
// 不得调用旧 ActivateInvited 并伪造 Changed=true。
func TestP2R11FCapabilityMissingActivationFailsBeforeWrite(t *testing.T) {
	repo := &p2r11Red3OldActivateRepo{}
	svc := &tenantMemberService{repo: repo}

	result, err := svc.activateInvitedWithResult(
		context.Background(), 0, "p2-r11-f-cap-act", r8DefaultTenant,
		types.TenantRoleAdmin, nil)
	require.Error(t, err, "缺少激活结果化能力时必须报错")
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"错误必须是 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.False(t, result.Changed, "缺失能力时不得伪造 Changed=true")
	require.Zero(t, repo.activateCalls, "不得回落旧 ActivateInvited")
}

// p2r11Red3OldReviveRepo 只有旧复活能力，没有结果化复活。
type p2r11Red3OldReviveRepo struct {
	interfaces.TenantMemberRepository
	reviveCalls int
}

func (r *p2r11Red3OldReviveRepo) ReviveInvitationMembership(
	_ context.Context, previous *types.TenantMember, _ types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	r.reviveCalls++
	return previous, nil
}

// Cap-2（守卫，预期绿）：复活结果化能力缺失时必须报 errUnsupported，
// 不得回落旧复活。当前实现已满足，作为同组守卫。
func TestP2R11FCapabilityMissingReviveFailsBeforeWrite(t *testing.T) {
	repo := &p2r11Red3OldReviveRepo{}
	svc := &tenantMemberService{repo: repo}
	previous := &types.TenantMember{
		ID: 42, UserID: "p2-r11-f-cap-rev", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
	}

	result, err := svc.reviveInvitationMembershipWithResult(
		context.Background(), previous, types.TenantRoleAdmin, nil)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺少复活结果化能力时必须返回 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.False(t, result.Changed)
	require.Zero(t, repo.reviveCalls, "不得回落旧复活方法")
}

// p2r11Red3NoPurgeRepo 包住真实仓储，但故意不暴露条件清理能力。
type p2r11Red3NoPurgeRepo struct {
	interfaces.TenantMemberRepository
	restore invitationMembershipConditionalRestorer
}

func (r *p2r11Red3NoPurgeRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

// Cap-3（预期红）：新建成员路径缺条件清理能力时，必须在写库前报
// errUnsupported，不得写入后再发现无法补偿。
func TestP2R11FCapabilityMissingPurgeFailsBeforeWrite(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-f-cap-purge"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	wrapped := &p2r11Red3NoPurgeRepo{
		TenantMemberRepository: realRepo,
		restore:                restorer,
	}
	members := NewTenantMemberService(
		wrapped, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺条件清理能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.Empty(t, env.allMemberRows(t, userID, r8DefaultTenant),
		"缺补偿能力时不得写入成员行")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// p2r11Red3NoRestoreRepo 包住真实仓储，结果化能力齐全，但故意不暴露
// 条件恢复能力。
type p2r11Red3NoRestoreRepo struct {
	interfaces.TenantMemberRepository
	updater membershipRoleConditionalUpdater
	purge   invitationMembershipConditionalPurger
}

func (r *p2r11Red3NoRestoreRepo) UpdateRoleWithResult(
	ctx context.Context, memberID uint64, userID string, tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	return r.updater.UpdateRoleWithResult(
		ctx, memberID, userID, tenantID, expectedRole, newRole)
}

func (r *p2r11Red3NoRestoreRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// Cap-4（预期红）：角色升级路径缺条件恢复能力时，必须在写库前报
// errUnsupported，不得先升级再在补偿阶段静默失败。
func TestP2R11FCapabilityMissingRestoreFailsBeforeWrite(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-f-cap-restore"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	updater, ok := realRepo.(membershipRoleConditionalUpdater)
	require.True(t, ok, "真实仓储必须实现 conditional UpdateRoleWithResult")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	wrapped := &p2r11Red3NoRestoreRepo{
		TenantMemberRepository: realRepo,
		updater:                updater,
		purge:                  purger,
	}
	members := NewTenantMemberService(
		wrapped, nil, apprepo.NewUserRepository(env.db), nil)
	markRepo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, markRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺条件恢复能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"缺补偿能力时不得先升级，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

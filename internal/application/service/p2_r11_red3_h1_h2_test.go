package service

// P2 fix_round 11 RED3（监管者 R11 最终复审 H1/H2）：结果化写入能力缺失必须
// 在写库前报 errMembershipWriteResultUnsupported，不得回落旧方法并伪造写入。
//
// H1：解挂路径（reactivateSuspendedRawWithResult）仍保留旧 ReactivateSuspended
// 回落，返回 Changed=true / Before=nil；接受流程会把它当作「本次新建」，
// mark 失败后按 previous=nil 物理清理原有的 suspended 行。
// H2：角色升级路径（accept_existing）仍保留旧 UpdateRole 回落，并伪造写后
// 镜像；缺失结果化能力时不得写入、不得伪造。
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

// p2r11Red3OldReactivateRepo 只有旧的解挂能力，没有 ReactivateSuspendedWithResult。
type p2r11Red3OldReactivateRepo struct {
	interfaces.TenantMemberRepository
	existing        *types.TenantMember
	reactivateCalls int
}

func (r *p2r11Red3OldReactivateRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	return r.existing, nil
}

func (r *p2r11Red3OldReactivateRepo) ReactivateSuspended(
	_ context.Context, _ string, _ uint64, _ types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	r.reactivateCalls++
	return &types.TenantMember{
		ID: r.existing.ID, UserID: r.existing.UserID, TenantID: r.existing.TenantID,
		Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive,
	}, nil
}

// H1-1（预期红）：解挂结果化能力缺失时必须写前报错，不得调用旧方法，
// 不得返回 Changed=true。
func TestP2R11FH1MissingResultReactivateFailsBeforeWrite(t *testing.T) {
	repo := &p2r11Red3OldReactivateRepo{
		existing: &types.TenantMember{
			ID: 11, UserID: "p2-r11-f-h1", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	result, err := svc.addMemberLockedWithWriteResult(
		context.Background(), "p2-r11-f-h1", r8DefaultTenant,
		types.TenantRoleAdmin, nil, false)
	require.Error(t, err, "缺少解挂结果化能力时必须报错")
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"错误必须是 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.False(t, result.Changed, "缺失能力时不得伪造 Changed=true")
	require.Nil(t, result.Before, "缺失能力时不得返回写前镜像")
	require.Zero(t, repo.reactivateCalls, "不得回落旧 ReactivateSuspended")
}

// p2r11Red3NoResultReactivateRepo 包住真实仓储，但故意不暴露解挂结果化能力；
// 旧解挂方法与补偿两项条件能力仍转发，保证接受流程能走到补偿点。
type p2r11Red3NoResultReactivateRepo struct {
	interfaces.TenantMemberRepository
	old     suspendedMemberReactivator
	purge   invitationMembershipConditionalPurger
	restore invitationMembershipConditionalRestorer
}

func (r *p2r11Red3NoResultReactivateRepo) ReactivateSuspended(
	ctx context.Context, userID string, tenantID uint64,
	role types.TenantRole, invitedBy *string,
) (*types.TenantMember, error) {
	return r.old.ReactivateSuspended(ctx, userID, tenantID, role, invitedBy)
}

func (r *p2r11Red3NoResultReactivateRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

func (r *p2r11Red3NoResultReactivateRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

// H1-2（预期红）：接受流程遇到既有 suspended 行、仓储缺解挂结果化能力时，
// 必须在写库前报 errMembershipWriteResultUnsupported；原有 suspended 行
// 必须保留，不能被当作「本次新建」在 mark 失败后物理清理。
func TestP2R11FH1AcceptMissingResultReactivateKeepsSuspendedRow(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-f-h1-accept"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusSuspended,
		time.Now().Add(-72*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	oldReactivator, ok := realRepo.(suspendedMemberReactivator)
	require.True(t, ok, "真实仓储必须实现旧解挂方法")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	wrapped := &p2r11Red3NoResultReactivateRepo{
		TenantMemberRepository: realRepo,
		old:                    oldReactivator,
		purge:                  purger,
		restore:                restorer,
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
		"缺解挂结果化能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "原有 suspended 行不得被清理")
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantMemberStatusSuspended, rows[0].Status,
		"行必须保持接受前的 suspended，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// p2r11Red3OldRoleUpdaterSvc 只有旧 UpdateRole 能力，没有 UpdateRoleWithResult。
type p2r11Red3OldRoleUpdaterSvc struct {
	interfaces.TenantMemberService
	updateRoleCalls int
}

func (s *p2r11Red3OldRoleUpdaterSvc) UpdateRole(
	_ context.Context, _ string, _ uint64, _ types.TenantRole,
) error {
	s.updateRoleCalls++
	return nil
}

// H2-1（预期红）：角色升级路径缺结果化能力时必须报 errUnsupported，
// 不得调用旧 UpdateRole，也不得伪造写后镜像。
func TestP2R11FH2MissingResultRoleUpgradeFailsBeforeWrite(t *testing.T) {
	memberSvc := &p2r11Red3OldRoleUpdaterSvc{}
	svc := &tenantInvitationService{memberSvc: memberSvc}
	inv := &types.TenantInvitation{
		ID: 1, TenantID: r8DefaultTenant, InviteeUserID: "p2-r11-f-h2",
		Role: types.TenantRoleAdmin,
	}
	existing := &types.TenantMember{
		ID: 21, UserID: "p2-r11-f-h2", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
	}

	written, previous, err := svc.upgradeExistingRoleForInvitation(
		context.Background(), inv, "p2-r11-f-h2", existing)
	require.Error(t, err, "缺少改角色结果化能力时必须报错")
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"错误必须是 errMembershipWriteResultUnsupported，实际 err=%v", err)
	require.Nil(t, written, "未确认写入时不得返回写后镜像")
	require.Nil(t, previous, "未确认写入时不得返回写前镜像")
	require.Zero(t, memberSvc.updateRoleCalls, "不得回落旧 UpdateRole")
}

// p2r11Red3NoResultRoleSvc 包住真实会员服务，但故意不暴露 UpdateRoleWithResult。
type p2r11Red3NoResultRoleSvc struct {
	interfaces.TenantMemberService
	real            interfaces.TenantMemberService
	updateRoleCalls int
}

func (s *p2r11Red3NoResultRoleSvc) UpdateRole(
	ctx context.Context, userID string, tenantID uint64, role types.TenantRole,
) error {
	s.updateRoleCalls++
	return s.real.UpdateRole(ctx, userID, tenantID, role)
}

// H2-2（预期红）：接受流程走到角色升级、会员服务缺结果化能力时，必须写前
// 报 errUnsupported，成员角色保持写前值，邀请保持 pending。
func TestP2R11FH2AcceptMissingResultRoleUpgradeKeepsRole(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-f-h2-accept"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	memberSvc := &p2r11Red3NoResultRoleSvc{
		TenantMemberService: env.members,
		real:                env.members,
	}
	svc := newD1D2InviteService(t, env.invRepo, memberSvc)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, errMembershipWriteResultUnsupported),
		"缺改角色结果化能力时必须写前报 errMembershipWriteResultUnsupported，实际 err=%v", err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"成员角色不得被旧 UpdateRole 升级，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

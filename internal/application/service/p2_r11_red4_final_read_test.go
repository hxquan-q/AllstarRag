package service

// P2 fix_round 11 RED4（监管者 R11 终审）：CAS 0 行重读为空与「消费邀请前
// 最后读」校验。
//
//   3. CAS 影响 0 行后重读为空，必须统一转 ErrMembershipChanged，邀请保持
//      pending（tenant_member_write_result_guard.go / :311）。
//   4. CAS 确认后、MarkStatusIfPending 前最后读显示 active 但角色低于邀请
//      角色时，不得消费邀请，保持 pending（accept_existing.go:124-131）。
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
	"gorm.io/gorm"
)

// p2r11R4CasZeroGoneRepo 模拟条件改角色影响 0 行、随后重读发现行已不存在：
// 第一次 Get 返回真实行；进入 UpdateRoleWithResult 后置 casZero，后续 Get 返回空。
type p2r11R4CasZeroGoneRepo struct {
	interfaces.TenantMemberRepository
	restore invitationMembershipConditionalRestorer
	purge   invitationMembershipConditionalPurger
	casZero bool
}

func (r *p2r11R4CasZeroGoneRepo) Get(
	ctx context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	if r.casZero {
		return nil, nil
	}
	return r.TenantMemberRepository.Get(ctx, userID, tenantID)
}

func (r *p2r11R4CasZeroGoneRepo) UpdateRoleWithResult(
	_ context.Context,
	_ uint64,
	_ string,
	_ uint64,
	_ types.TenantRole,
	_ types.TenantRole,
) (types.MembershipWriteResult, error) {
	r.casZero = true
	return types.MembershipWriteResult{}, nil
}

func (r *p2r11R4CasZeroGoneRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11R4CasZeroGoneRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// RED4-3b（预期红）：CAS 0 行后重读为空时，错误必须统一为 ErrMembershipChanged
// （当前返回 ErrMembershipNotFound），邀请保持 pending。
func TestP2R11R4CasZeroRowReReadEmptyIsMembershipChanged(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r4-cas-empty"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	repo := &p2r11R4CasZeroGoneRepo{
		TenantMemberRepository: realRepo,
		restore:                restorer,
		purge:                  purger,
	}
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, ErrMembershipChanged),
		"CAS 0 行重读为空必须统一转 ErrMembershipChanged，实际 err=%v", err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"冲突时邀请必须保持 pending")
}

// p2r11R4FinalReadDowngradeRepo 在条件改角色真正写库后注入「另一位管理员
// 降级」：复核 CAS 已成功，但消费邀请前的最后读会看到 active + 角色低于邀请。
type p2r11R4FinalReadDowngradeRepo struct {
	interfaces.TenantMemberRepository
	updater membershipRoleConditionalUpdater
	restore invitationMembershipConditionalRestorer
	purge   invitationMembershipConditionalPurger
	db      *gorm.DB
	inject  bool
}

func (r *p2r11R4FinalReadDowngradeRepo) UpdateRoleWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	result, err := r.updater.UpdateRoleWithResult(
		ctx, memberID, userID, tenantID, expectedRole, newRole)
	if err != nil {
		return result, err
	}
	if result.Changed && r.inject {
		r.inject = false
		if dbErr := r.db.Model(&types.TenantMember{}).
			Where("id = ?", memberID).
			Update("role", string(types.TenantRoleViewer)).Error; dbErr != nil {
			return result, dbErr
		}
	}
	return result, nil
}

func (r *p2r11R4FinalReadDowngradeRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11R4FinalReadDowngradeRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// RED4-4（预期红）：CAS 确认后、消费邀请前最后读显示 active 但角色低于邀请
// 角色，不得标记邀请 accepted；必须报 ErrMembershipChanged 并保持 pending。
func TestP2R11R4FinalReadBelowInviteRoleKeepsPending(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r4-final-read"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	updater, ok := realRepo.(membershipRoleConditionalUpdater)
	require.True(t, ok, "真实仓储必须实现条件改角色")
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	repo := &p2r11R4FinalReadDowngradeRepo{
		TenantMemberRepository: realRepo,
		updater:                updater,
		restore:                restorer,
		purge:                  purger,
		db:                     env.db,
		inject:                 true,
	}
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, errors.Is(err, ErrMembershipChanged),
		"最后读角色低于邀请级别时必须报 ErrMembershipChanged，实际 err=%v", err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"并发降级后的 viewer 必须保持，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"最后读不达标时不得消费邀请")
}

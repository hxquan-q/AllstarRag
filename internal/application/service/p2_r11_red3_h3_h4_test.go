package service

// P2 fix_round 11 RED3（监管者 R11 最终复审 H3/H4）：
//   - H3：角色升级的条件 UPDATE 影响 0 行时不得当作「角色已满足」直接成功；
//     必须重读确认「active 且角色已达邀请级别」，否则保持 pending、不升级。
//   - H4：激活路径必须把写入时刻被替换的原行（Before）传给补偿；否则激活前
//     另一位管理员对 invited 行的角色编辑会被接受流程的早快照覆盖。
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

// p2r11Red3CasConflictRepo 在条件改角色真正写库前模拟另一位管理员把角色
// 降级为 contributor，使 CAS 的 expectedRole 不再匹配、影响 0 行。
type p2r11Red3CasConflictRepo struct {
	interfaces.TenantMemberRepository
	updater  membershipRoleConditionalUpdater
	restore  invitationMembershipConditionalRestorer
	purge    invitationMembershipConditionalPurger
	db       *gorm.DB
	injected bool
}

func (r *p2r11Red3CasConflictRepo) UpdateRoleWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	if !r.injected {
		r.injected = true
		if err := r.db.Model(&types.TenantMember{}).
			Where("id = ?", memberID).
			Update("role", string(types.TenantRoleContributor)).Error; err != nil {
			return types.MembershipWriteResult{}, err
		}
	}
	return r.updater.UpdateRoleWithResult(
		ctx, memberID, userID, tenantID, expectedRole, newRole)
}

func (r *p2r11Red3CasConflictRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11Red3CasConflictRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// H3（预期红）：CAS 影响 0 行时不得当作角色已满足。并发降级后重读角色
// 仍低于邀请级别，接受必须报错、邀请保持 pending、成员角色不得被升级。
func TestP2R11FH3ZeroRowCasConflictKeepsInvitationPending(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-f-h3"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	updater, ok := realRepo.(membershipRoleConditionalUpdater)
	require.True(t, ok, "真实仓储必须实现 conditional UpdateRoleWithResult")
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	repo := &p2r11Red3CasConflictRepo{
		TenantMemberRepository: realRepo,
		updater:                updater,
		restore:                restorer,
		purge:                  purger,
		db:                     env.db,
	}
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, repo.injected, "夹具必须制造 CAS 0 行的并发降级")
	require.Error(t, err, "CAS 0 行且重读角色低于邀请级别时必须报错，不得静默成功")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleContributor, rows[0].Role,
		"本请求不得升级并发降级后的角色，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"冲突时邀请必须保持 pending")
}

// p2r11Red3ActivationBeforeRepo 在激活写入前模拟另一位管理员修改 invited
// 行角色；可选地制造「写入成功、回读失败」。
type p2r11Red3ActivationBeforeRepo struct {
	interfaces.TenantMemberRepository
	activator    invitedMemberActivatorWithResultRepo
	restore      invitationMembershipConditionalRestorer
	purge        invitationMembershipConditionalPurger
	db           *gorm.DB
	readbackFail bool
	injected     bool
}

func (r *p2r11Red3ActivationBeforeRepo) ActivateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	if !r.injected {
		r.injected = true
		if err := r.db.Model(&types.TenantMember{}).
			Where("id = ? AND status = ?", memberID, types.TenantMemberStatusInvited).
			Update("role", string(types.TenantRoleContributor)).Error; err != nil {
			return types.MembershipWriteResult{}, err
		}
	}
	result, err := r.activator.ActivateInvitedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
	if err != nil {
		return result, err
	}
	if r.readbackFail {
		r.readbackFail = false
		return result, errors.New("activation read-back failed (injected)")
	}
	return result, nil
}

func (r *p2r11Red3ActivationBeforeRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11Red3ActivationBeforeRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// p2r11Red3ActivationEnv 组装激活前镜像用例的真实 SQLite 环境与包装仓储。
func p2r11Red3ActivationEnv(
	t *testing.T, userID string, readbackFail bool,
) (*r8cE1Env, *p2r11Red3ActivationBeforeRepo, uint64, *types.TenantMember) {
	t.Helper()
	env := newR8cE1Env(t)
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	activator, ok := realRepo.(invitedMemberActivatorWithResultRepo)
	require.True(t, ok, "真实仓储必须实现 ActivateInvitedWithResult")
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	repo := &p2r11Red3ActivationBeforeRepo{
		TenantMemberRepository: realRepo,
		activator:              activator,
		restore:                restorer,
		purge:                  purger,
		db:                     env.db,
		readbackFail:           readbackFail,
	}
	return env, repo, invID, seeded
}

// H4-a（预期红）：激活写入前 invited 行被并发改为 contributor。激活成功、
// mark 失败后的补偿必须恢复到写入时刻被替换的原角色 contributor，而不是
// 接受流程更早读到的 viewer。
func TestP2R11FH4ActivationCompensationUsesWriteTimeBefore(t *testing.T) {
	const userID = "p2-r11-f-h4-a"
	env, repo, invID, seeded := p2r11Red3ActivationEnv(t, userID, false)
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	markRepo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, markRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, repo.injected, "夹具必须制造激活前的并发角色编辑")
	require.Error(t, err, "mark 失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleContributor, rows[0].Role,
		"补偿必须恢复激活时刻被替换的角色 contributor，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// H4-b（预期红）：激活写入成功、随后回读失败时，同样必须把写入时刻的
// Before 交给补偿，恢复 contributor。
func TestP2R11FH4ActivationReadbackFailureUsesWriteTimeBefore(t *testing.T) {
	const userID = "p2-r11-f-h4-b"
	env, repo, invID, seeded := p2r11Red3ActivationEnv(t, userID, true)
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	markRepo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, markRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.True(t, repo.injected, "夹具必须制造激活前的并发角色编辑")
	require.Error(t, err, "回读失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleContributor, rows[0].Role,
		"回读失败时补偿也必须恢复激活时刻被替换的角色 contributor，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

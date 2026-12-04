package service

// P2 fix_round 11 A1-12（Codex P2-R11-BEFORE-19D4）：锁定角色邀请补偿必须使用
// 「写入时刻的写前镜像」，而不是 accept flow 更早读取的快照。
//
// 时点关系：
//   - A1-9（p2_r11_a1_readback_after_test.go）：UPDATE 已提交、仓储回读之前，
//     另一位管理员独立改角色。锁的是「写后回读窗口」——补偿指纹不能被回读
//     到的并发状态污染。
//   - A1-12（本用例）：accept flow 早快照读取之后、UpdateRoleWithResult 真正
//     读库之前，另一位管理员独立降级。锁的是「写前快照窗口」——补偿必须恢复
//     result.Before（写入时刻的写前镜像），不能用更早的快照把管理员的独立
//     降级回退掉。
//
// 场景：成员初始 admin；邀请角色 admin。accept flow 读到 admin 早快照后，另一
// 位管理员独立把角色降级为 viewer；邀请写入前再读为 viewer，触发 viewer→admin
// 升级（result.Before=viewer）。邀请写入成功、mark 失败后，补偿必须恢复到
// viewer（写入时刻 Before），而不是早快照 admin。

import (
	"context"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// p2r11RoleConditionalRepo / p2r11ConditionalRestoreRepo / p2r11ConditionalPurgeRepo
// 是真实仓储的结果化改角色与条件补偿能力；替身必须逐项转发，否则生产会退化
// 到旧路径或跳过条件补偿（PITFALLS D-7）。
type p2r11RoleConditionalRepo interface {
	UpdateRoleWithResult(
		ctx context.Context,
		memberID uint64,
		userID string,
		tenantID uint64,
		expectedRole, newRole types.TenantRole,
	) (types.MembershipWriteResult, error)
}

type p2r11ConditionalRestoreRepo interface {
	RestoreInvitationMembershipIfUnchanged(
		ctx context.Context,
		previous *types.TenantMember,
		written *types.TenantMember,
	) error
}

type p2r11ConditionalPurgeRepo interface {
	PurgeInvitationMembershipIfUnchanged(
		ctx context.Context,
		userID string,
		tenantID uint64,
		written *types.TenantMember,
	) error
}

// p2r11DowngradeBeforeWriteRepo 包住真实仓储，在第 2 次读到 admin 行之后（也就是
// accept flow 的接受前早快照返回之后）模拟另一位管理员独立降级 admin→viewer。
// 下一次读取发生在邀请写入前，会看到降级后的 viewer。
type p2r11DowngradeBeforeWriteRepo struct {
	interfaces.TenantMemberRepository
	db                 *gorm.DB
	updater            p2r11RoleConditionalRepo
	conditionalRestore p2r11ConditionalRestoreRepo
	conditionalPurge   p2r11ConditionalPurgeRepo
	adminReads         int
	downgraded         bool
	roleWriteApplied   bool
}

func (r *p2r11DowngradeBeforeWriteRepo) Get(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	member, err := r.TenantMemberRepository.Get(ctx, userID, tenantID)
	if err != nil || member == nil || r.downgraded {
		return member, err
	}
	if member.Role != types.TenantRoleAdmin {
		return member, nil
	}
	r.adminReads++
	if r.adminReads < 2 {
		return member, nil
	}
	// 第二次读到 admin 就是 accept flow 的早快照；返回它之后立刻写入独立降级。
	r.downgraded = true
	if err := r.db.Model(&types.TenantMember{}).
		Where("id = ? AND user_id = ? AND tenant_id = ?", member.ID, userID, tenantID).
		Update("role", types.TenantRoleViewer).Error; err != nil {
		return nil, err
	}
	return member, nil
}

func (r *p2r11DowngradeBeforeWriteRepo) UpdateRoleWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	result, err := r.updater.UpdateRoleWithResult(
		ctx, memberID, userID, tenantID, expectedRole, newRole)
	if err == nil && result.Changed {
		// 记录邀请确实写入了 admin：否则「没写入 → 不补偿 → 行仍是 viewer」
		// 会让断言假绿，无法证明补偿用的是写入时刻 Before。
		r.roleWriteApplied = true
	}
	return result, err
}

func (r *p2r11DowngradeBeforeWriteRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context,
	previous *types.TenantMember,
	written *types.TenantMember,
) error {
	return r.conditionalRestore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11DowngradeBeforeWriteRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context,
	userID string,
	tenantID uint64,
	written *types.TenantMember,
) error {
	return r.conditionalPurge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// A1-12：接受前早快照（admin）→ 管理员独立降级（admin→viewer）→ 邀请写入
// （viewer→admin，result.Before=viewer）→ mark 失败 → 补偿必须恢复到写入时刻
// 的 Before(viewer)，不得回退早快照 admin。
func TestP2R11A1EarlySnapshotDoesNotOverrideWriteTimeBefore(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-12"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive,
		time.Now().Add(-48*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	updater, ok := realRepo.(p2r11RoleConditionalRepo)
	require.True(t, ok, "真实仓储必须实现 UpdateRoleWithResult")
	conditionalRestore, ok := realRepo.(p2r11ConditionalRestoreRepo)
	require.True(t, ok, "真实仓储必须实现 RestoreInvitationMembershipIfUnchanged")
	conditionalPurge, ok := realRepo.(p2r11ConditionalPurgeRepo)
	require.True(t, ok, "真实仓储必须实现 PurgeInvitationMembershipIfUnchanged")
	repo := &p2r11DowngradeBeforeWriteRepo{
		TenantMemberRepository: realRepo,
		db:                     env.db,
		updater:                updater,
		conditionalRestore:     conditionalRestore,
		conditionalPurge:       conditionalPurge,
	}
	members := NewTenantMemberService(repo, nil, apprepo.NewUserRepository(env.db), nil)
	markRepo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, markRepo, members)

	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "mark 失败时接受必须报错")
	require.True(t, repo.downgraded,
		"夹具必须制造「早快照之后、邀请写入之前」的管理员独立降级")
	require.True(t, repo.roleWriteApplied,
		"邀请必须真实写入 admin 后 mark 失败，才能证明补偿回退到写入时刻 Before；否则「未写入 + 不补偿」会假绿")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantRoleViewer, row.Role,
		"补偿必须恢复写入时刻的 Before(viewer)，不得回退 accept flow 早快照 admin；实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.False(t, row.DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	// 守卫：mark 恢复后同一邀请可重试成功，最终落在邀请角色 admin。
	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "补偿后同一邀请必须可重试成功")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

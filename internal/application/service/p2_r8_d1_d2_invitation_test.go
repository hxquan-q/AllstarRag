package service

// P2 R8 复审补修红阶段（D1 / D2，Codex P2-R8-REVIEW-1201）：
//   - D1（逻辑轴 C6）：成员写入/角色升级成功后 mark 邀请失败时，必须补偿，
//     失败不留新增权限；邀请保持 pending 可重试。
//   - D2（逻辑轴 C7）：token 接受时激活/升级失败必须如实返回错误，不能返回
//     旧成员假成功；失败也不得消耗同租户的实名邀请。
//
// 预期红（当前实现未修时）：
//   - D1-1 新成员写入成功、mark 失败：当前直接返回错误，成员行仍是 active；
//   - D1-2 viewer 升 admin 成功、mark 失败：当前角色停留在 admin；
//   - D2-1 UpdateRole 失败：当前吞掉错误并返回旧 viewer 成员（nil error），
//     同时把同租户实名邀请静默置为 accepted；
//   - D2-3 invited 激活失败：当前同样返回旧 invited 行并报告成功。
// 守卫（预期已绿）：补偿后重试能成功；正常幂等 / 只升不降语义不变。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// d1FailingMarkRepo 让前 N 次 MarkStatusIfPending 失败，其余走真实仓储。
// 用于模拟「成员写入成功、邀请状态更新失败」的窗口。
type d1FailingMarkRepo struct {
	interfaces.TenantInvitationRepository
	failRemaining int
}

func (r *d1FailingMarkRepo) MarkStatusIfPending(
	ctx context.Context,
	id uint64,
	status types.TenantInvitationStatus,
	respondedAt time.Time,
) error {
	if r.failRemaining > 0 {
		r.failRemaining--
		return errors.New("mark invitation accepted failed (injected)")
	}
	return r.TenantInvitationRepository.MarkStatusIfPending(ctx, id, status, respondedAt)
}

// newD1D2InviteService 用真实会员服务 + 指定仓储构造邀请服务，并注入
// 开启的单租户外壳（默认空间 10024，见 r8InviteEnv）。
func newD1D2InviteService(
	t *testing.T,
	repo interfaces.TenantInvitationRepository,
	members interfaces.TenantMemberService,
) interfaces.TenantInvitationService {
	t.Helper()
	svc := NewTenantInvitationService(repo, members, nil)
	setter, ok := svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	})
	require.True(t, ok, "tenantInvitationService 必须暴露 WithSingleTenantService 注入点")
	setter.WithSingleTenantService(r8Shell{enabled: true})
	return svc
}

// D1-1（预期红）：新成员写入成功但 mark 失败 → 不得留下新增成员权限。
func TestP2D1NewMembershipIsCompensatedWhenMarkFails(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-d1-new")
	invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-d1-new", types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, "u-d1-new")
	require.Error(t, err, "邀请状态写失败时接受必须报错")

	member := env.membership(t, "u-d1-new", r8DefaultTenant)
	require.True(t,
		member == nil || member.Status != types.TenantMemberStatusActive,
		"mark 失败后不得留下新增的 active 成员权限；实际 member=%+v", member)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending，便于重试")

	// 守卫：同一邀请在 mark 恢复正常后可以重试成功。
	member, err = svc.Accept(context.Background(), invID, "u-d1-new")
	require.NoError(t, err, "补偿后邀请必须可重试")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// D1-2（预期红）：既有 viewer 按邀请升级 admin，但 mark 失败 → 角色回退。
func TestP2D1RoleUpgradeIsRolledBackWhenMarkFails(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-d1-up")
	env.seedMember(t, "u-d1-up", r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive)
	invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-d1-up", types.TenantRoleAdmin)

	repo := &d1FailingMarkRepo{
		TenantInvitationRepository: env.invRepo,
		failRemaining:              1,
	}
	svc := newD1D2InviteService(t, repo, env.members)

	_, err := svc.Accept(context.Background(), invID, "u-d1-up")
	require.Error(t, err, "邀请状态写失败时接受必须报错")

	member := env.membership(t, "u-d1-up", r8DefaultTenant)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleViewer, member.Role,
		"mark 失败后角色升级必须回退，不能留下已提升的权限")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))

	// 守卫：重试成功后按邀请角色升级。
	member, err = svc.Accept(context.Background(), invID, "u-d1-up")
	require.NoError(t, err, "补偿后邀请必须可重试")
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// d2FailingUpdateMemberService 让 UpdateRole（角色升级）固定失败，其余能力
// 委托真实会员服务。
type d2FailingUpdateMemberService struct {
	interfaces.TenantMemberService
	err error
}

func (s *d2FailingUpdateMemberService) UpdateRole(
	context.Context, string, uint64, types.TenantRole,
) error {
	return s.err
}

// d2FailingActivateMemberService 让 invited 行激活固定失败。
type d2FailingActivateMemberService struct {
	interfaces.TenantMemberService
	err error
}

func (s *d2FailingActivateMemberService) activateInvited(
	context.Context, string, uint64, types.TenantRole, *string,
) (*types.TenantMember, error) {
	return nil, s.err
}

// D2-1（预期红）：token 接受的升级失败必须返回错误，且不消耗实名邀请。
func TestP2D2TokenAcceptUpgradeFailureReturnsError(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-d2-up")
	env.seedMember(t, "u-d2-up", r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive)
	// 同等权限的实名邀请：当前实现会在失败路径里按旧角色 reconcile，
	// 把它静默标记为 accepted（用户失去一次待接受邀请）。
	directInvID := env.seedPendingInvitation(t, r8DefaultTenant, "u-d2-up", types.TenantRoleViewer)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "d2-admin-link",
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	members := &d2FailingUpdateMemberService{
		TenantMemberService: env.members,
		err:                 errors.New("update role failed (injected)"),
	}
	svc := newD1D2InviteService(t, env.invRepo, members)

	member, err := svc.AcceptByToken(context.Background(), "d2-admin-link", "u-d2-up")
	require.Error(t, err, "激活/升级失败必须如实返回错误，不能返回旧成员假成功")
	require.Nil(t, member, "失败时不得把旧成员当作成功结果返回")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, directInvID),
		"失败的链接接受不得消耗同租户的实名邀请")
	require.Equal(t, types.TenantRoleViewer, env.membership(t, "u-d2-up", r8DefaultTenant).Role)
}

// D2-3（预期红）：invited 行激活失败同样必须返回错误。
func TestP2D2TokenAcceptActivationFailureReturnsError(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-d2-invited")
	env.seedMember(t, "u-d2-invited", r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "d2-activate-link",
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	members := &d2FailingActivateMemberService{
		TenantMemberService: env.members,
		err:                 errors.New("activate invited failed (injected)"),
	}
	svc := newD1D2InviteService(t, env.invRepo, members)

	member, err := svc.AcceptByToken(context.Background(), "d2-activate-link", "u-d2-invited")
	require.Error(t, err, "激活失败必须返回错误，不能返回旧 invited 行假成功")
	require.Nil(t, member)
	existing := env.membership(t, "u-d2-invited", r8DefaultTenant)
	require.NotNil(t, existing)
	require.Equal(t, types.TenantMemberStatusInvited, existing.Status,
		"激活失败不得把成员状态留在 active")
}

// D2-2（守卫，预期绿）：正常幂等与只升不降语义不变。
func TestP2D2TokenAcceptIdempotentAndOnlyUp(t *testing.T) {
	t.Run("viewer + admin 链接 → admin", func(t *testing.T) {
		env := newR8InviteEnv(t, true)
		env.seedUser(t, "u-d2-guard-up")
		env.seedMember(t, "u-d2-guard-up", r8DefaultTenant,
			types.TenantRoleViewer, types.TenantMemberStatusActive)
		require.NoError(t, env.db.Create(&types.TenantInvitation{
			TenantID: r8DefaultTenant, InviteeUserID: "", Token: "d2-guard-up-link",
			Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		}).Error)

		member, err := env.inviteSvc.AcceptByToken(
			context.Background(), "d2-guard-up-link", "u-d2-guard-up")
		require.NoError(t, err)
		require.NotNil(t, member)
		require.Equal(t, types.TenantRoleAdmin, member.Role)
	})

	t.Run("admin + viewer 链接 → 保持 admin", func(t *testing.T) {
		env := newR8InviteEnv(t, true)
		env.seedUser(t, "u-d2-guard-down")
		env.seedMember(t, "u-d2-guard-down", r8DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)
		require.NoError(t, env.db.Create(&types.TenantInvitation{
			TenantID: r8DefaultTenant, InviteeUserID: "", Token: "d2-guard-down-link",
			Role: types.TenantRoleViewer, Status: types.TenantInvitationStatusPending,
			ExpiresAt: time.Now().Add(time.Hour),
		}).Error)

		member, err := env.inviteSvc.AcceptByToken(
			context.Background(), "d2-guard-down-link", "u-d2-guard-down")
		require.NoError(t, err)
		require.NotNil(t, member)
		require.Equal(t, types.TenantRoleAdmin, member.Role, "只升不降：viewer 链接不得降级 admin")
	})
}

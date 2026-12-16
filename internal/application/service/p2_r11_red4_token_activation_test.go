package service

// P2 fix_round 11 RED4（监管者 R11 终审第 5 项）：token（共享链接）路径激活
// 写后回读失败时，必须按写入时刻的 Before 补偿回退，不能留下「权限已生效
// 但链接仍可用」的状态（accept_existing.go:86-90）。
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

// p2r11R4TokenActivateRepo 在真实激活写入前注入「另一位管理员把 invited 行
// 改为 contributor」，让写入时刻的 Before 与接受流程更早读到的 viewer 不同；
// 条件补偿能力转发真实仓储。
type p2r11R4TokenActivateRepo struct {
	interfaces.TenantMemberRepository
	activator invitedMemberActivatorWithResultRepo
	restore   invitationMembershipConditionalRestorer
	purge     invitationMembershipConditionalPurger
	db        *gorm.DB
	injected  bool
}

func (r *p2r11R4TokenActivateRepo) ActivateInvitedWithResult(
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
	return r.activator.ActivateInvitedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
}

func (r *p2r11R4TokenActivateRepo) RestoreInvitationMembershipIfUnchanged(
	ctx context.Context, previous *types.TenantMember, written *types.TenantMember,
) error {
	return r.restore.RestoreInvitationMembershipIfUnchanged(ctx, previous, written)
}

func (r *p2r11R4TokenActivateRepo) PurgeInvitationMembershipIfUnchanged(
	ctx context.Context, userID string, tenantID uint64, written *types.TenantMember,
) error {
	return r.purge.PurgeInvitationMembershipIfUnchanged(ctx, userID, tenantID, written)
}

// p2r11R4TokenReadbackFailMemberService 在激活成功后的下一次 GetMembership
// 注入一次回读失败；预检与条件补偿转发真实会员服务。
type p2r11R4TokenReadbackFailMemberService struct {
	interfaces.TenantMemberService
	real         interfaces.TenantMemberService
	readbackFail int
}

func (s *p2r11R4TokenReadbackFailMemberService) activateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	activator, ok := s.real.(invitedMemberActivatorWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot activate invited membership with result")
	}
	result, err := activator.activateInvitedWithResult(
		ctx, memberID, userID, tenantID, role, invitedBy)
	if err == nil && result.Changed {
		s.readbackFail = 1
	}
	return result, err
}

func (s *p2r11R4TokenReadbackFailMemberService) GetMembership(
	ctx context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	if s.readbackFail > 0 {
		s.readbackFail--
		return nil, errors.New("membership read-back failed (injected)")
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2r11R4TokenReadbackFailMemberService) ensureInvitationWriteCompensation(
	previous *types.TenantMember,
) error {
	preflighter, ok := s.real.(invitationWriteCompensationPreflighter)
	if !ok {
		return errors.New("real member service cannot preflight invitation write")
	}
	return preflighter.ensureInvitationWriteCompensation(previous)
}

func (s *p2r11R4TokenReadbackFailMemberService) compensateInvitationMembershipForWrite(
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

var (
	_ invitedMemberActivatorWithResult       = (*p2r11R4TokenReadbackFailMemberService)(nil)
	_ invitationWriteCompensationPreflighter = (*p2r11R4TokenReadbackFailMemberService)(nil)
	_ invitationMembershipScopedCompensator  = (*p2r11R4TokenReadbackFailMemberService)(nil)
)

// RED4-5（预期红）：token 路径激活写入后回读失败，补偿必须恢复写入时刻的
// Before（contributor + invited），而不是早先读到的 viewer 或邀请角色。
func TestP2R11R4TokenActivationReadbackFailureRestoresWriteTimeBefore(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r4-token-activation"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)

	share, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleAdmin, nil, "")
	require.NoError(t, err, "创建分享链接")
	require.NotEmpty(t, plain)

	realRepo := apprepo.NewTenantMemberRepository(env.db)
	activator, ok := realRepo.(invitedMemberActivatorWithResultRepo)
	require.True(t, ok, "真实仓储必须实现 ActivateInvitedWithResult")
	restorer, ok := realRepo.(invitationMembershipConditionalRestorer)
	require.True(t, ok, "真实仓储必须实现条件恢复")
	purger, ok := realRepo.(invitationMembershipConditionalPurger)
	require.True(t, ok, "真实仓储必须实现条件清理")
	repo := &p2r11R4TokenActivateRepo{
		TenantMemberRepository: realRepo,
		activator:              activator,
		restore:                restorer,
		purge:                  purger,
		db:                     env.db,
	}
	realMembers := NewTenantMemberService(
		repo, nil, apprepo.NewUserRepository(env.db), nil)
	members := &p2r11R4TokenReadbackFailMemberService{
		TenantMemberService: realMembers,
		real:                realMembers,
	}
	svc := newD1D2InviteService(t, env.invRepo, members)

	_, err = svc.AcceptByToken(context.Background(), plain, userID)
	require.True(t, repo.injected, "夹具必须制造激活前的并发角色编辑")
	require.Error(t, err, "激活写入后回读失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleContributor, rows[0].Role,
		"补偿必须恢复写入时刻 Before 的 contributor，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status,
		"补偿必须把 invited 状态写回")
	require.False(t, rows[0].DeletedAt.Valid)

	pending, err := env.invRepo.GetByID(context.Background(), share.ID)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, types.TenantInvitationStatusPending, pending.Status,
		"失败的 token 接受不得消费分享链接")
}

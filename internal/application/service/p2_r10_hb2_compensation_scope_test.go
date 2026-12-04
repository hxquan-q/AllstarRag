package service

// P2 fix_round 10 红阶段（H-B2，合并 Codex H3）：补偿只撤销本请求确认发生的写入。
//
// 合并报告：tenant_invitation_accept_flow.go / tenant_invitation_accept_existing.go
// 的补偿无条件按接受前快照恢复；本次尚未写成员、或管理员在接受过程中并发
// 移除后回读失败，都会把旧快照写回，可能重新授权/复活已移除成员。
//
// 本轮锁定两条行为（修法由 ② 选择：条件更新或同事务，不引入全局锁/大事务）：
//   - H-B2-1 未写入不回滚：本请求 UpdateRole 在写库前报错，期间并发把角色
//     改为 admin；补偿不得把 admin 回退到接受前 viewer。
//   - H-B2-2 并发移除不复活：本请求写入成功后，管理员并发 RemoveMember 软删
//     该行；随后回读失败触发补偿，行必须保持软删，不得被 deleted_at=NULL 复活。
//
// 守卫 H-B2-3 复用既有 p2_ext_h3_compensation_readback_test.go（写后回读失败
// 仍按快照补偿、可重试），本文件不重复实现。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r10HB2MemberService 包住真实会员服务，用于精确控制 UpdateRole 与回读时机。
//   - concurrentChange：模拟另一位管理员在本请求写库前后并发改角色/移除；
//   - updateErr：本请求 UpdateRole 直接失败（未写库）；
//   - failReadAfterUpdate：UpdateRole 之后的第一次 GetMembership 返回错误。
type p2r10HB2MemberService struct {
	interfaces.TenantMemberService
	real               interfaces.TenantMemberService
	concurrentChange   func(ctx context.Context, userID string, tenantID uint64)
	updateErr          error
	failReadAfterWrite bool
	updated            bool
	readFailed         bool
	removeErr          error
}

func (s *p2r10HB2MemberService) UpdateRole(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) error {
	if s.updateErr != nil {
		if s.concurrentChange != nil {
			s.concurrentChange(ctx, userID, tenantID)
		}
		return s.updateErr
	}
	if err := s.real.UpdateRole(ctx, userID, tenantID, role); err != nil {
		return err
	}
	if s.concurrentChange != nil {
		s.concurrentChange(ctx, userID, tenantID)
	}
	s.updated = true
	return nil
}

// UpdateRoleWithResult 转发真实结果化改角色，并在同一时点触发 concurrentChange：
// 写后镜像取自真实写入结果，之后的并发移除不会被条件补偿复活（H-B2-2）。
func (s *p2r10HB2MemberService) UpdateRoleWithResult(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) (types.MembershipWriteResult, error) {
	if s.updateErr != nil {
		if s.concurrentChange != nil {
			s.concurrentChange(ctx, userID, tenantID)
		}
		return types.MembershipWriteResult{}, s.updateErr
	}
	updater, ok := s.real.(membershipRoleUpdaterWithResult)
	if !ok {
		return types.MembershipWriteResult{},
			errors.New("real member service cannot update role with result")
	}
	result, err := updater.UpdateRoleWithResult(ctx, userID, tenantID, role)
	if err != nil {
		return result, err
	}
	if s.concurrentChange != nil {
		s.concurrentChange(ctx, userID, tenantID)
	}
	s.updated = true
	return result, nil
}

func (s *p2r10HB2MemberService) GetMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if s.failReadAfterWrite && s.updated && !s.readFailed {
		s.readFailed = true
		return nil, errors.New("membership read-back failed (injected)")
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2r10HB2MemberService) getMembershipIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.real.(archivedMembershipServiceReader); ok {
		return reader.getMembershipIncludingDeleted(ctx, userID, tenantID)
	}
	return s.real.GetMembership(ctx, userID, tenantID)
}

func (s *p2r10HB2MemberService) compensateInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
	previous *types.TenantMember,
) error {
	compensator, ok := s.real.(invitationMembershipCompensator)
	if !ok {
		return errors.New("real member service cannot compensate")
	}
	return compensator.compensateInvitationMembership(ctx, userID, tenantID, previous)
}

// compensateInvitationMembershipForWrite 转发真实服务的条件补偿（A1 主路径）。
func (s *p2r10HB2MemberService) compensateInvitationMembershipForWrite(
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

// H-B2-1（预期红）：接受前 viewer；本请求 UpdateRole 未写库即报错，期间并发
// 把角色改为 admin。补偿只允许撤销本请求确认发生的写入，因此 admin 必须保留。
func TestP2R10HB2NoWriteDoesNotRevertConcurrentRole(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r10-hb2-1"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r10HB2MemberService{real: env.members}
	wrapped.concurrentChange = func(_ context.Context, _ string, _ uint64) {
		// 另一位管理员在窗口期把角色改为 admin（独立写入，会刷新 updated_at）。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("role", types.TenantRoleAdmin).Error)
	}
	wrapped.updateErr = errors.New("update role failed before write (injected)")

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "本请求写入失败时接受必须报错")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"补偿不得把并发生效的 admin 回退到接受前 viewer，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.False(t, row.DeletedAt.Valid, "行不应被软删")
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// H-B2-2（预期红）：本请求写入成功（viewer→admin）后，管理员并发 RemoveMember
// 软删该行；随后回读失败触发补偿。行必须保持软删，不得被补偿复活。
func TestP2R10HB2ConcurrentRemoveNotRevived(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r10-hb2-2"
	const removerID = "p2-r10-hb2-2-remover"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r10HB2MemberService{real: env.members}
	wrapped.concurrentChange = func(ctx context.Context, _ string, tenantID uint64) {
		// 本请求写入成功后，另一位 owner 立即把该成员移除（真实软删路径）。
		removeCtx := context.WithValue(ctx, types.UserIDContextKey, removerID)
		removeCtx = context.WithValue(removeCtx, types.TenantRoleContextKey, types.TenantRoleOwner)
		wrapped.removeErr = env.members.RemoveMember(removeCtx, userID, tenantID)
	}
	wrapped.failReadAfterWrite = true

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err, "回读失败时接受必须报错")
	require.NoError(t, wrapped.removeErr, "并发移除夹具必须真实成功")

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, seeded.ID, row.ID)
	require.True(t, row.DeletedAt.Valid,
		"管理员已并发移除的行不得被补偿复活（deleted_at 必须保留），实际 row=%+v", row)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"失败的接受必须保持 pending")
}

// timeNowForP2R10 只用于成员 joined_at 种子，避免各测试重复写 time.Now 细节。
func timeNowForP2R10() time.Time {
	return time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
}

// 编译期确认包装类型满足窄接口，避免 ② 改接口后测试静默跳过补偿。
var (
	_ invitationMembershipCompensator       = (*p2r10HB2MemberService)(nil)
	_ archivedMembershipServiceReader       = (*p2r10HB2MemberService)(nil)
	_ membershipRoleUpdaterWithResult       = (*p2r10HB2MemberService)(nil)
	_ invitationMembershipScopedCompensator = (*p2r10HB2MemberService)(nil)
)

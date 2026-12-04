package service

// P2 fix_round 11 红阶段（A1 写入结果契约）：软删复活 / 未写入却报错。
//
//   - A1-5 守卫：预存软删行，Accept 复活为 active，行 ID 不变、deleted_at 清空、
//     角色按邀请，邀请 accepted。
//   - A1-5 并发复活（预期红）：另一请求先把同一软删行复活为 active admin；
//     本请求持有旧软删快照执行复活（0 行）。不得按旧快照把行重新软删/降级。
//   - A1-6（守卫）：复活/激活/UpdateRole 在未写库前返回错误时，行必须保持原状、
//     邀请 pending，不得因「推断已写入」触发补偿。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// p2r11SeedSoftDeletedActive 种一条 active 但已软删的成员行（R8c 用户口径：
// 预存软删行接受邀请时复活旧行、保留旧 ID）。
func p2r11SeedSoftDeletedActive(
	t *testing.T, env *r8cE1Env, userID string,
) *types.TenantMember {
	t.Helper()
	row := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		time.Now().Add(-96*time.Hour).UTC().Truncate(time.Second), nil)
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("id = ?", row.ID).
		Update("deleted_at", time.Now().Add(-time.Hour)).Error)
	return row
}

// A1-5a（守卫，预期绿）：预存软删行被 Accept 复活。
func TestP2R11A1SoftDeletedRowRevivedSameID(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-5a"
	env.seedUser(t, userID)
	old := p2r11SeedSoftDeletedActive(t, env, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, old.ID, member.ID, "必须复活同一行（保留旧 ID）")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.False(t, member.DeletedAt.Valid)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "不得同时留下软删旧行与新行")
	require.Equal(t, old.ID, rows[0].ID)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// A1-5b（预期红）：旧软删快照遇到并发复活时必须 0 行，不得按旧快照重新软删
// 或把并发管理员写入的角色降级。
func TestP2R11A1ConcurrentReviveNotReverted(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-5b"
	env.seedUser(t, userID)
	old := p2r11SeedSoftDeletedActive(t, env, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.reviveHook = func(
		ctx context.Context, previous *types.TenantMember,
		role types.TenantRole, invitedBy *string,
	) (*types.TenantMember, error) {
		// 另一请求已把同一行复活为 active admin。
		require.NoError(t, env.db.Unscoped().Model(&types.TenantMember{}).
			Where("id = ?", previous.ID).
			Updates(map[string]any{
				"deleted_at": nil,
				"status":     types.TenantMemberStatusActive,
				"role":       string(types.TenantRoleAdmin),
				"updated_at": time.Now(),
			}).Error)
		reviver, ok := env.members.(invitationMembershipReviver)
		require.True(t, ok, "真实会员服务必须实现 reviveInvitationMembership")
		return reviver.reviveInvitationMembership(ctx, previous, role, invitedBy)
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, _ = svc.Accept(context.Background(), invID, userID)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "并发复活不得产生第二条 active 行")
	row := rows[0]
	require.Equal(t, old.ID, row.ID, "必须保持同一行 ID")
	require.False(t, row.DeletedAt.Valid,
		"并发已复活的成员不得被旧软删快照重新软删，实际 row=%+v", row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"旧软删快照不得覆盖并发写入的角色，实际 row=%+v", row)

	status := env.invitationStatus(t, invID)
	require.True(t,
		status == types.TenantInvitationStatusPending ||
			status == types.TenantInvitationStatusAccepted,
		"并发复活后邀请不得被错误拒绝/回退，实际 status=%s", status)
}

// A1-6a（守卫，预期绿）：UpdateRole 未写库即报错，行保持原角色，邀请 pending。
func TestP2R11A1UpdateRoleErrorBeforeWriteKeepsRow(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-6a"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.updateRoleHook = func(
		context.Context, string, uint64, types.TenantRole,
	) error {
		return errors.New("update role failed before write (injected)")
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantRoleViewer, rows[0].Role,
		"未写库时行必须保持 viewer，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantMemberStatusActive, rows[0].Status)
	require.False(t, rows[0].DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// A1-6b（守卫，预期绿）：激活未写库即报错，行保持 invited，邀请 pending。
func TestP2R11A1ActivateErrorBeforeWriteKeepsRow(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-6b"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.activateInvitedHook = func(
		context.Context, string, uint64, types.TenantRole, *string,
	) (*types.TenantMember, error) {
		return nil, errors.New("activate invited failed before write (injected)")
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status,
		"未写库时行必须保持 invited，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantRoleViewer, rows[0].Role)
	require.False(t, rows[0].DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// A1-6c（守卫，预期绿）：复活未写库即报错，行保持软删，邀请 pending。
func TestP2R11A1ReviveErrorBeforeWriteKeepsRow(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-6c"
	env.seedUser(t, userID)
	old := p2r11SeedSoftDeletedActive(t, env, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.reviveHook = func(
		context.Context, *types.TenantMember, types.TenantRole, *string,
	) (*types.TenantMember, error) {
		return nil, errors.New("revive membership failed before write (injected)")
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, err := svc.Accept(context.Background(), invID, userID)
	require.Error(t, err)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, old.ID, rows[0].ID)
	require.True(t, rows[0].DeletedAt.Valid,
		"未写库时软删行必须保持软删，实际 row=%+v", rows[0])
	require.Equal(t, types.TenantRoleViewer, rows[0].Role)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

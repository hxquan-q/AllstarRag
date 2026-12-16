package service

// P2 fix_round 11 红阶段（A1 写入结果契约）：同角色激活 / 并发已激活。
//
// A1 设计 v4 按操作区分条件：激活只要求 status=invited（不得套 role<>target），
// 否则「邀请角色 = invited 行角色」这一最常见场景会 0 行、成员不激活。
//
//   - A1-3 守卫：行 invited viewer、邀请角色 viewer；Accept 必须激活为 active、
//     邀请 accepted（Changed 语义为真）。修复后仍必须绿。
//   - A1-4 守卫：行 invited；另一请求先激活后，本请求 ActivateInvited 0 行；
//     不得补偿、不得回退，成员保持 active，邀请不得被错误拒绝/回退。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// A1-3（守卫，预期绿）：邀请角色与 invited 行角色相同，激活必须成功。
func TestP2R11A1SameRoleInvitedRowActivates(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-3"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleViewer)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.NoError(t, err,
		"邀请角色与 invited 行角色相同时，激活不得因 role<>target 条件 0 行而失败")
	require.NotNil(t, member)
	require.Equal(t, seeded.ID, member.ID)
	require.Equal(t, types.TenantMemberStatusActive, member.Status,
		"激活后成员必须为 active（Changed 语义为真）")
	require.Equal(t, types.TenantRoleViewer, member.Role)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, types.TenantMemberStatusActive, rows[0].Status)
	require.False(t, rows[0].DeletedAt.Valid)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// A1-4（守卫，预期绿）：另一请求已把同一行从 invited 激活为 active，本请求的
// ActivateInvited 匹配 0 行。不得补偿、不得回退，成员保持 active，邀请不被
// 错误拒绝或回退。
func TestP2R11A1ConcurrentActivationNotCompensated(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-4"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited,
		time.Now().Add(-24*time.Hour).UTC().Truncate(time.Second), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleViewer)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.activateInvitedHook = func(
		ctx context.Context, uid string, tenantID uint64,
		role types.TenantRole, invitedBy *string,
	) (*types.TenantMember, error) {
		// 另一请求在本请求激活写入前把同一行 invited→active。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Updates(map[string]any{
				"status":     types.TenantMemberStatusActive,
				"updated_at": time.Now(),
			}).Error)
		activator, ok := env.members.(invitedMemberActivator)
		require.True(t, ok, "真实会员服务必须实现 activateInvited")
		return activator.activateInvited(ctx, uid, tenantID, role, invitedBy)
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, _ = svc.Accept(context.Background(), invID, userID)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "并发激活不得产生第二条 active 行")
	require.Equal(t, seeded.ID, rows[0].ID)
	require.Equal(t, types.TenantMemberStatusActive, rows[0].Status,
		"本请求激活 0 行时不得把已激活的成员回退，实际 row=%+v", rows[0])
	require.False(t, rows[0].DeletedAt.Valid)

	status := env.invitationStatus(t, invID)
	require.True(t,
		status == types.TenantInvitationStatusPending ||
			status == types.TenantInvitationStatusAccepted,
		"并发已激活后邀请不得被错误拒绝/回退，实际 status=%s", status)
}

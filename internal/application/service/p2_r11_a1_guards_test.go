package service

// P2 fix_round 11 红阶段（A1 写入结果契约）：权限保护 / 分享链接路径。
//
//   - A1-7（守卫）：角色已等于目标时不得写 member_role_changed 审计；owner 提升
//     目标、最后 owner、API key 不得授 owner 等既有保护由既有测试复跑覆盖。
//   - A1-8（守卫）：token 接受同样走写入结果语义——并发移除不复活、角色已等于
//     目标不误回退；分享链接行保持 pending（多用途）。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// A1-7（守卫，预期绿）：邀请角色与既有 active 行角色相同（admin=admin），
// 接受过程不写库、不发 member_role_changed 审计，邀请 accepted。
func TestP2R11A1RoleAlreadyTargetEmitsNoRoleAudit(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-a1-7"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	audit := &capturingAuditLogService{}
	svc := p2r10AuditInviteService(t, env.invRepo, env.members, audit)

	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, seeded.ID, member.ID)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))

	var roleChanged, invitationAccepted int
	for _, entry := range audit.entries {
		switch entry.Action {
		case types.AuditActionMemberRoleChanged:
			roleChanged++
		case types.AuditActionInvitationAccepted:
			if entry.Outcome == types.AuditOutcomeSuccess {
				invitationAccepted++
			}
		}
	}
	require.Zero(t, roleChanged,
		"角色已等于目标、本次未写库时不得写 member_role_changed 审计，实际审计=%+v", audit.entries)
	require.Equal(t, 1, invitationAccepted, "成功接受必须写一条 invitation_accepted 审计")
}

// p2r11TokenLink 造一条分享链接邀请行（无 invitee、plaintext token）。
func p2r11TokenLink(
	t *testing.T, env *r8InviteEnv, tenantID uint64, token string, role types.TenantRole,
) {
	t.Helper()
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: "", Token: token,
		Role: role, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)
}

// A1-8a（守卫，预期绿）：token 接受期间管理员并发移除成员；随后回读失败。
// 不得复活已移除的行，也不得产生第二条 active 行。
func TestP2R11A1TokenConcurrentRemovalNotRevived(t *testing.T) {
	env := newR8InviteEnv(t, true)
	const userID = "p2-r11-a1-8a"
	env.seedUser(t, userID)
	seeded := &types.TenantMember{
		UserID: userID, TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
		JoinedAt: time.Now(),
	}
	require.NoError(t, env.db.Create(seeded).Error)
	p2r11TokenLink(t, env, r8DefaultTenant, "p2-r11-a1-8a-link", types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.updateRoleHook = func(
		ctx context.Context, uid string, tenantID uint64, role types.TenantRole,
	) error {
		if err := env.members.UpdateRole(ctx, uid, tenantID, role); err != nil {
			return err
		}
		// 本请求写入成功后，另一位 owner 并发移除该成员（真实软删）。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("deleted_at", time.Now()).Error)
		return nil
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	_, _ = svc.AcceptByToken(context.Background(), "p2-r11-a1-8a-link", userID)

	var rows []types.TenantMember
	require.NoError(t, env.db.Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, r8DefaultTenant).
		Order("id ASC").Find(&rows).Error)
	require.Len(t, rows, 1, "并发移除不得产生第二条 active 行")
	require.Equal(t, seeded.ID, rows[0].ID)
	require.True(t, rows[0].DeletedAt.Valid,
		"管理员并发的移除不得被 token 接受路径复活，实际 row=%+v", rows[0])
}

// A1-8b（守卫，预期绿）：token 角色等于既有 active 行角色，接受不得误回退；
// 分享链接行保持 pending，可继续被他人使用。
func TestP2R11A1TokenRoleAlreadyTargetNotDowngraded(t *testing.T) {
	env := newR8InviteEnv(t, true)
	const userID = "p2-r11-a1-8b"
	env.seedUser(t, userID)
	env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)
	p2r11TokenLink(t, env, r8DefaultTenant, "p2-r11-a1-8b-link", types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	svc := newD1D2InviteService(t, env.invRepo, wrapped)

	member, err := svc.AcceptByToken(context.Background(), "p2-r11-a1-8b-link", userID)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role,
		"token 角色已等于目标时不得误回退，实际 member=%+v", member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	// 分享链接是多用途行：接受后仍保持 pending。
	var row types.TenantInvitation
	require.NoError(t, env.db.Where("token = ?", "p2-r11-a1-8b-link").First(&row).Error)
	require.Equal(t, types.TenantInvitationStatusPending, row.Status,
		"分享链接接受不得消耗邀请行（多用途语义）")
}

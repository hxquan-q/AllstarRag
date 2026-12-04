package service

// P2 fix_round 11 RED2（监管者 R11 复审 R4）：升级判断与 CAS 同一次读。
//
// 既有 active viewer，邀请 admin；在「只升不降」判断与 UpdateRoleWithResult 的
// CAS 之间发生角色/所有权转移，受邀人已高于邀请角色（owner > admin）。期望按
// 同一次读判断：已满足则 no-op，不进入 owner 降级分支，不返回 ErrLastOwner。
//
// 当前实现用早先读取的 viewer 判定需要升级，随后 UpdateRoleWithResult 内部读
// 到 owner 后仍走降级分支，唯一 owner 时返回 ErrLastOwner，接受失败。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// R4（预期红）：邀请升级期间受邀人被独立提升为 owner；接受必须成功且保持
// owner，不得按邀请角色 admin 降级、不得返回 ErrLastOwner。
func TestP2R11R4UpgradeDecisionUsesSameReadAsCAS(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r11-r4-upgrade"
	env.seedUser(t, userID)

	seeded := env.seedMember(t, userID, r8DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusActive,
		timeNowForP2R10(), nil)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	wrapped := &p2r11MemberService{real: env.members}
	wrapped.updateRoleHook = func(
		ctx context.Context, uid string, tenantID uint64, role types.TenantRole,
	) error {
		// 在「只升不降」判断之后、CAS 读取之前，另一位管理员完成所有权转移，
		// 受邀人已成为该空间唯一 owner（owner > admin）。
		require.NoError(t, env.db.Model(&types.TenantMember{}).
			Where("id = ?", seeded.ID).
			Update("role", string(types.TenantRoleOwner)).Error)
		return nil
	}

	svc := newD1D2InviteService(t, env.invRepo, wrapped)
	member, err := svc.Accept(context.Background(), invID, userID)
	require.NoError(t, err,
		"受邀人已高于邀请角色时必须按同一次读判定为已满足，不得返回 ErrLastOwner")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleOwner, member.Role,
		"已满足（owner > admin）时不得降级，实际 member=%+v", member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID),
		"已满足时接受必须正常消耗邀请")

	row := loadP2R11R1Member(t, env, seeded.ID)
	require.Equal(t, types.TenantRoleOwner, row.Role, "成员角色必须保持 owner")
}

package service

// P2 CP3 R3 红阶段（A14 登录侧 pending 邀请不抢先写 viewer）。
//
// 场景：默认空间存在未过期的 pending 邀请，且用户在该空间没有任何成员行。
// 期望：
//   1. 登录不自动写入 viewer（受限会话：ActiveTenant=nil、memberships 空、
//      token tenant_id=0）；
//   2. 接受邀请后成员 active、角色取邀请角色（admin）；
//   3. 守卫：没有 pending 邀请时，登录仍按单租户外壳规则自动加入 viewer。
//
// 使用真实 SQLite 仓储 + 真实 userService / tenantMemberService /
// tenantInvitationService；登录路径的邀请仓储由 newP2LifecycleEnv 统一接线，
// 本文件不再手工补接线（补接线本身就是 A14 的夹具修复点）。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// A14-1/A14-2：pending 邀请 + 无成员行 → 登录受限、不写 viewer；接受后得邀请角色。
func TestP2R3A14LoginPendingInvitationDoesNotWriteViewer(t *testing.T) {
	ctx := context.Background()
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-r3-a14", "p2-r3-a14@example.com", p2DefaultTenant)

	inv := &types.TenantInvitation{
		TenantID: p2DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(ctx, inv))

	resp := env.login(t, user.Email)
	require.True(t, resp.Success, "存在 pending 邀请不阻断登录本身")
	require.Nil(t, resp.ActiveTenant, "有 pending 邀请时登录必须签发受限会话，不得落默认空间")
	require.Empty(t, resp.Memberships, "未接受邀请不得出现在 memberships")
	require.Equal(t, uint64(0), p2TokenTenant(t, resp.Token),
		"受限会话 token 的 tenant_id 必须为 0")

	rows := env.unscopedMembers(t, user.ID, p2DefaultTenant)
	require.Empty(t, rows,
		"登录不得抢在 pending 邀请前写入 viewer 成员行（当前写入 %d 行）", len(rows))

	member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role, "接受邀请后必须按邀请角色生效")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	row, err := env.members.Get(ctx, user.ID, p2DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// A14-3：没有 pending 邀请时，单租户登录仍自动加入默认空间 viewer。
func TestP2R3A14LoginWithoutInvitationJoinsDefaultViewer(t *testing.T) {
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-r3-a14-plain", "p2-r3-a14-plain@example.com", p2DefaultTenant)

	resp := env.login(t, user.Email)
	require.True(t, resp.Success)
	require.NotNil(t, resp.ActiveTenant, "无邀请时必须自动加入默认空间")
	require.Equal(t, p2DefaultTenant, resp.ActiveTenant.ID)
	require.Equal(t, p2DefaultTenant, p2TokenTenant(t, resp.Token))
	require.Contains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant)

	row, err := env.members.Get(context.Background(), user.ID, p2DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role, "自动加入角色必须是 viewer")
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// A14-4（预期红）：既有账号仍属于其他空间、默认空间无成员行但有 pending 邀请。
// 真实接线后登录改签受限会话（不再抢写 viewer），接受邀请必须仍能成功——
// 单租户过渡期保留旧空间成员关系（D15/D23），不能被「一号一空间」守卫阻断。
func TestP2R3A14ExistingAccountAcceptsDefaultInvitationWithoutViewer(t *testing.T) {
	ctx := context.Background()
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-r3-a14-existing", "p2-r3-a14-existing@example.com", t08OtherTenant)
	env.seedMember(t, user.ID, t08OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	inv := &types.TenantInvitation{
		TenantID: p2DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(ctx, inv))

	resp := env.login(t, user.Email)
	require.True(t, resp.Success)
	require.Nil(t, resp.ActiveTenant, "有 pending 邀请时登录必须签发受限会话")
	require.Equal(t, uint64(0), p2TokenTenant(t, resp.Token))
	require.Empty(t, env.unscopedMembers(t, user.ID, p2DefaultTenant),
		"登录不得抢在 pending 邀请前写入默认空间 viewer 行")

	member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
	require.NoError(t, err,
		"单租户过渡期接受默认空间邀请不得被一号一空间守卫阻断（当前报 user already belongs to another workspace）")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role, "接受邀请后必须按邀请角色生效")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	oldRow, err := env.members.Get(ctx, user.ID, t08OtherTenant)
	require.NoError(t, err)
	require.NotNil(t, oldRow, "旧空间成员关系必须保留（P4 统一收敛）")
	require.Equal(t, types.TenantMemberStatusActive, oldRow.Status)
}

// A14 fail-safe 守卫：邀请服务未注入单租户外壳（singleTenant 为 nil）时，
// 默认空间邀请不得被误判为「默认空间例外」，仍必须被一号一空间守卫拒绝。
// 防止将来漏接线绕过 AC-15/16 的跨空间校验。
func TestP2R3A14UnwiredShellStillEnforcesSingleSpaceGuard(t *testing.T) {
	ctx := context.Background()
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-r3-a14-unwired", "p2-r3-a14-unwired@example.com", t08OtherTenant)
	env.seedMember(t, user.ID, t08OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	inv := &types.TenantInvitation{
		TenantID: p2DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(ctx, inv))

	// 故意不调用 WithSingleTenantService：外壳保持 nil，等价于漏接线。
	unwired := NewTenantInvitationService(env.invitations, env.memberSvc, nil)

	_, err := unwired.Accept(ctx, inv.ID, user.ID)
	require.ErrorIs(t, err, ErrUserAlreadyInSpace,
		"未注入外壳时默认空间邀请必须继续被一号一空间守卫拒绝（fail-safe）")
	require.Empty(t, env.unscopedMembers(t, user.ID, p2DefaultTenant),
		"被守卫拒绝时不得写入默认空间成员行")

	row, err := env.members.Get(ctx, user.ID, t08OtherTenant)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status, "旧空间关系不受影响")

	stored, err := env.invitations.GetByID(ctx, inv.ID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, types.TenantInvitationStatusPending, stored.Status,
		"守卫拒绝必须在 MarkStatusIfPending 之前，邀请保持 pending")
}

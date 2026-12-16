package service

// P2 fix_round 12 CP3 修复红阶段（R12-R5 / B3）。
//
// 来源：06-review-fixes.md「P2 R12-R5」B3；用户 OQ3 决策：单租户外壳
// 开启时，跨空间分享链接直接拒绝（按 ErrInvitationTokenInvalid / 410，
// 前端显示「链接已失效」），且不得写入目标空间成员行。
//
// 本用例走真实 SQLite 迁移 + 真实邀请/成员服务（外壳 enabled=true）。
// 红阶段预期：当前 AcceptByToken 对非默认空间照常写成员行 → RED。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// B3-1（预期红）：跨空间 token → ErrInvitationTokenInvalid，且无目标租户成员行。
func TestP2R12R5B3CrossSpaceShareLinkRejected(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r5-b3-cross"
	env.seedUser(t, userID)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8OtherTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err, "创建跨空间分享链接")
	require.NotEmpty(t, plain)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), plain, userID)
	require.ErrorIs(t, err, ErrInvitationTokenInvalid,
		"外壳开启时跨空间分享链接必须按失效处理；实际 err=%v member=%+v", err, member)
	require.Nil(t, member)
	require.Empty(t, env.allMemberRows(t, userID, r8OtherTenant),
		"拒绝必须发生在写任何成员行之前（目标空间不得出现成员行）")
}

// B3b（预期红）：GET 邀请预览（LookupByToken）同样不得泄露跨空间邀请。
// 外壳开启时，邀请 tenant != default_tenant_id 必须统一按失效处理，返回
// ErrInvitationTokenInvalid 且不返回邀请行（租户名/角色/可用预览）。
func TestP2R12R5B3bLookupByTokenRejectsCrossSpace(t *testing.T) {
	env := newR8cE1Env(t)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8OtherTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err, "创建跨空间分享链接")
	require.NotEmpty(t, plain)

	inv, err := env.inviteSvc.LookupByToken(context.Background(), plain)
	require.ErrorIs(t, err, ErrInvitationTokenInvalid,
		"外壳开启时跨空间邀请预览（LookupByToken）必须按失效处理，实际 err=%v inv=%+v", err, inv)
	require.Nil(t, inv, "跨空间预览不得返回邀请行（否则会泄露租户名/角色/可用预览）")
}

// B3b 守卫（预期绿）：默认空间邀请预览照常返回邀请行。
func TestP2R12R5B3bGuardDefaultSpaceLookupStillWorks(t *testing.T) {
	env := newR8cE1Env(t)

	created, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err, "创建默认空间分享链接")

	inv, err := env.inviteSvc.LookupByToken(context.Background(), plain)
	require.NoError(t, err, "默认空间邀请预览必须照常可用")
	require.NotNil(t, inv)
	require.Equal(t, created.ID, inv.ID)
	require.Equal(t, r8DefaultTenant, inv.TenantID)
}

// B3 守卫（预期绿）：默认空间分享链接照常接受。
func TestP2R12R5B3GuardDefaultSpaceShareLinkAccepted(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r5-b3-default"
	env.seedUser(t, userID)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err, "创建默认空间分享链接")

	member, err := env.inviteSvc.AcceptByToken(context.Background(), plain, userID)
	require.NoError(t, err, "默认空间分享链接必须照常接受")
	require.NotNil(t, member)
	require.Equal(t, r8DefaultTenant, member.TenantID)
	require.Len(t, env.allMemberRows(t, userID, r8DefaultTenant), 1,
		"默认空间接受后应写入一条成员行")
}

package service

// P2 fix_round 12 R12-R7 红阶段（R7-4 / R7-5）。
//
// 来源：06-review-fixes.md「P2 R12-R7」R7-4/R7-5。
//   R7-4：按邀请 ID 的 Accept 在外壳开启且 inv.TenantID != 默认空间时，
//         统一返回 ErrInvitationNotFound（404），且不写任何成员行。
//   R7-5：10024 已有 suspended / 软删成员行的用户，凭默认空间分享链接
//         AcceptByToken 必须返回 ErrInvitationTokenInvalid（410），不复活、
//         不新增；新建用户/正常邀请照常。
//
// 真实 SQLite 迁移 + 真实邀请/成员服务（外壳 enabled=true）。
// 红阶段预期：R7-4 当前会写入其他空间成员行；R7-5 当前会复活 suspended/软删行。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// R7-4-1（预期红）：按 ID 接受跨空间邀请 → ErrInvitationNotFound，零成员行。
func TestP2R12R7AcceptCrossSpaceInvitationNotFound(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r7-accept-cross"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8OtherTenant, userID, types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.ErrorIs(t, err, ErrInvitationNotFound,
		"外壳开启时跨空间邀请按不存在处理；实际 err=%v member=%+v", err, member)
	require.Nil(t, member)
	require.Empty(t, env.allMemberRows(t, userID, r8OtherTenant),
		"跨空间拒绝不得写入成员行")
}

// R7-4 守卫（预期绿）：默认空间邀请照常接受。
func TestP2R12R7AcceptDefaultSpaceInvitationStillWorks(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r7-accept-default"
	env.seedUser(t, userID)
	invID := env.seedInvitation(t, r8DefaultTenant, userID, types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, userID)
	require.NoError(t, err, "默认空间邀请必须照常接受")
	require.NotNil(t, member)
	require.Equal(t, r8DefaultTenant, member.TenantID)
	require.Len(t, env.allMemberRows(t, userID, r8DefaultTenant), 1)
}

// R7-5-1（预期红）：默认空间已有 suspended 行 → 分享链接按失效拒绝，不复活。
func TestP2R12R7AcceptByTokenRejectsSuspendedMember(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r7-suspended"
	env.seedUser(t, userID)
	env.seedMember(t, userID, r8DefaultTenant, types.TenantRoleViewer,
		types.TenantMemberStatusSuspended, time.Now(), nil)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), plain, userID)
	require.ErrorIs(t, err, ErrInvitationTokenInvalid,
		"已有 suspended 行的用户不得凭分享链接恢复访问；实际 err=%v member=%+v", err, member)
	require.Nil(t, member)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "不得新增成员行")
	require.Equal(t, types.TenantMemberStatusSuspended, rows[0].Status,
		"suspended 行不得被复活")
}

// R7-5-2（预期红）：默认空间已有软删行 → 分享链接按失效拒绝，不复活。
func TestP2R12R7AcceptByTokenRejectsSoftDeletedMember(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r7-soft-deleted"
	env.seedUser(t, userID)
	seeded := env.seedMember(t, userID, r8DefaultTenant, types.TenantRoleViewer,
		types.TenantMemberStatusActive, time.Now(), nil)
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("id = ?", seeded.ID).Update("deleted_at", time.Now()).Error)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), plain, userID)
	require.ErrorIs(t, err, ErrInvitationTokenInvalid,
		"已有软删行的用户不得凭分享链接恢复访问；实际 err=%v member=%+v", err, member)
	require.Nil(t, member)

	rows := env.allMemberRows(t, userID, r8DefaultTenant)
	require.Len(t, rows, 1, "不得新增成员行")
	require.True(t, rows[0].DeletedAt.Valid, "软删行不得被复活")
}

// R7-5 守卫（预期绿）：全新用户凭默认空间分享链接照常加入。
func TestP2R12R7AcceptByTokenNewUserStillWorks(t *testing.T) {
	env := newR8cE1Env(t)
	const userID = "p2-r12-r7-new-user"
	env.seedUser(t, userID)

	_, plain, err := env.inviteSvc.CreateShareLink(
		context.Background(), r8DefaultTenant, types.TenantRoleViewer, nil, "")
	require.NoError(t, err)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), plain, userID)
	require.NoError(t, err, "全新用户应照常加入默认空间")
	require.NotNil(t, member)
	require.Len(t, env.allMemberRows(t, userID, r8DefaultTenant), 1)
}

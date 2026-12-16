package repository

// P2 fix_round 12 R12-R3 红阶段（L4）：ActivateInvitedWithResult 的写入终态
// 镜像必须用写入时刻的原行 ID。
//
// 现状 tenant_member_write_result.go:148 把调用方传入的 memberID 填进
// After.ID；接受流程可能传 0（按 user+tenant 定位），此时 After.ID=0，
// 回读失败补偿会用 ID=0 的镜像，属错误。同文件 ReactivateSuspended 已用
// before.ID（:208）。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type p2R12R3ActivateResultRepo interface {
	ActivateInvitedWithResult(
		context.Context, uint64, string, uint64, types.TenantRole, *string,
	) (types.MembershipWriteResult, error)
}

// L4-1（预期红）：memberID 传 0 时，After.ID 仍必须等于 Before.ID。
func TestP2R12R3ActivateInvitedAfterIDMatchesBefore(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	seedTenant(t, db, 1)
	repo := NewTenantMemberRepository(db)

	invited := &types.TenantMember{
		UserID: "p2-r12-r3-invited", TenantID: 1,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusInvited,
		JoinedAt: time.Now(),
	}
	require.NoError(t, repo.Create(ctx, invited))
	require.NotZero(t, invited.ID, "前置：邀请行应有自增 ID")

	activator, ok := repo.(p2R12R3ActivateResultRepo)
	require.True(t, ok, "真实仓储必须实现 ActivateInvitedWithResult")

	result, err := activator.ActivateInvitedWithResult(
		ctx, 0, invited.UserID, invited.TenantID, types.TenantRoleContributor, nil)
	require.NoError(t, err)
	require.True(t, result.Changed, "邀请行应被本请求激活")
	require.NotNil(t, result.Before)
	require.NotNil(t, result.After)
	require.Equal(t, result.Before.ID, result.After.ID,
		"After.ID 必须等于写入时刻 Before.ID；After=%d Before=%d", result.After.ID, result.Before.ID)
	require.Equal(t, invited.ID, result.After.ID,
		"memberID 传 0 时 After.ID 不得是 0，必须回填真实行 ID")
	require.Equal(t, types.TenantMemberStatusActive, result.After.Status)
	require.Equal(t, types.TenantRoleContributor, result.After.Role)
}

// L4 守卫（预期绿）：显式传真实 memberID 时 After.ID 仍等于 Before.ID。
func TestP2R12R3ActivateInvitedExplicitIDGuard(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	seedTenant(t, db, 1)
	repo := NewTenantMemberRepository(db)

	invited := &types.TenantMember{
		UserID: "p2-r12-r3-invited-explicit", TenantID: 1,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusInvited,
		JoinedAt: time.Now(),
	}
	require.NoError(t, repo.Create(ctx, invited))
	activator := repo.(p2R12R3ActivateResultRepo)

	result, err := activator.ActivateInvitedWithResult(
		ctx, invited.ID, invited.UserID, invited.TenantID, types.TenantRoleViewer, nil)
	require.NoError(t, err)
	require.True(t, result.Changed)
	require.NotNil(t, result.Before)
	require.NotNil(t, result.After)
	require.Equal(t, result.Before.ID, result.After.ID)
	require.Equal(t, invited.ID, result.After.ID)
}

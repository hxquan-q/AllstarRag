package service

// P2 fix_round 11 TESTFIX4（H3）：邀请接受路径的成员角色在写前快照与条件
// UPDATE 之间被并发改动（CAS 0 行且重读后仍低于邀请角色）时，服务层必须
// 返回 ErrMembershipChanged，交由 handler 映射 409；邀请保持 pending，且
// 本请求没有确认写入，补偿不得回退并发管理员写入的角色。
//
// 本文件只改测试，不碰实现。用 fakeTenantMemberRepo（已补结果化/条件补偿
// 能力）驱动完整 Accept 流程，顺带锁定替身与真实仓储的契约一致。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// p2r11H3ConflictRepo 包住 fakeTenantMemberRepo，在条件改角色时模拟另一位
// 管理员把角色降到 contributor（低于邀请 admin）：返回 Changed=false，
// 服务层重读确认角色未达目标，必须报 ErrMembershipChanged。
type p2r11H3ConflictRepo struct {
	*fakeTenantMemberRepo
}

func (r *p2r11H3ConflictRepo) UpdateRoleWithResult(
	_ context.Context,
	_ uint64,
	userID string,
	tenantID uint64,
	_, _ types.TenantRole,
) (types.MembershipWriteResult, error) {
	for _, e := range r.rows {
		if e.UserID != userID || e.TenantID != tenantID || e.DeletedAt.Valid {
			continue
		}
		e.Role = types.TenantRoleContributor
		e.UpdatedAt = time.Now()
	}
	return types.MembershipWriteResult{}, nil
}

func TestP2R11R7AcceptMembershipChangedKeepsInvitationPending(t *testing.T) {
	const userID = "p2-r11-h3-conflict"

	base := newFakeRepo()
	base.nextID = 1
	base.rows = append(base.rows, &types.TenantMember{
		ID: 1, UserID: userID, TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
		JoinedAt: time.Now().Add(-time.Hour),
	})
	repo := &p2r11H3ConflictRepo{fakeTenantMemberRepo: base}

	invRepo := newFakeInvitationRepo()
	invRepo.nextID = 1
	invRepo.rows = append(invRepo.rows, &types.TenantInvitation{
		ID: 1, TenantID: r8DefaultTenant, InviteeUserID: userID,
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	})

	members := NewTenantMemberService(repo, nil, nil, nil)
	svc := newD1D2InviteService(t, invRepo, members)

	_, err := svc.Accept(context.Background(), 1, userID)
	require.True(t, errors.Is(err, ErrMembershipChanged),
		"并发改角色后必须返回 ErrMembershipChanged（handler 409），实际 err=%v", err)

	rows := base.rows
	require.Len(t, rows, 1)
	require.Equal(t, types.TenantRoleContributor, rows[0].Role,
		"本请求没有确认写入，补偿不得回退并发管理员改到的 contributor，实际 row=%+v", rows[0])

	inv, getErr := invRepo.GetByID(context.Background(), 1)
	require.NoError(t, getErr)
	require.Equal(t, types.TenantInvitationStatusPending, inv.Status,
		"接受冲突失败后邀请必须保持 pending，便于重试")
}

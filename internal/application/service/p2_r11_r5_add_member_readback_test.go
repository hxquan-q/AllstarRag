package service

// P2 fix_round 11 RED2（监管者 R11 复审 R5）：AddMember 回读 ErrRecordNotFound
// 映射。
//
// 解挂提交后并发软删导致回读 ErrRecordNotFound：AddMember 公开边界必须保留
// 旧 409 映射（ErrMembershipAlreadyExists；多空间也受影响），同时结果化路径
// 仍把 Changed/After/回读错误一并返回给邀请接受路径，供其条件补偿。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// p2r11R5ReadbackFailRepo 模拟「解挂 UPDATE 已提交，但回读时行已被并发软删」。
type p2r11R5ReadbackFailRepo struct {
	interfaces.TenantMemberRepository
	suspended       *types.TenantMember
	reactivateCalls int
}

func (r *p2r11R5ReadbackFailRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	return p2r11R3Clone(r.suspended), nil
}

func (r *p2r11R5ReadbackFailRepo) ReactivateSuspendedWithResult(
	_ context.Context, _ uint64, userID string, tenantID uint64,
	role types.TenantRole, _ *string,
) (types.MembershipWriteResult, error) {
	r.reactivateCalls++
	after := &types.TenantMember{
		UserID: userID, TenantID: tenantID,
		Role: role, Status: types.TenantMemberStatusActive,
	}
	// 写入已确认（Changed/After 可用），但回读失败。
	return types.MembershipWriteResult{Changed: true, After: after}, gorm.ErrRecordNotFound
}

// R5-1（预期红）：公开 AddMember 在解挂写成功、回读 ErrRecordNotFound 时必须
// 保留旧的 409 映射，不得把裸 gorm 错误漏成 500。
func TestP2R11R5AddMemberMapsReadbackNotFoundToConflict(t *testing.T) {
	const userID = "p2-r11-r5-add"
	repo := &p2r11R5ReadbackFailRepo{
		suspended: &types.TenantMember{
			ID: 11, UserID: userID, TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	_, err := svc.AddMember(context.Background(), userID, r8DefaultTenant, types.TenantRoleAdmin, nil)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrMembershipAlreadyExists),
		"AddMember 必须保留旧 409 映射（membership already exists），实际 err=%v", err)
	require.Equal(t, 1, repo.reactivateCalls)
}

// R5-2（守卫，预期绿）：结果化路径不得吞掉写入结果——Changed/After 与回读
// 错误必须一并返回，供邀请接受路径决定是否补偿。
func TestP2R11R5ResultPathKeepsChangedAndReadbackError(t *testing.T) {
	const userID = "p2-r11-r5-result"
	repo := &p2r11R5ReadbackFailRepo{
		suspended: &types.TenantMember{
			ID: 12, UserID: userID, TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	result, err := svc.addMemberLockedWithWriteResult(
		context.Background(), userID, r8DefaultTenant, types.TenantRoleAdmin, nil, true)
	require.True(t, errors.Is(err, gorm.ErrRecordNotFound),
		"结果化路径必须把回读错误交给调用方，实际 err=%v", err)
	require.True(t, result.Changed, "写入已确认，Changed 必须保留")
	require.NotNil(t, result.After, "写入已确认，After 必须保留")
	require.Equal(t, types.TenantRoleAdmin, result.After.Role)
}

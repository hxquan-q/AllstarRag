package service

// P2 fix_round 11 RED3（监管者 R11 最终复审 medium + R5）：
//   - medium-1：角色升级的条件 UPDATE 影响 0 行不得当作「已满足」静默成功，
//     必须重读确认实际角色/状态。
//   - medium-2：解挂返回 Changed=true 但写后行仍是 suspended 时，不得当作
//     加入成功。
//   - R5：分享链接锁内包装/默认空间锁内路径的回读 gorm.ErrRecordNotFound
//     也必须映射为 ErrMembershipAlreadyExists（409），不能冒成 500。
//
// 本文件只改测试，不碰实现。

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// p2r11Red3ZeroRowRoleRepo 读到的当前角色是 viewer，但条件 UPDATE 影响 0 行。
type p2r11Red3ZeroRowRoleRepo struct {
	interfaces.TenantMemberRepository
	current  *types.TenantMember
	getCalls int
}

func (r *p2r11Red3ZeroRowRoleRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	r.getCalls++
	return r.current, nil
}

func (r *p2r11Red3ZeroRowRoleRepo) UpdateRoleWithResult(
	_ context.Context, _ uint64, _ string, _ uint64, _, _ types.TenantRole,
) (types.MembershipWriteResult, error) {
	return types.MembershipWriteResult{}, nil
}

// medium-1（预期红）：条件改角色 0 行、重读后角色仍低于目标时，必须报错，
// 不得作为「已满足」返回 nil。
func TestP2R11FMediumZeroRowRoleIsNotSatisfied(t *testing.T) {
	repo := &p2r11Red3ZeroRowRoleRepo{
		current: &types.TenantMember{
			ID: 31, UserID: "p2-r11-f-medium-1", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
		},
	}
	svc := &tenantMemberService{repo: repo}

	result, err := svc.UpdateRoleWithResult(
		context.Background(), "p2-r11-f-medium-1", r8DefaultTenant, types.TenantRoleAdmin)
	require.Error(t, err, "CAS 0 行且实际角色仍低于邀请级别时必须报错")
	require.False(t, result.Changed, "0 行时不得报告 Changed=true")
}

// p2r11Red3StuckSuspendedRepo 解挂写入返回 Changed=true，但写后镜像仍是
// suspended（错误实现/异常返回值），模拟「解挂后仍 suspended」。
type p2r11Red3StuckSuspendedRepo struct {
	interfaces.TenantMemberRepository
	existing *types.TenantMember
}

func (r *p2r11Red3StuckSuspendedRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	return r.existing, nil
}

func (r *p2r11Red3StuckSuspendedRepo) ReactivateSuspendedWithResult(
	_ context.Context, _ uint64, _ string, _ uint64, _ types.TenantRole, _ *string,
) (types.MembershipWriteResult, error) {
	after := *r.existing
	return types.MembershipWriteResult{Changed: true, After: &after}, nil
}

func (r *p2r11Red3StuckSuspendedRepo) RestoreInvitationMembershipIfUnchanged(
	_ context.Context, _ *types.TenantMember, _ *types.TenantMember,
) error {
	return nil
}

func (r *p2r11Red3StuckSuspendedRepo) PurgeInvitationMembershipIfUnchanged(
	_ context.Context, _ string, _ uint64, _ *types.TenantMember,
) error {
	return nil
}

// medium-2（预期红）：解挂返回 Changed=true 但写后行仍 suspended 时，不得
// 当作加入成功返回 nil。
func TestP2R11FMediumReactivatedButStillSuspendedIsFailure(t *testing.T) {
	repo := &p2r11Red3StuckSuspendedRepo{
		existing: &types.TenantMember{
			ID: 32, UserID: "p2-r11-f-medium-2", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	_, err := svc.addMemberLockedWithWriteResult(
		context.Background(), "p2-r11-f-medium-2", r8DefaultTenant,
		types.TenantRoleAdmin, nil, false)
	require.Error(t, err, "解挂后行仍 suspended 时必须报错，不得报告加入成功")
}

// p2r11Red3ReadbackNotFoundRepo 解挂写入已提交、随后回读 ErrRecordNotFound。
type p2r11Red3ReadbackNotFoundRepo struct {
	interfaces.TenantMemberRepository
	existing *types.TenantMember
}

func (r *p2r11Red3ReadbackNotFoundRepo) Get(
	_ context.Context, _ string, _ uint64,
) (*types.TenantMember, error) {
	return r.existing, nil
}

func (r *p2r11Red3ReadbackNotFoundRepo) ReactivateSuspendedWithResult(
	_ context.Context, _ uint64, userID string, tenantID uint64,
	role types.TenantRole, _ *string,
) (types.MembershipWriteResult, error) {
	after := &types.TenantMember{
		ID: r.existing.ID, UserID: userID, TenantID: tenantID,
		Role: role, Status: types.TenantMemberStatusActive,
	}
	return types.MembershipWriteResult{Changed: true, After: after}, gorm.ErrRecordNotFound
}

func (r *p2r11Red3ReadbackNotFoundRepo) RestoreInvitationMembershipIfUnchanged(
	_ context.Context, _ *types.TenantMember, _ *types.TenantMember,
) error {
	return nil
}

func (r *p2r11Red3ReadbackNotFoundRepo) PurgeInvitationMembershipIfUnchanged(
	_ context.Context, _ string, _ uint64, _ *types.TenantMember,
) error {
	return nil
}

// R5-1（预期红）：分享链接锁内包装路径（addMemberLocked）的回读
// ErrRecordNotFound 必须保留 409 映射。
func TestP2R11FR5LockedAddMemberReadbackNotFoundMaps409(t *testing.T) {
	repo := &p2r11Red3ReadbackNotFoundRepo{
		existing: &types.TenantMember{
			ID: 33, UserID: "p2-r11-f-r5-1", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	_, err := svc.addMemberLocked(
		context.Background(), "p2-r11-f-r5-1", r8DefaultTenant, types.TenantRoleAdmin, nil)
	require.True(t, errors.Is(err, ErrMembershipAlreadyExists),
		"锁内路径回读 ErrRecordNotFound 必须映射为 ErrMembershipAlreadyExists(409)，实际 err=%v", err)
}

// R5-2（预期红）：默认空间锁内路径（addMemberToDefaultSpaceLocked）的回读
// ErrRecordNotFound 同样必须保留 409 映射。
func TestP2R11FR5DefaultSpaceLockedReadbackNotFoundMaps409(t *testing.T) {
	repo := &p2r11Red3ReadbackNotFoundRepo{
		existing: &types.TenantMember{
			ID: 34, UserID: "p2-r11-f-r5-2", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusSuspended,
		},
	}
	svc := &tenantMemberService{repo: repo}

	_, err := svc.addMemberToDefaultSpaceLocked(
		context.Background(), "p2-r11-f-r5-2", r8DefaultTenant, types.TenantRoleAdmin, nil)
	require.True(t, errors.Is(err, ErrMembershipAlreadyExists),
		"默认空间锁内路径回读 ErrRecordNotFound 必须映射为 ErrMembershipAlreadyExists(409)，实际 err=%v", err)
}

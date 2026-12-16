package service

// P2 fix_round 11 RED2（监管者 R11 复审 R2）：缺失结果能力必须报错。
//
// A1 在四处保留「仓储/会员服务没有结果化能力 → 走旧写法并直接 Changed=true」
// 的回落。监管者要求删除这些回落：结果化能力是必需契约，缺失时返回错误，
// 不得让测试替身走旧路径而生产走新路径（PITFALLS D-7 同类）。
//
// 锁定位置（HEAD f85233fc3 行号）：
//   - tenant_member_write_result.go:303-313 updateRoleConditional；
//   - tenant_member_write_result.go:436-440 reviveInvitationMembershipWithResult；
//   - tenant_invitation_accept_existing.go:144-150 activateInvitedForInvitation；
//   - single_tenant_default_invite.go:118-122 addInviteeMembershipWithResult。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2r11R2BaseRepo 只有基础仓储能力，没有条件更新/结果化能力。
type p2r11R2BaseRepo struct {
	interfaces.TenantMemberRepository
	updateRoleCalls int
}

func (r *p2r11R2BaseRepo) UpdateRole(
	_ context.Context, _ string, _ uint64, _ types.TenantRole,
) error {
	r.updateRoleCalls++
	return nil
}

// R2-1（预期红）：仓储没有条件更新能力时，updateRoleConditional 必须报错，
// 不得回落旧 UpdateRole 并声称已写入。
func TestP2R11R2UpdateRoleConditionalRejectsMissingCapability(t *testing.T) {
	repo := &p2r11R2BaseRepo{}
	svc := &tenantMemberService{repo: repo}
	current := &types.TenantMember{
		ID: 1, UserID: "p2-r11-r2-role", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
	}

	changed, err := svc.updateRoleConditional(context.Background(), current, types.TenantRoleAdmin)
	require.Error(t, err, "缺少条件更新能力时必须报错，不得静默走旧写法")
	require.False(t, changed, "未确认写入时 Changed 必须为 false")
	require.Zero(t, repo.updateRoleCalls, "不得回落旧 UpdateRole")
}

// p2r11R2OldReviveRepo 只有旧复活能力（无结果化）。
type p2r11R2OldReviveRepo struct {
	interfaces.TenantMemberRepository
	reviveCalls int
}

func (r *p2r11R2OldReviveRepo) ReviveInvitationMembership(
	_ context.Context, previous *types.TenantMember, _ types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	r.reviveCalls++
	return previous, nil
}

// R2-2（预期红）：仓储没有结果化复活能力时必须报错，不得走旧复活并返回
// Changed=true。
func TestP2R11R2ReviveRejectsMissingResultCapability(t *testing.T) {
	repo := &p2r11R2OldReviveRepo{}
	svc := &tenantMemberService{repo: repo}
	previous := &types.TenantMember{
		ID: 5, UserID: "p2-r11-r2-revive", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
	}

	result, err := svc.reviveInvitationMembershipWithResult(
		context.Background(), previous, types.TenantRoleAdmin, nil)
	require.Error(t, err, "缺少结果化复活能力时必须报错")
	require.False(t, result.Changed, "未确认写入时 Changed 必须为 false")
	require.Zero(t, repo.reviveCalls, "不得回落旧复活方法")
}

// p2r11R2OldActivateSvc 只有旧激活能力（无结果化）。
type p2r11R2OldActivateSvc struct {
	interfaces.TenantMemberService
}

func (s *p2r11R2OldActivateSvc) activateInvited(
	_ context.Context, userID string, tenantID uint64,
	role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	return &types.TenantMember{
		ID: 7, UserID: userID, TenantID: tenantID,
		Role: role, Status: types.TenantMemberStatusActive,
	}, nil
}

// R2-3（预期红）：会员服务没有结果化激活能力时，accept_existing 路径必须
// 报错，不得调用旧激活后伪造 written 快照。
func TestP2R11R2ActivateRejectsMissingResultCapability(t *testing.T) {
	svc := &tenantInvitationService{memberSvc: &p2r11R2OldActivateSvc{}}
	inv := &types.TenantInvitation{
		ID: 1, TenantID: r8DefaultTenant, InviteeUserID: "p2-r11-r2-activate",
		Role: types.TenantRoleAdmin,
	}
	existing := &types.TenantMember{
		ID: 7, UserID: "p2-r11-r2-activate", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusInvited,
	}

	written, err := svc.activateInvitedForInvitation(
		context.Background(), inv, "p2-r11-r2-activate", existing)
	require.Error(t, err, "缺少结果化激活能力时必须报错，不得伪造写入结果")
	require.Nil(t, written, "未确认写入时不得返回 written 快照")
}

// p2r11R2OldWriter 只有旧锁内写入能力（无结果化 AddMember）。
type p2r11R2OldWriter struct{}

func (w *p2r11R2OldWriter) lockUser(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (w *p2r11R2OldWriter) assertSingleSpaceMembership(
	context.Context, string, uint64,
) error {
	return nil
}

func (w *p2r11R2OldWriter) addMemberLocked(
	_ context.Context, userID string, tenantID uint64,
	role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	return &types.TenantMember{
		ID: 9, UserID: userID, TenantID: tenantID,
		Role: role, Status: types.TenantMemberStatusActive,
	}, nil
}

func (w *p2r11R2OldWriter) ensureOwnerLocked(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	return nil, nil
}

// R2-4（预期红）：会员服务没有结果化 AddMember 能力时，邀请接受写入路径
// 必须报错，不得回落旧写入并伪造 Changed=true。
func TestP2R11R2AddInviteeRejectsMissingResultCapability(t *testing.T) {
	svc := &tenantInvitationService{}
	inv := &types.TenantInvitation{
		ID: 2, TenantID: r8DefaultTenant, InviteeUserID: "p2-r11-r2-add",
		Role: types.TenantRoleAdmin,
	}

	result, err := svc.addInviteeMembershipWithResult(
		context.Background(), &p2r11R2OldWriter{}, inv, "p2-r11-r2-add")
	require.Error(t, err, "缺少结果化写入能力时必须报错")
	require.False(t, result.Changed, "未确认写入时 Changed 必须为 false")
	require.Nil(t, result.After, "未确认写入时不得伪造 After")
}

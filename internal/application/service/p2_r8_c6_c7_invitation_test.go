package service

// P2 R8 红阶段（C6 / C7，Codex #6 / #7）：
//   - C6 成员写入失败时邀请必须保持 pending（可重试），成功后才 mark；
//   - C6 去掉「影响角色判定却只用于 known 判断」的 home 探测依赖；
//   - C7 token 接受复用激活 / 只升不降；高权限实名 pending 不被低权限
//     分享链接静默消费。
//
// 预期红：C6-1（先 mark 后写成员）、C6-4（无 home reader 时拒绝升级）、
// C7-1（已有 viewer + admin 链接不升级）、C7-4（低权限链接消费高权限邀请）。
// 其余为守卫。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// r8FailingWriter 实现 singleSpaceMemberWriter，addMemberLocked 固定失败。
type r8FailingWriter struct {
	interfaces.TenantMemberService
	row *types.TenantMember
}

func (w *r8FailingWriter) lockUser(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (w *r8FailingWriter) assertSingleSpaceMembership(context.Context, string, uint64) error {
	return nil
}

func (w *r8FailingWriter) addMemberLocked(
	context.Context, string, uint64, types.TenantRole, *string,
) (*types.TenantMember, error) {
	return nil, errors.New("tenant_members insert failed")
}

func (w *r8FailingWriter) ensureOwnerLocked(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	return nil, errors.New("unused")
}

func (w *r8FailingWriter) GetMembership(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	return w.row, nil
}

// r8UpgradeMemberService 没有 userHomeTenantReader：验证角色升级不依赖
// 「读 home 空间成功与否」这一与结果无关的探测。
type r8UpgradeMemberService struct {
	interfaces.TenantMemberService
	row *types.TenantMember
}

func (m *r8UpgradeMemberService) GetMembership(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	cp := *m.row
	return &cp, nil
}

func (m *r8UpgradeMemberService) UpdateRole(
	_ context.Context, _ string, _ uint64, role types.TenantRole,
) error {
	m.row.Role = role
	return nil
}

func (m *r8UpgradeMemberService) AddMember(
	context.Context, string, uint64, types.TenantRole, *string,
) (*types.TenantMember, error) {
	return nil, errors.New("AddMember must not be called for an existing membership")
}

// C6-1（预期红）：成员写入失败时邀请保持 pending，可重试。
func TestP2R8C6MemberWriteFailureKeepsInvitationPending(t *testing.T) {
	env := newR8InviteEnv(t, false)
	env.seedUser(t, "u-c6-fail")
	invID := env.seedPendingInvitation(t, r8ThirdTenant, "u-c6-fail", types.TenantRoleAdmin)

	svc := NewTenantInvitationService(env.invRepo, &r8FailingWriter{}, nil)
	_, err := svc.Accept(context.Background(), invID, "u-c6-fail")
	require.Error(t, err)

	row, getErr := env.invRepo.GetByID(context.Background(), invID)
	require.NoError(t, getErr)
	require.NotNil(t, row)
	require.Equal(t, types.TenantInvitationStatusPending, row.Status,
		"成员写入失败后邀请不得被消耗（必须保持 pending 以便重试）")
}

// C6-2（守卫，预期绿）：成功后只 mark 一次；重复接受返回非 pending。
func TestP2R8C6SuccessfulAcceptMarksOnce(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c6-ok")
	invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c6-ok", types.TenantRoleAdmin)

	_, err := env.inviteSvc.Accept(context.Background(), invID, "u-c6-ok")
	require.NoError(t, err)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))

	_, err = env.inviteSvc.Accept(context.Background(), invID, "u-c6-ok")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrInvitationNotPending), "got %v", err)
}

// C6-3（守卫，预期绿）：viewer → admin 升级；admin 遇 viewer 邀请不降级。
func TestP2R8C6RoleUpgradeOnlyUp(t *testing.T) {
	t.Run("viewer + admin 邀请 → admin", func(t *testing.T) {
		env := newR8InviteEnv(t, true)
		env.seedUser(t, "u-c6-up")
		env.seedMember(t, "u-c6-up", r8DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c6-up", types.TenantRoleAdmin)

		member, err := env.inviteSvc.Accept(context.Background(), invID, "u-c6-up")
		require.NoError(t, err)
		require.Equal(t, types.TenantRoleAdmin, member.Role)
	})

	t.Run("admin + viewer 邀请 → 保持 admin", func(t *testing.T) {
		env := newR8InviteEnv(t, true)
		env.seedUser(t, "u-c6-down")
		env.seedMember(t, "u-c6-down", r8DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
		invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c6-down", types.TenantRoleViewer)

		member, err := env.inviteSvc.Accept(context.Background(), invID, "u-c6-down")
		require.NoError(t, err)
		require.Equal(t, types.TenantRoleAdmin, member.Role, "只升不降：viewer 邀请不得降级 admin")
	})
}

// C6-4（预期红）：删除无用的 home 探测后，角色升级不应依赖该探测。
func TestP2R8C6RoleUpgradeDoesNotDependOnHomeProbe(t *testing.T) {
	inv := &types.TenantInvitation{
		ID: 9, TenantID: r8DefaultTenant, InviteeUserID: "u-c6-home",
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}
	svc := &tenantInvitationService{
		memberSvc: &r8UpgradeMemberService{row: &types.TenantMember{
			UserID: "u-c6-home", TenantID: r8DefaultTenant,
			Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
		}},
		singleTenant: r8Shell{enabled: true},
	}

	upgraded := svc.shouldUpgradeExistingRole(context.Background(), inv, &types.TenantMember{
		UserID: "u-c6-home", TenantID: r8DefaultTenant,
		Role: types.TenantRoleViewer, Status: types.TenantMemberStatusActive,
	})
	require.True(t, upgraded,
		"会员服务不提供 home 读取能力时仍应按邀请角色升级（home 探测结果未参与判定）")
}

// C7-1（预期红）：已有 viewer + admin 分享链接 → 升级为 admin。
func TestP2R8C7TokenAcceptUpgradesExistingViewer(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c7-up")
	env.seedMember(t, "u-c7-up", r8DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "c7-admin-link",
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), "c7-admin-link", "u-c7-up")
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role,
		"主空间分享链接必须满足已裁决的邀请角色语义（只升不降）")
}

// C7-2（守卫，预期绿）：历史 invited 行 → active + 邀请角色。
func TestP2R8C7TokenAcceptActivatesHistoricalInvitedRow(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c7-invited")
	env.seedMember(t, "u-c7-invited", r8DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusInvited)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "c7-invited-link",
		Role: types.TenantRoleAdmin, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), "c7-invited-link", "u-c7-invited")
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
}

// C7-3（守卫，预期绿）：admin + viewer 链接 → 保持 admin。
func TestP2R8C7TokenAcceptDoesNotDowngradeAdmin(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c7-admin")
	env.seedMember(t, "u-c7-admin", r8DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusActive)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "c7-viewer-link",
		Role: types.TenantRoleViewer, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	member, err := env.inviteSvc.AcceptByToken(context.Background(), "c7-viewer-link", "u-c7-admin")
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
}

// C7-4（预期红）：高权限实名 pending 邀请不得被低权限分享链接静默消费。
func TestP2R8C7LowPrivilegeLinkDoesNotConsumeHighPrivilegeInvite(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c7-pending")
	directInvID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c7-pending", types.TenantRoleAdmin)
	require.NoError(t, env.db.Create(&types.TenantInvitation{
		TenantID: r8DefaultTenant, InviteeUserID: "", Token: "c7-low-link",
		Role: types.TenantRoleViewer, Status: types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	_, err := env.inviteSvc.AcceptByToken(context.Background(), "c7-low-link", "u-c7-pending")
	require.NoError(t, err)

	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, directInvID),
		"低权限分享链接不得把高权限实名邀请静默标记为已接受")
}

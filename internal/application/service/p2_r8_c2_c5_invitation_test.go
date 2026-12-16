package service

// P2 R8 红阶段（C2 / C5，Codex #2 / #5）：
//   - C2 收件箱接受：一号一空间守卫必须先于「复用已有 active/invited 行」，
//     只有 enabled + 默认空间的邀请允许例外；
//   - C5 实名邀请发出：enabled + 默认空间同样绕一号一空间守卫，且单租户下
//     必须禁用 auto_accept（一律 pending）。
//
// 夹具走真实 SQLite 仓储 + 真实会员服务，只注入开关；断言只看行为。

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	r8DefaultTenant = uint64(10024)
	r8OtherTenant   = uint64(20000)
	r8ThirdTenant   = uint64(30000)
)

type r8Shell struct{ enabled bool }

func (s r8Shell) IsEnabled() bool          { return s.enabled }
func (s r8Shell) DefaultTenantID() uint64  { return r8DefaultTenant }
func (s r8Shell) PlatformTenantID() uint64 { return 10000 }
func (s r8Shell) DefaultRole() string      { return string(types.TenantRoleViewer) }

type r8InviteEnv struct {
	db        *gorm.DB
	members   interfaces.TenantMemberService
	inviteSvc interfaces.TenantInvitationService
	invRepo   interfaces.TenantInvitationRepository
}

func newR8InviteEnv(t *testing.T, enabled bool) *r8InviteEnv {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r8.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.Tenant{}, &types.TenantMember{}, &types.TenantInvitation{}, &types.User{}))

	for _, id := range []uint64{r8DefaultTenant, r8OtherTenant, r8ThirdTenant} {
		require.NoError(t, db.Create(&types.Tenant{ID: id, Name: "space-" + strconv.FormatUint(id, 10)}).Error)
	}

	memberSvc := NewTenantMemberService(
		apprepo.NewTenantMemberRepository(db), nil, apprepo.NewUserRepository(db), nil)
	invRepo := apprepo.NewTenantInvitationRepository(db)
	inviteSvc := NewTenantInvitationService(invRepo, memberSvc, nil)
	if setter, ok := inviteSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}); ok {
		setter.WithSingleTenantService(r8Shell{enabled: enabled})
	}
	return &r8InviteEnv{db: db, members: memberSvc, inviteSvc: inviteSvc, invRepo: invRepo}
}

func (e *r8InviteEnv) seedUser(t *testing.T, id string) {
	t.Helper()
	require.NoError(t, e.db.Create(&types.User{
		ID: id, Username: id, Email: id + "@example.com", IsActive: true,
	}).Error)
}

func (e *r8InviteEnv) seedMember(
	t *testing.T, userID string, tenantID uint64, role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.db.Create(&types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status,
		JoinedAt: time.Now(),
	}).Error)
}

func (e *r8InviteEnv) seedPendingInvitation(
	t *testing.T, tenantID uint64, invitee string, role types.TenantRole,
) uint64 {
	t.Helper()
	row := &types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: invitee, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, e.db.Create(row).Error)
	return row.ID
}

func (e *r8InviteEnv) invitationStatus(t *testing.T, id uint64) types.TenantInvitationStatus {
	t.Helper()
	row, err := e.invRepo.GetByID(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row.Status
}

func (e *r8InviteEnv) membership(
	t *testing.T, userID string, tenantID uint64,
) *types.TenantMember {
	t.Helper()
	row, err := e.members.GetMembership(context.Background(), userID, tenantID)
	require.NoError(t, err)
	return row
}

// C2-1：非默认空间邀请 + 目标空间已有 invited 行时，接受必须
// 先被一号一空间守卫拒绝，邀请保持 pending。
// R7-4 起外壳开启的跨空间邀请统一 404（由 R7-4 用例覆盖）；本用例保留
// 「一号一空间」守卫覆盖，改用外壳关闭场景（跨空间邀请仍走旧 409）。
func TestP2R8C2InboxAcceptExistingInvitedRowStillEnforcesSingleSpace(t *testing.T) {
	env := newR8InviteEnv(t, false)
	env.seedUser(t, "u-c2-cross")
	env.seedMember(t, "u-c2-cross", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, "u-c2-cross", r8ThirdTenant, types.TenantRoleViewer, types.TenantMemberStatusInvited)
	invID := env.seedPendingInvitation(t, r8ThirdTenant, "u-c2-cross", types.TenantRoleAdmin)

	_, err := env.inviteSvc.Accept(context.Background(), invID, "u-c2-cross")
	require.Error(t, err, "非默认空间邀请不得因已有 invited 行绕过一号一空间守卫")
	require.True(t, errors.Is(err, ErrUserAlreadyInSpace),
		"want ErrUserAlreadyInSpace, got %v", err)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID),
		"拒绝接受时邀请必须保持 pending")
	row := env.membership(t, "u-c2-cross", r8ThirdTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantMemberStatusInvited, row.Status,
		"被拒绝时不得提前激活目标空间的 invited 行")
}

// C2-2（守卫，预期绿）：enabled + 默认空间邀请允许绕守卫（已裁决例外）。
func TestP2R8C2InboxAcceptDefaultSpaceIsExemptWhenEnabled(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c2-default")
	env.seedMember(t, "u-c2-default", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, "u-c2-default", r8DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusInvited)
	invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c2-default", types.TenantRoleAdmin)

	member, err := env.inviteSvc.Accept(context.Background(), invID, "u-c2-default")
	require.NoError(t, err, "默认空间邀请在 enabled 时必须允许接受")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)
	require.Equal(t, types.TenantInvitationStatusAccepted, env.invitationStatus(t, invID))
}

// C2-3（预期红）：enabled=false 时默认空间不再例外，仍按旧 409 处理且
// 邀请保持 pending。
func TestP2R8C2InboxAcceptDefaultSpaceDisabledKeepsGuard(t *testing.T) {
	env := newR8InviteEnv(t, false)
	env.seedUser(t, "u-c2-off")
	env.seedMember(t, "u-c2-off", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
	env.seedMember(t, "u-c2-off", r8DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusInvited)
	invID := env.seedPendingInvitation(t, r8DefaultTenant, "u-c2-off", types.TenantRoleAdmin)

	_, err := env.inviteSvc.Accept(context.Background(), invID, "u-c2-off")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrUserAlreadyInSpace),
		"关闭外壳时必须恢复一号一空间拒绝，got %v", err)
	require.Equal(t, types.TenantInvitationStatusPending, env.invitationStatus(t, invID))
}

// C5-1（预期红）：enabled + 默认空间实名邀请不得被一号一空间守卫提前挡住。
func TestP2R8C5CreateDefaultSpaceInviteBypassesGuardWhenEnabled(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c5-default")
	env.seedMember(t, "u-c5-default", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	inv, err := env.inviteSvc.Create(
		context.Background(), r8DefaultTenant, "u-c5-default", types.TenantRoleAdmin, nil, "")
	require.NoError(t, err, "enabled 时默认空间实名邀请应成功发出")
	require.NotNil(t, inv)
	require.Equal(t, types.TenantInvitationStatusPending, inv.Status)
	require.Equal(t, r8DefaultTenant, inv.TenantID)
	require.Equal(t, types.TenantRoleAdmin, inv.Role)
}

// C5-2（守卫，预期绿）：非默认空间仍受一号一空间守卫。
func TestP2R8C5CreateNonDefaultSpaceStillGuarded(t *testing.T) {
	env := newR8InviteEnv(t, true)
	env.seedUser(t, "u-c5-cross")
	env.seedMember(t, "u-c5-cross", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	_, err := env.inviteSvc.Create(
		context.Background(), r8ThirdTenant, "u-c5-cross", types.TenantRoleAdmin, nil, "")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrUserAlreadyInSpace), "got %v", err)
}

// C5-3（守卫，预期绿）：关闭外壳时默认空间同样受守卫。
func TestP2R8C5CreateDefaultSpaceDisabledKeepsGuard(t *testing.T) {
	env := newR8InviteEnv(t, false)
	env.seedUser(t, "u-c5-off")
	env.seedMember(t, "u-c5-off", r8OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	_, err := env.inviteSvc.Create(
		context.Background(), r8DefaultTenant, "u-c5-off", types.TenantRoleAdmin, nil, "")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrUserAlreadyInSpace), "got %v", err)
}

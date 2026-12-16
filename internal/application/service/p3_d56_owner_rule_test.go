package service

// P3 D56 红阶段：单租户外壳下「系统管理员与 owner」唯一性规则。
//
// 用户裁决 D56（WORKSTREAMS）：
//   - 外壳开启时，首个系统管理员成为默认空间 owner；
//   - 其他系统管理员在默认空间为普通管理员（admin）；
//   - 无 owner 时，已有 active admin 行的系统管理员登录可提升为 owner；
//     其它 active 行（viewer/invited/suspended）不强制改、不复活；
//   - 普通用户仍 viewer；有 owner 时系统管理员新加入为 admin；
//   - owner 唯一索引冲突回退 admin；其它错误必须上抛；
//   - 仅外壳开启时生效，多空间零变化。
//
// 「首个」按登录先后，不按账号创建时间；owner 被彻底删除后，下一个登录的
// 系统管理员成为 owner。refresh / 重新签发与其他登录入口采用同一角色判定：
// 已有 active admin 行且默认空间无 owner 时提升为 owner；无成员行仍保持
// tenantless（A18：重新签发不自动加入）。
//
// 本文件只写测试，不碰实现。

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func p3D56Login(t *testing.T, env *t08Env, user *types.User) *types.LoginResponse {
	t.Helper()
	resp, err := env.svc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	return resp
}

func p3D56SeedMember(
	env *t08Env, userID string, role types.TenantRole, status types.TenantMemberStatus,
) {
	env.members.seed(userID, t08DefaultTenant, role, status)
}

func p3D56SeedDeletedMember(
	env *t08Env, userID string, role types.TenantRole, status types.TenantMemberStatus,
) {
	env.members.seedDeleted(userID, t08DefaultTenant, role, status)
}

// 1. 无成员行 + 无 owner：系统管理员登录自动加入 → owner（当前 admin → RED）。
func TestP3D56FirstSystemAdminBecomesOwner(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-first@example.com", p2ExtSystemAdmin)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleOwner, resp.Memberships[0].Role,
		"无 owner 时首个登录的系统管理员必须是默认空间 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// 2. 无成员行 + 已有 owner：系统管理员新加入 → admin（GUARD）。
// owner 行对应账号是否仍可登录不影响 owner 占位（被封禁的 owner 仍是
// active owner，不让别人上位）。
func TestP3D56SystemAdminJoinsAdminWhenOwnerExists(t *testing.T) {
	env := newT08Env(true)
	p3D56SeedMember(env, "p3-d56-banned-owner", types.TenantRoleOwner, types.TenantMemberStatusActive)
	user := env.seedUser(t, "p3-d56-second@example.com", p2ExtSystemAdmin)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role,
		"已有 owner 时系统管理员新加入必须是 admin，不能出现第二个 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// 3. 已有 active admin 行 + 无 owner：系统管理员登录 → 提升 owner
// （当前原样 admin → RED）。
func TestP3D56ExistingActiveAdminPromotedToOwner(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-promote@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleOwner, resp.Memberships[0].Role,
		"无 owner 时已有 active admin 行的系统管理员必须提升为 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status, "提升不得改变 active 状态")

	join, add, _ := env.members.counts()
	require.Zero(t, join, "已有成员行时不得再 JoinDefaultSpace 重复插入")
	require.Zero(t, add, "提升不得走 AddMember 复活/重建行")
}

// 4. 已有 active viewer 行 + 无 owner：保持 viewer（D56「其它 active 行
// 不强制改」，GUARD）。
func TestP3D56ExistingActiveViewerStaysViewer(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-viewer@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleViewer, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleViewer, resp.Memberships[0].Role,
		"系统管理员的既有 active viewer 行不得被提升为 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// 5. 已有 invited/suspended 行 + 无 owner：不复活、不提升（GUARD）。
func TestP3D56ExistingInvitedOrSuspendedNotRevived(t *testing.T) {
	cases := []struct {
		name   string
		status types.TenantMemberStatus
	}{
		{name: "invited", status: types.TenantMemberStatusInvited},
		{name: "suspended", status: types.TenantMemberStatusSuspended},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newT08Env(true)
			user := env.seedUser(t, "p3-d56-"+tc.name+"@example.com", p2ExtSystemAdmin)
			p3D56SeedMember(env, user.ID, types.TenantRoleViewer, tc.status)

			resp := p3D56Login(t, env, user)
			require.True(t, resp.Success, resp.Message)
			require.Nil(t, resp.ActiveTenant,
				"非 active 行必须保持受限会话，不得签发默认空间身份")
			require.Empty(t, resp.Memberships)

			row := env.members.get(user.ID, t08DefaultTenant)
			require.NotNil(t, row)
			require.Equal(t, tc.status, row.Status, "原有状态不得被改写")
			require.Equal(t, types.TenantRoleViewer, row.Role, "原有角色不得被改写")
			require.False(t, row.DeletedAt.Valid, "不得复活软删行")
			join, _, _ := env.members.counts()
			require.Zero(t, join, "已有非 active 行时不得补成员")
		})
	}
}

// 6. 普通用户无行 → viewer（GUARD）。
func TestP3D56OrdinaryUserJoinsViewer(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-ordinary@example.com", nil)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleViewer, resp.Memberships[0].Role)

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleViewer, row.Role)
}

// 7. 两个系统管理员按登录顺序：先登录者 owner，后登录者 admin。
// 「首个」只看登录先后，与账号创建时间无关（这里先创建第二个账号）。
func TestP3D56FirstLoginWinsOwnerRegardlessOfCreationOrder(t *testing.T) {
	env := newT08Env(true)
	firstCreated := env.seedUser(t, "p3-d56-created-first@example.com", p2ExtSystemAdmin)
	lastCreated := env.seedUser(t, "p3-d56-created-last@example.com", p2ExtSystemAdmin)

	firstResp := p3D56Login(t, env, lastCreated)
	require.True(t, firstResp.Success, firstResp.Message)
	require.Len(t, firstResp.Memberships, 1)
	require.Equal(t, types.TenantRoleOwner, firstResp.Memberships[0].Role,
		"第一个登录的系统管理员成为 owner，与账号创建时间无关")

	secondResp := p3D56Login(t, env, firstCreated)
	require.True(t, secondResp.Success, secondResp.Message)
	require.Len(t, secondResp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, secondResp.Memberships[0].Role,
		"已有 owner 后第二个登录的系统管理员必须是 admin")

	require.Equal(t, types.TenantRoleOwner,
		env.members.get(lastCreated.ID, t08DefaultTenant).Role)
	require.Equal(t, types.TenantRoleAdmin,
		env.members.get(firstCreated.ID, t08DefaultTenant).Role)
}

// 8a. 唯一 owner 索引冲突 → 回退 admin（且必须先尝试 owner）。
func TestP3D56OwnerUniqueConflictFallsBackToAdmin(t *testing.T) {
	env := newT08Env(true)
	env.members.setForceOwnerConflict()
	user := env.seedUser(t, "p3-d56-conflict@example.com", p2ExtSystemAdmin)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role,
		"owner 唯一索引冲突时必须回退 admin，登录不能失败")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.GreaterOrEqual(t, env.members.ownerAttempts(), 1,
		"必须先尝试写 owner，冲突后才允许回退 admin")
}

// 8b. 非唯一索引错误必须上抛，不能吞掉后静默降级 admin（RED）。
func TestP3D56NonUniqueOwnerWriteErrorPropagates(t *testing.T) {
	env := newT08Env(true)
	env.members.setForceOwnerWriteErr(errors.New("storage unavailable (injected)"))
	user := env.seedUser(t, "p3-d56-storage-error@example.com", p2ExtSystemAdmin)

	resp := p3D56Login(t, env, user)
	require.False(t, resp.Success,
		"非唯一索引错误必须让登录失败，不能静默回退 admin")
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant),
		"失败时不得写入任何默认空间成员行")
	require.GreaterOrEqual(t, env.members.ownerAttempts(), 1,
		"必须先尝试写 owner，才能确认错误类型")
}

// 9. 交接后已有新 owner：系统管理员旧 admin 行不得回抢 owner（GUARD）。
func TestP3D56TransferredOwnerDoesNotRegainOwnership(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-demoted@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)
	p3D56SeedMember(env, "p3-d56-new-owner", types.TenantRoleOwner, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role,
		"已有新 owner 时，旧 owner 降级后的系统管理员不得回抢")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
}

// 10. owner 被彻底删除（软删）后，下一个登录的系统管理员成为 owner（RED）。
func TestP3D56DeletedOwnerAllowsNextSystemAdminToBecomeOwner(t *testing.T) {
	env := newT08Env(true)
	p3D56SeedDeletedMember(
		env, "p3-d56-removed-owner", types.TenantRoleOwner, types.TenantMemberStatusActive)
	user := env.seedUser(t, "p3-d56-next@example.com", p2ExtSystemAdmin)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleOwner, resp.Memberships[0].Role,
		"owner 被彻底删除后，下一个登录的系统管理员应成为 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
}

// 11. refresh/重新签发与登录入口同一角色判定：已有 active admin 行、默认
// 空间无 owner 时必须提升为 owner（2026-12-09 裁决 C3-OWNER-RULE），同时
// 仍只落默认空间、已有行不重复插入。
func TestP3D56RefreshPromotesExistingAdmin(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-refresh@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	svc := env.svc.(*userService)
	require.Equal(t, t08DefaultTenant, svc.resolveLoginTenantID(ctx, user),
		"已有 active admin 行时 refresh 必须落默认空间")

	_, _, err := env.svc.GenerateTokens(ctx, user)
	require.NoError(t, err)

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role,
		"无 owner 时 refresh 必须把已有 active admin 提升为 owner")
	require.Equal(t, types.TenantMemberStatusActive, row.Status)

	join, add, _ := env.members.counts()
	require.Zero(t, join, "已有成员行时 refresh 不得 JoinDefaultSpace 重复插入")
	require.Zero(t, add, "refresh 提升不得走 AddMember 复活/重建行")
}

// 11b. 守卫：refresh 对无成员行的系统管理员仍保持 tenantless（A18 不自动
// 加入）。handler 侧 A18 刷新用例（p2_cp3_r5_a18_refresh_test.go）覆盖了
// 完整 HTTP 刷新链路；这里在服务层锁 resolveLoginTenantID=0 且签发不写库。
func TestP3D56RefreshTenantlessUserStaysTenantless(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "p3-d56-refresh-tenantless@example.com", p2ExtSystemAdmin)

	svc := env.svc.(*userService)
	require.Zero(t, svc.resolveLoginTenantID(ctx, user),
		"无默认空间成员行时 refresh 必须保持 tenantless")

	_, _, err := env.svc.GenerateTokens(ctx, user)
	require.NoError(t, err)

	require.Nil(t, env.members.get(user.ID, t08DefaultTenant),
		"refresh 不得为无成员行的系统管理员自动补成员")
	join, add, owner := env.members.counts()
	require.Zero(t, join, "refresh 不得 JoinDefaultSpace")
	require.Zero(t, add, "refresh 不得 AddMember")
	require.Zero(t, owner, "refresh 不得 EnsureOwner")
}

// 12. 仅外壳开启生效：外壳关闭时系统管理员已有 active admin 行不被提升，
// 保持多空间旧行为（GUARD）。
func TestP3D56DisabledShellDoesNotPromote(t *testing.T) {
	env := newT08Env(false)
	user := env.seedUser(t, "p3-d56-shell-off@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role,
		"外壳关闭时必须保持多空间旧行为，不得提升 owner")
}

// 13. active admin → owner 提升必须落审计（actor=system）。用真实
// tenantMemberService + sqlite + 审计仓储，直接调用 ensureDefaultSpaceMembership，
// 避免服务层替身把审计遮掉。
func TestP3D56AdminPromotionWritesSystemAudit(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "d56_owner_audit.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	require.NoError(t, db.AutoMigrate(
		&types.Tenant{},
		&types.User{},
		&types.TenantMember{},
		&types.AuthToken{},
		&types.AuditLog{},
	))

	userRepo := apprepo.NewUserRepository(db)
	memberRepo := apprepo.NewTenantMemberRepository(db)
	tenantRepo := apprepo.NewTenantRepository(db)
	tokenRepo := apprepo.NewAuthTokenRepository(db)
	auditSvc := NewAuditLogService(apprepo.NewAuditLogRepository(db))
	tenantSvc := NewTenantService(tenantRepo, nil, nil)
	memberSvc := NewTenantMemberService(memberRepo, auditSvc, userRepo, tokenRepo)

	svc := NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		userRepo, tokenRepo, tenantSvc, memberSvc, nil,
	)
	svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: true})

	user := &types.User{
		ID: "p3-d56-audit-user", Username: "p3-d56-audit-user",
		Email: "p3-d56-audit-user@example.com", PasswordHash: "unused",
		IsActive: true, IsSystemAdmin: true,
	}
	require.NoError(t, userRepo.CreateUser(ctx, user))
	require.NoError(t, memberRepo.Create(ctx, &types.TenantMember{
		UserID: user.ID, TenantID: t08DefaultTenant,
		Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive,
		JoinedAt: time.Now(),
	}))

	member, pending, err := svc.(*userService).ensureDefaultSpaceMembership(
		ctx, user, t08DefaultTenant, types.TenantRoleViewer)
	require.NoError(t, err)
	require.False(t, pending)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleOwner, member.Role,
		"无 owner 时已有 active admin 行必须提升为 owner")

	stored, err := memberRepo.Get(ctx, user.ID, t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, types.TenantRoleOwner, stored.Role)
	require.Equal(t, types.TenantMemberStatusActive, stored.Status)

	logs, err := auditSvc.List(ctx, t08DefaultTenant, &interfaces.AuditLogQuery{Limit: 20})
	require.NoError(t, err)
	found := false
	for _, entry := range logs {
		if entry == nil || entry.TargetUserID != user.ID {
			continue
		}
		if entry.Action != types.AuditActionOwnerProvisioned &&
			entry.Action != types.AuditActionMemberRoleChanged {
			continue
		}
		found = true
		require.True(t,
			entry.ActorRole == "system" || entry.ActorUserID == "system",
			"提升审计必须标明 system 操作者，实际 actor_role=%q actor_user=%q",
			entry.ActorRole, entry.ActorUserID)
	}
	require.True(t, found, "active admin 提升为 owner 必须写审计")
}

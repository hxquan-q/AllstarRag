package service

// P3 D56 复验后固化：owner 唯一索引冲突必须回退 admin。
//
// 复验（05-tests「P3 D56 owner 规则复验」§4）发现：真实 tenantMemberService
// 下，默认空间存在 suspended owner（CountActiveOwners 计为 0，但迁移 000137
// 的部分唯一索引只看 deleted_at IS NULL，仍占位）时，系统管理员首次登录会
// 写 owner 撞索引；JoinDefaultSpace 把 duplicate 吞成 repo.Get 返回的
// (nil, nil)，上层「回退 admin 重试」分支永远走不到，最终不落行、会话签发
// 默认空间 token 但 memberships=0。
//
// 本文件用真实 tenantMemberService + sqlite + 生产同款部分唯一索引复现，
// 只写测试，不碰实现：
//   - RED：suspended owner 占位时，ensureDefaultSpaceMembership / singleTenantSession
//     必须落 active admin 行且 memberships=1；
//   - RED 契约：JoinDefaultSpace(role=owner) 冲突且本用户无行时不得返回
//     (nil, nil) 静默成功，必须返回错误由上层回退 admin；
//   - GUARD：无 owner 时真实 join owner 成功；已有 active 行时返回既有行。

import (
	"context"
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

type p3D56RealEnv struct {
	svc        *userService
	memberSvc  *tenantMemberService
	userRepo   interfaces.UserRepository
	memberRepo interfaces.TenantMemberRepository
	tenantRepo interfaces.TenantRepository
	// audit 供 P3 终态 L2 断言「首个 owner 加入」的审计 actor。
	audit interfaces.AuditLogService
}

// newP3D56RealEnv 建真实仓储 + 真实服务 + sqlite，并安装生产同款的
// 「每空间最多 1 条未软删 owner」部分唯一索引（迁移 000137 / sqlite 000054）。
func newP3D56RealEnv(t *testing.T) *p3D56RealEnv {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p3_d56_owner_conflict.db")+"?_busy_timeout=5000"),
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
	require.NoError(t, db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_tenant_members_tenant_owner_unique
		ON tenant_members(tenant_id)
		WHERE role = 'owner' AND deleted_at IS NULL
	`).Error)

	userRepo := apprepo.NewUserRepository(db)
	memberRepo := apprepo.NewTenantMemberRepository(db)
	tenantRepo := apprepo.NewTenantRepository(db)
	tokenRepo := apprepo.NewAuthTokenRepository(db)
	auditSvc := NewAuditLogService(apprepo.NewAuditLogRepository(db))
	tenantSvc := NewTenantService(tenantRepo, nil, nil)
	memberSvc := NewTenantMemberService(memberRepo, auditSvc, userRepo, tokenRepo)

	svc, ok := NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		userRepo, tokenRepo, tenantSvc, memberSvc, nil,
	).(*userService)
	require.True(t, ok)
	svc.WithSingleTenantService(t08Shell{enabled: true})

	concrete, ok := memberSvc.(*tenantMemberService)
	require.True(t, ok)
	return &p3D56RealEnv{
		svc:        svc,
		memberSvc:  concrete,
		userRepo:   userRepo,
		memberRepo: memberRepo,
		tenantRepo: tenantRepo,
		audit:      auditSvc,
	}
}

func (e *p3D56RealEnv) seedTenant(t *testing.T) {
	t.Helper()
	require.NoError(t, e.tenantRepo.CreateTenant(context.Background(), &types.Tenant{
		ID: t08DefaultTenant, Name: "默认空间", Status: "active",
	}))
}

func (e *p3D56RealEnv) seedUser(t *testing.T, id string, systemAdmin bool) *types.User {
	t.Helper()
	user := &types.User{
		ID:            id,
		Username:      id,
		Email:         id + "@example.com",
		PasswordHash:  "unused",
		IsActive:      true,
		IsSystemAdmin: systemAdmin,
		TenantID:      t08DefaultTenant,
	}
	require.NoError(t, e.userRepo.CreateUser(context.Background(), user))
	return user
}

func (e *p3D56RealEnv) seedMember(
	t *testing.T, userID string, role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.memberRepo.Create(context.Background(), &types.TenantMember{
		UserID:   userID,
		TenantID: t08DefaultTenant,
		Role:     role,
		Status:   status,
		JoinedAt: time.Now(),
	}))
}

// seedSuspendedOwner 造出 05-tests 复验 §4 的确定性场景：别人的 owner 行
// 是 suspended（active owner 计数=0），但 deleted_at 为空仍占唯一索引。
func (e *p3D56RealEnv) seedSuspendedOwner(t *testing.T) *types.User {
	t.Helper()
	owner := e.seedUser(t, "p3-d56-suspended-owner", false)
	e.seedMember(t, owner.ID, types.TenantRoleOwner, types.TenantMemberStatusSuspended)
	return owner
}

// RED：suspended owner 占唯一索引时，系统管理员首次登录必须在真实服务路径
// 回退 admin 并落成员行。
func TestP3D56OwnerConflictEnsureFallsBackToAdmin(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	env.seedSuspendedOwner(t)
	admin := env.seedUser(t, "p3-d56-first-sysadmin", true)

	member, pending, err := env.svc.ensureDefaultSpaceMembership(
		ctx, admin, t08DefaultTenant, types.TenantRoleViewer)
	require.NoError(t, err)
	require.False(t, pending)
	require.NotNil(t, member,
		"D56：owner 唯一索引被 suspended owner 占用时，系统管理员首次登录必须回退 admin 并返回成员行")
	require.Equal(t, admin.ID, member.UserID)
	require.Equal(t, types.TenantRoleAdmin, member.Role,
		"owner 唯一索引冲突必须回退 admin，不能冒发第二个 owner")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	stored, err := env.memberRepo.Get(ctx, admin.ID, t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, stored, "回退 admin 必须真实落一条 active 成员行")
	require.Equal(t, types.TenantRoleAdmin, stored.Role)
	require.Equal(t, types.TenantMemberStatusActive, stored.Status)

	other, err := env.memberRepo.Get(ctx, "p3-d56-suspended-owner", t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, other)
	require.Equal(t, types.TenantRoleOwner, other.Role, "不得改写他人 suspended owner 行")
	require.Equal(t, types.TenantMemberStatusSuspended, other.Status)
}

// RED：同一场景走完整登录会话（singleTenantSession）：必须落到默认空间，
// memberships=1 且角色为 admin。
func TestP3D56OwnerConflictSessionHasAdminMembership(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	env.seedSuspendedOwner(t)
	admin := env.seedUser(t, "p3-d56-session-sysadmin", true)

	tenant, memberships, accessToken, refreshToken, err := env.svc.singleTenantSession(ctx, admin)
	require.NoError(t, err)
	require.NotNil(t, tenant)
	require.Equal(t, t08DefaultTenant, tenant.ID)
	require.Len(t, memberships, 1,
		"D56：owner 唯一冲突回退 admin 后，会话 memberships 必须为 1；当前吞错导致 0")
	require.Equal(t, t08DefaultTenant, memberships[0].TenantID)
	require.Equal(t, types.TenantRoleAdmin, memberships[0].Role)
	require.NotEmpty(t, accessToken)
	require.NotEmpty(t, refreshToken)

	stored, err := env.memberRepo.Get(ctx, admin.ID, t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, stored, "会话签发成功后必须存在 active admin 成员行")
	require.Equal(t, types.TenantRoleAdmin, stored.Role)
}

// RED 契约：owner 索引冲突且本用户无行时，JoinDefaultSpace 不得返回
// (nil, nil) 静默成功；必须返回错误，让 joinDefaultSpaceForLogin 回退 admin。
func TestP3D56JoinDefaultOwnerConflictReturnsError(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	env.seedSuspendedOwner(t)
	admin := env.seedUser(t, "p3-d56-contract-sysadmin", true)

	member, err := env.memberSvc.JoinDefaultSpace(
		ctx, admin.ID, t08DefaultTenant, types.TenantRoleOwner)
	require.Nil(t, member)
	require.Error(t, err,
		"owner 唯一索引冲突且本用户无行时必须返回错误，不能把 duplicate 吞成 (nil, nil) 静默成功")

	stored, getErr := env.memberRepo.Get(ctx, admin.ID, t08DefaultTenant)
	require.NoError(t, getErr)
	require.Nil(t, stored, "冲突失败时不得落下半成品成员行")
}

// GUARD：空间无 owner 时，真实 JoinDefaultSpace(role=owner) 正常写入 owner 行。
func TestP3D56JoinDefaultOwnerSucceedsWhenNoOwner(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	admin := env.seedUser(t, "p3-d56-guard-owner", true)

	member, err := env.memberSvc.JoinDefaultSpace(
		ctx, admin.ID, t08DefaultTenant, types.TenantRoleOwner)
	require.NoError(t, err)
	require.NotNil(t, member)
	require.Equal(t, admin.ID, member.UserID)
	require.Equal(t, types.TenantRoleOwner, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	stored, err := env.memberRepo.Get(ctx, admin.ID, t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, types.TenantRoleOwner, stored.Role)
}

// GUARD：该用户已有 active 行时（duplicate (user,tenant) 语义），
// JoinDefaultSpace 必须返回既有行且不误报错。
func TestP3D56JoinDefaultReturnsExistingActiveRow(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	user := env.seedUser(t, "p3-d56-guard-existing", true)
	env.seedMember(t, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	member, err := env.memberSvc.JoinDefaultSpace(
		ctx, user.ID, t08DefaultTenant, types.TenantRoleOwner)
	require.NoError(t, err, "已有 active 行时必须返回既有行，不得把 (user,tenant) duplicate 误报为错误")
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleAdmin, member.Role, "既有行必须原样返回，不升级也不复活")

	stored, err := env.memberRepo.Get(ctx, user.ID, t08DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, types.TenantRoleAdmin, stored.Role)
	require.Equal(t, types.TenantMemberStatusActive, stored.Status)
}

package service

// P2 CP3 修复轮红阶段（A4 / A6 / A7 / A9 / A11）。
//
// 这些用例只用真实 SQLite 仓储 + 真实 userService / tenantMemberService /
// tenantInvitationService，避免替身掩盖「软删行、邀请行、失败回滚」的仓储语义。
// 红阶段只断言修复后的行为；实现未修时必然失败（不是编译/夹具错误）。

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func bcryptHashForP2(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	return string(hash), err
}

const p2DefaultTenant = uint64(10024)

type p2LifecycleEnv struct {
	db          *gorm.DB
	users       interfaces.UserRepository
	members     interfaces.TenantMemberRepository
	invitations interfaces.TenantInvitationRepository
	memberSvc   interfaces.TenantMemberService
	inviteSvc   interfaces.TenantInvitationService
	userSvc     interfaces.UserService
}

func newP2LifecycleEnv(t *testing.T, enabled bool) *p2LifecycleEnv {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-lifecycle.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.TenantMember{}, &types.TenantInvitation{}))

	users := repository.NewUserRepository(db)
	members := repository.NewTenantMemberRepository(db)
	invitations := repository.NewTenantInvitationRepository(db)
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	memberSvc := NewTenantMemberService(members, nil, users, tokenRepo)
	inviteSvc := NewTenantInvitationService(invitations, memberSvc, nil)
	// R3 复验：生产容器给邀请服务注入了单租户外壳；夹具必须同样接线，
	// 否则 fail-safe 收紧后默认空间邀请会被一号一空间守卫误伤（A6/A14-4）。
	inviteSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	tenants := newT08TenantService(p2DefaultTenant, t08PlatformTenant, t08OtherTenant)
	userSvc := NewUserService(&config.Config{Auth: &config.AuthConfig{}}, users, tokenRepo, tenants, memberSvc, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	// A14：生产 provideUserService 已注入邀请仓储；测试夹具必须同样真实接线，
	// 否则登录侧「有 pending 邀请时不抢先写 viewer」分支永远不会被执行。
	userSvc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	}).WithInvitationRepository(invitations)
	return &p2LifecycleEnv{
		db: db, users: users, members: members, invitations: invitations,
		memberSvc: memberSvc, inviteSvc: inviteSvc, userSvc: userSvc,
	}
}

func (e *p2LifecycleEnv) seedUser(t *testing.T, id, email string, homeTenant uint64) *types.User {
	t.Helper()
	hash, err := bcryptHashForP2(t08Password)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: hash,
		TenantID: homeTenant, IsActive: true,
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

func (e *p2LifecycleEnv) seedMember(
	t *testing.T, userID string, tenantID uint64, role types.TenantRole, status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, e.members.Create(context.Background(), &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}))
}

func (e *p2LifecycleEnv) unscopedMembers(t *testing.T, userID string, tenantID uint64) []types.TenantMember {
	t.Helper()
	var rows []types.TenantMember
	require.NoError(t, e.db.Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Find(&rows).Error)
	return rows
}

func (e *p2LifecycleEnv) login(t *testing.T, email string) *types.LoginResponse {
	t.Helper()
	resp, err := e.userSvc.Login(context.Background(), &types.LoginRequest{
		Email: email, Password: t08Password,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	return resp
}

func p2TokenTenant(t *testing.T, token string) uint64 {
	t.Helper()
	require.NotEmpty(t, token, "成功登录应签发 access token")
	parsed, err := jwt.Parse(token, func(_ *jwt.Token) (interface{}, error) {
		return []byte(getJwtSecret()), nil
	})
	require.NoError(t, err)
	claims, ok := parsed.Claims.(jwt.MapClaims)
	require.True(t, ok)
	tenant, ok := claims["tenant_id"].(float64)
	require.True(t, ok, "access token 应带 tenant_id")
	return uint64(tenant)
}

func p2MembershipTenants(memberships []types.Membership) []uint64 {
	out := make([]uint64, 0, len(memberships))
	for _, m := range memberships {
		out = append(out, m.TenantID)
	}
	return out
}

// ---------------------------------------------------------------------------
// A4：软删（deleted）成员行不得因登录被重建为 active；suspended 同口径。
// ---------------------------------------------------------------------------

func TestP2A4LoginDoesNotReviveDeletedOrSuspendedMembership(t *testing.T) {
	ctx := context.Background()

	t.Run("deleted 行登录后仍只有一条软删行，不再签发默认空间访问", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		user := env.seedUser(t, "p2-a4-deleted", "p2-a4-deleted@example.com", p2DefaultTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)
		require.NoError(t, env.members.SoftDelete(ctx, user.ID, p2DefaultTenant))

		resp := env.login(t, user.Email)

		rows := env.unscopedMembers(t, user.ID, p2DefaultTenant)
		require.Len(t, rows, 1, "登录不得为被移除的成员重建新行")
		require.True(t, rows[0].DeletedAt.Valid, "软删行必须保持 deleted")
		if resp.Success {
			require.NotContains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant,
				"软删成员不得在 memberships 中获得默认空间")
		}
	})

	t.Run("suspended 行登录不改写状态、不复活", func(t *testing.T) {
		env := newP2LifecycleEnv(t, true)
		user := env.seedUser(t, "p2-a4-suspended", "p2-a4-suspended@example.com", p2DefaultTenant)
		env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusSuspended)

		resp := env.login(t, user.Email)

		rows := env.unscopedMembers(t, user.ID, p2DefaultTenant)
		require.Len(t, rows, 1)
		require.Equal(t, types.TenantMemberStatusSuspended, rows[0].Status)
		require.NotContains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant)
	})
}

// ---------------------------------------------------------------------------
// A9：suspended 成员登录不得获得可用的 10024 身份（token 不得固定 10024）。
// ---------------------------------------------------------------------------

func TestP2A9SuspendedLoginIssuesNoUsableDefaultIdentity(t *testing.T) {
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-a9", "p2-a9@example.com", p2DefaultTenant)
	env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleViewer, types.TenantMemberStatusSuspended)

	resp := env.login(t, user.Email)

	if resp.Success {
		require.NotEqual(t, p2DefaultTenant, p2TokenTenant(t, resp.Token),
			"suspended 成员不得拿到 tenant_id=10024 的可用 JWT")
	} else {
		require.Empty(t, resp.Token)
	}
	require.NotContains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant)
}

// ---------------------------------------------------------------------------
// A6：既有账号被邀请为 admin，登录不得静默丢弃邀请角色；接受后按邀请角色生效。
// ---------------------------------------------------------------------------

func TestP2A6ExistingAccountKeepsInvitedAdminRole(t *testing.T) {
	ctx := context.Background()
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-a6", "p2-a6@example.com", t08OtherTenant)
	env.seedMember(t, user.ID, t08OtherTenant, types.TenantRoleViewer, types.TenantMemberStatusActive)

	inv := &types.TenantInvitation{
		TenantID: p2DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(ctx, inv))

	env.login(t, user.Email)

	member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
	require.NoError(t, err, "默认空间邀请必须可接受（单租户过渡期不受一号一空间阻断）")
	require.Equal(t, types.TenantRoleAdmin, member.Role, "接受邀请后必须按邀请角色生效，不能被登录抢先写成 viewer")
	require.Equal(t, types.TenantMemberStatusActive, member.Status)

	row, err := env.members.Get(ctx, user.ID, p2DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// ---------------------------------------------------------------------------
// A11：invited（未接受）行登录不激活；接受后按邀请角色变为 active。
// ---------------------------------------------------------------------------

func TestP2A11InvitedMembershipNotActivatedByLogin(t *testing.T) {
	ctx := context.Background()
	env := newP2LifecycleEnv(t, true)
	user := env.seedUser(t, "p2-a11", "p2-a11@example.com", p2DefaultTenant)
	env.seedMember(t, user.ID, p2DefaultTenant, types.TenantRoleAdmin, types.TenantMemberStatusInvited)

	inv := &types.TenantInvitation{
		TenantID: p2DefaultTenant, InviteeUserID: user.ID, Role: types.TenantRoleAdmin,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, env.invitations.Create(ctx, inv))

	resp := env.login(t, user.Email)
	require.True(t, resp.Success, "invited 行不阻断登录本身")
	require.NotContains(t, p2MembershipTenants(resp.Memberships), p2DefaultTenant,
		"未接受邀请不得出现在 memberships")

	rows := env.unscopedMembers(t, user.ID, p2DefaultTenant)
	require.Len(t, rows, 1)
	require.Equal(t, types.TenantMemberStatusInvited, rows[0].Status, "登录不得把 invited 行激活")

	member, err := env.inviteSvc.Accept(ctx, inv.ID, user.ID)
	require.NoError(t, err)
	require.Equal(t, types.TenantRoleAdmin, member.Role)
	require.Equal(t, types.TenantMemberStatusActive, member.Status, "接受邀请后必须激活并按邀请角色生效")

	row, err := env.members.Get(ctx, user.ID, p2DefaultTenant)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
}

// ---------------------------------------------------------------------------
// A7：注册 join 失败的回滚不得软删占用唯一索引；同邮箱必须可重试。
// ---------------------------------------------------------------------------

type p2FailingMemberService struct {
	interfaces.TenantMemberService
	failing bool
}

func (m *p2FailingMemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	if m.failing {
		return nil, errors.New("forced join failure")
	}
	return &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: types.TenantMemberStatusActive,
	}, nil
}

func (m *p2FailingMemberService) GetMembership(
	context.Context, string, uint64,
) (*types.TenantMember, error) {
	return nil, nil
}

func TestP2A7RegistrationRollbackAllowsRetry(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-a7.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.TenantMember{}))

	users := repository.NewUserRepository(db)
	memberSvc := &p2FailingMemberService{failing: true}
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	userSvc := NewUserService(&config.Config{Auth: &config.AuthConfig{}}, users, tokenRepo,
		newT08TenantService(p2DefaultTenant), memberSvc, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: true})

	req := &types.RegisterRequest{
		Username: "p2-a7-retry", Email: "p2-a7-retry@example.com", Password: t08Password,
		TenantProvisioning: types.TenantProvisioningJoinDefault,
	}

	_, err = userSvc.Register(ctx, req)
	require.Error(t, err, "第一次 join 失败应回滚注册")

	existing, lookupErr := users.GetUserByEmail(ctx, req.Email)
	require.True(t, lookupErr != nil || existing == nil, "失败回滚后不应留下可见账号")

	memberSvc.failing = false
	user, err := userSvc.Register(ctx, req)
	require.NoError(t, err, "回滚必须硬删/专用方法，同邮箱应可再次注册")
	require.NotNil(t, user)
	require.Equal(t, req.Email, user.Email)
}

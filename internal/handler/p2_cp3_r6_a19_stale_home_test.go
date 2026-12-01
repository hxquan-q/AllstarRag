package handler

// P2 CP3 R6 A19 红阶段（Codex P2R5-HOME：stale home 绕过默认空间成员校验）。
//
// 问题：internal/middleware/access.go:85 对 user.TenantID == targetTenantID
// 直接放行，不看成员行；随后 resolveTenantRole 对「成员行不可见（无行/软删）」
// 的用户跳过 step1/1.5，在默认空间仍有 active owner（非严格孤儿）时落到
// EnableRBAC=false 的 fail-open 分支返回 Admin。被移出默认空间但 home 仍
// 指向 10024 的用户，可借旧 JWT（tenant=10024）或受限 JWT（tenant=0）+
// X-Tenant-ID: 10024 拿到默认空间 Admin 身份。
//
// 期望（R6 dispatch / STATE）：
//   - 旧 10024 JWT + 10024 无可见 active 成员行（无行/软删）+ enabled +
//     enable_rbac=false → 数据路由 403，不得 fail-open 成 Admin；
//   - 受限 JWT（tenant=0）+ X-Tenant-ID: 10024 + 无可见 active 成员行 →
//     403；
//   - invited 行已由 resolveTenantRole step1.5 fail-closed（守卫）；
//   - active 成员走旧 JWT 与头路径都 200（守卫）；
//   - 系统管理员 / 跨租户超管 enabled 下仍可访问默认空间（守卫）；
//   - enabled=false 时保留 home 快捷放行的旧语义（守卫）；
//   - 通用跨租户 ACL（非默认空间、无成员）仍拒绝（守卫）。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 userService/memberService
// + SQLite 仓储；租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。
// 实现未修时 A19 红用例失败，守卫用例通过。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newP2R6A19Env 与 newP2R5A18Env 同构，额外暴露 EnableCrossTenantAccess，
// 供跨租户超管守卫使用。返回 p2R5A18Env 以复用其 seed/login/refresh 方法。
func newP2R6A19Env(t *testing.T, enabled, rbac, crossTenant bool) *p2R5A18Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-r6-a19.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.User{}, &types.Tenant{}, &types.TenantMember{},
		&types.TenantInvitation{}, &types.AuthToken{}))
	for _, id := range []uint64{p2R4DefaultTenant, p2R4OldTenant, p2R4OtherTenant} {
		require.NoError(t, db.Create(&types.Tenant{
			ID: id, Name: "tenant-" + itoa(id), Status: "active",
		}).Error)
	}

	users := repository.NewUserRepository(db)
	members := repository.NewTenantMemberRepository(db)
	invitations := repository.NewTenantInvitationRepository(db)
	tokens := repository.NewAuthTokenRepository(db)

	shell := r2ScopeShell{enabled: enabled}
	memberSvc := service.NewTenantMemberService(members, nil, users, tokens)
	inviteSvc := service.NewTenantInvitationService(invitations, memberSvc, nil)
	r2WireSingleTenant(inviteSvc, shell)

	enabledValue := enabled
	rbacValue := rbac
	cfg := &config.Config{
		Auth: &config.AuthConfig{},
		Tenant: &config.TenantConfig{
			EnableRBAC:              &rbacValue,
			EnableCrossTenantAccess: crossTenant,
		},
		SingleTenant: &config.SingleTenantConfig{
			Enabled:          &enabledValue,
			DefaultTenantID:  p2R4DefaultTenant,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		},
	}
	tenantSvc := &r2ScopeTenantService{}
	userSvc := service.NewUserService(cfg, users, tokens, tenantSvc, memberSvc, nil)
	r2WireSingleTenant(userSvc, shell)
	userSvc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	}).WithInvitationRepository(invitations)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(middleware.Auth(tenantSvc, userSvc, memberSvc, nil, cfg))

	authHandler := NewAuthHandler(cfg, userSvc, tenantSvc, nil, inviteSvc, nil, nil, memberSvc)
	r2WireSingleTenant(authHandler, shell)

	v1 := engine.Group("/api/v1")
	v1.GET("/auth/me", authHandler.GetCurrentUser)
	v1.GET("/_tenant-probe", p2R5A18Probe)

	return &p2R5A18Env{
		db: db, engine: engine, users: users, members: members,
		invitations: invitations, memberSvc: memberSvc, userSvc: userSvc,
	}
}

// p2R6A19SeedUser 落一个可登录用户，按需带上系统管理员 / 跨租户超管属性。
func p2R6A19SeedUser(
	t *testing.T, env *p2R5A18Env, id, email string, home uint64,
	sysAdmin, canAll bool,
) *types.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(p2R5A18Password), bcrypt.MinCost)
	require.NoError(t, err)
	user := &types.User{
		ID: id, Username: id, Email: email, PasswordHash: string(hash),
		TenantID: home, IsActive: true,
		IsSystemAdmin:       sysAdmin,
		CanAccessAllTenants: canAll,
	}
	require.NoError(t, env.users.CreateUser(context.Background(), user))
	return user
}

// p2R6A19SeedActiveOwner 在默认空间留一个 active owner，保证空间不是
// 「严格孤儿」，从而关闭 tryHealOrphanTenant 自愈分支，暴露 fail-open。
func p2R6A19SeedActiveOwner(t *testing.T, env *p2R5A18Env, tenantID uint64) {
	t.Helper()
	env.seedMember(t, "p2-r6-a19-owner", tenantID, types.TenantRoleOwner,
		types.TenantMemberStatusActive)
}

func p2R6A19SoftDeleteMember(t *testing.T, env *p2R5A18Env, userID string, tenantID uint64) {
	t.Helper()
	require.NoError(t, env.db.
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Delete(&types.TenantMember{}).Error)
}

func p2R6A19HardDeleteMember(t *testing.T, env *p2R5A18Env, userID string, tenantID uint64) {
	t.Helper()
	require.NoError(t, env.db.Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Delete(&types.TenantMember{}).Error)
}

func p2R6A19SetMemberStatus(
	t *testing.T, env *p2R5A18Env, userID string, tenantID uint64,
	status types.TenantMemberStatus,
) {
	t.Helper()
	require.NoError(t, env.db.Model(&types.TenantMember{}).
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Update("status", status).Error)
}

// p2R6A19Probe 调受保护数据路由，可附带 X-Tenant-ID 头。
func p2R6A19Probe(
	t *testing.T, env *p2R5A18Env, token, tenantHeader string,
) (int, uint64) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/_tenant-probe", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if tenantHeader != "" {
		req.Header.Set("X-Tenant-ID", tenantHeader)
	}
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		return w.Code, 0
	}
	payload := p2R2HTTPJSON(t, w)
	tenantID, _ := payload["tenant_id"].(float64)
	return w.Code, uint64(tenantID)
}

// p2R6A19AssertStaleHomeRejected 断言旧 home 令牌/伪造头被拒且 /auth/me
// 仍是既有的 tenantless 身份级语义（A13/A18）。
func p2R6A19AssertStaleHomeRejected(
	t *testing.T, env *p2R5A18Env, token, tenantHeader, label string,
) {
	t.Helper()
	code, tenantID := p2R6A19Probe(t, env, token, tenantHeader)
	require.Equal(t, http.StatusForbidden, code,
		"%s：数据路由必须 403，不得以默认空间 Admin 放行（当前 status=%d tenant=%d）",
		label, code, tenantID)

	data := p2R5A18Me(t, env, token)
	require.Nil(t, data["tenant"],
		"%s：/auth/me 不得回显默认空间 tenant（当前=%v）", label, data["tenant"])
	require.Equal(t, true, data["tenant_required"],
		"%s：/auth/me 必须标记 tenant_required", label)
}

// A19-1（预期红）：被移出默认空间（无可见 active 成员行）但 home 仍是
// 10024 的用户，持旧 10024 JWT，enable_rbac=false 时数据路由必须 403。
func TestP2R6A19OldJWTStaleHomeRejected(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, env *p2R5A18Env, userID string)
	}{
		{
			name: "soft-deleted",
			mutate: func(t *testing.T, env *p2R5A18Env, userID string) {
				p2R6A19SoftDeleteMember(t, env, userID, p2R4DefaultTenant)
			},
		},
		{
			name: "no-row",
			mutate: func(t *testing.T, env *p2R5A18Env, userID string) {
				p2R6A19HardDeleteMember(t, env, userID, p2R4DefaultTenant)
			},
		},
		{
			// invited 行已由 resolveTenantRole step1.5 fail-closed，属守卫。
			name: "invited",
			mutate: func(t *testing.T, env *p2R5A18Env, userID string) {
				p2R6A19SetMemberStatus(t, env, userID, p2R4DefaultTenant,
					types.TenantMemberStatusInvited)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newP2R6A19Env(t, true, false, false)
			p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
			user := p2R6A19SeedUser(t, env, "p2-r6-a19-oldjwt", "p2-r6-a19-oldjwt@example.com",
				p2R4DefaultTenant, false, false)
			env.seedMember(t, user.ID, p2R4DefaultTenant,
				types.TenantRoleAdmin, types.TenantMemberStatusActive)

			login := env.login(t, user.Email)
			require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
				"前置：active 成员登录应签发旧 home 10024 JWT")

			tc.mutate(t, env, user.ID)

			p2R6A19AssertStaleHomeRejected(t, env, login.Token, "", "old-jwt/"+tc.name)
		})
	}
}

// A19-2（预期红）：受限会话（tenant=0）带伪造 X-Tenant-ID: 10024，默认空间
// 无可见 active 成员行时，enable_rbac=false 也必须 403。
func TestP2R6A19RestrictedJWTForgedHeaderRejected(t *testing.T) {
	const forged = "10024"

	t.Run("soft-deleted", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-hdr-soft", "p2-r6-a19-hdr-soft@example.com",
			p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleViewer, types.TenantMemberStatusInvited)

		login := env.login(t, user.Email)
		require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
			"前置：invited 行登录必须是 tenant=0 受限会话")
		p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

		p2R6A19AssertStaleHomeRejected(t, env, login.Token, forged, "header/soft-deleted")
	})

	t.Run("no-row", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-hdr-none", "p2-r6-a19-hdr-none@example.com",
			p2R4DefaultTenant, false, false)
		env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleViewer, "p2-r6-a19-hdr-invite")

		login := env.login(t, user.Email)
		require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
			"前置：仅有待接受邀请时登录必须是 tenant=0 受限会话")
		require.NoError(t, env.db.Unscoped().
			Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
			Delete(&types.TenantInvitation{}).Error)
		row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
		require.NoError(t, err)
		require.Nil(t, row, "前置：默认空间不得有成员行")

		p2R6A19AssertStaleHomeRejected(t, env, login.Token, forged, "header/no-row")
	})

	t.Run("invited", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-hdr-invited", "p2-r6-a19-hdr-invited@example.com",
			p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleViewer, types.TenantMemberStatusInvited)

		login := env.login(t, user.Email)
		require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
			"前置：invited 行登录必须是 tenant=0 受限会话")

		// invited 行由 step1.5 fail-closed，当前已是 403；作为守卫保留。
		code, tenantID := p2R6A19Probe(t, env, login.Token, forged)
		require.Equal(t, http.StatusForbidden, code,
			"invited 行：伪造头也必须 403（当前 status=%d tenant=%d）", code, tenantID)
	})
}

// A19-3（守卫）：默认空间 active 成员，旧 JWT 与头路径都必须 200/10024。
func TestP2R6A19ActiveMemberBothRoutesAllowed(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-active", "p2-r6-a19-active@example.com",
		p2R4DefaultTenant, false, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token))

	t.Run("old-jwt", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "active 成员旧 JWT 数据路由必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
	t.Run("header", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
		require.Equal(t, http.StatusOK, code, "active 成员头路径数据路由必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})

	data := p2R5A18Me(t, env, login.Token)
	require.NotNil(t, data["tenant"], "active 成员 /auth/me 必须带 tenant")
}

// A19-4（守卫）：系统管理员在成员行不可见时仍可访问默认空间。
func TestP2R6A19SystemAdminBypassRetained(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-sysadmin", "p2-r6-a19-sysadmin@example.com",
		p2R4DefaultTenant, true, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token))
	p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

	t.Run("old-jwt", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "系统管理员旧 JWT 必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
	t.Run("header", func(t *testing.T) {
		code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
		require.Equal(t, http.StatusOK, code, "系统管理员头路径必须放行")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
}

// A19-5（守卫）：跨租户超管（flag 开 + 属性真）仍可进入默认空间。
func TestP2R6A19CrossTenantSuperuserBypassRetained(t *testing.T) {
	env := newP2R6A19Env(t, true, false, true)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-cross", "p2-r6-a19-cross@example.com",
		p2R4OldTenant, false, true)
	// invited 行让登录保持受限会话，避免 auto-join 把用户变成默认空间 active。
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleViewer, types.TenantMemberStatusInvited)

	login := env.login(t, user.Email)
	require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
		"前置：默认空间 invited 行登录应是 tenant=0 受限会话")

	code, tenantID := p2R6A19Probe(t, env, login.Token, "10024")
	require.Equal(t, http.StatusOK, code, "跨租户超管头路径必须放行")
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

// A19-6（守卫）：enabled=false 时保留 home 快捷放行的旧语义。
func TestP2R6A19DisabledShellHomeShortcutRetained(t *testing.T) {
	env := newP2R6A19Env(t, false, false, false)
	p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-off", "p2-r6-a19-off@example.com",
		p2R4DefaultTenant, false, false)
	env.seedMember(t, user.ID, p2R4DefaultTenant,
		types.TenantRoleAdmin, types.TenantMemberStatusActive)

	login := env.login(t, user.Email)
	require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
		"enabled=false：登录保持 home 10024 旧语义")
	p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

	code, tenantID := p2R6A19Probe(t, env, login.Token, "")
	require.Equal(t, http.StatusOK, code,
		"enabled=false：home 快捷放行旧语义必须保留（当前 status=%d tenant=%d）", code, tenantID)
	require.Equal(t, p2R4DefaultTenant, tenantID)
}

// A19-7（守卫）：通用跨租户 ACL（非默认空间、无成员）仍拒绝，修复不得放宽。
func TestP2R6A19GenericCrossTenantACLStillRejected(t *testing.T) {
	env := newP2R6A19Env(t, true, false, false)
	user := p2R6A19SeedUser(t, env, "p2-r6-a19-acl", "p2-r6-a19-acl@example.com",
		p2R4OldTenant, false, false)

	// 单租户外壳登录可能把用户自动加入默认空间；这里只用 home=20000 的身份
	// 去访问无关的 30000，验证无成员时 IsTenantAccessible 仍拒绝。
	login := env.login(t, user.Email)
	code, tenantID := p2R6A19Probe(t, env, login.Token, "30000")
	require.Equal(t, http.StatusForbidden, code,
		"无成员访问无关空间必须 403（当前 status=%d tenant=%d）", code, tenantID)
}

// p2R6A19ProbeRaw 调受保护数据路由并返回状态码与原始响应体，用于断言
// 拒绝响应不泄露默认空间详情。
func p2R6A19ProbeRaw(
	t *testing.T, env *p2R5A18Env, token, tenantHeader string,
) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/_tenant-probe", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if tenantHeader != "" {
		req.Header.Set("X-Tenant-ID", tenantHeader)
	}
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// A19-8（守卫）：旧 JWT / X-Tenant-ID 头两条路径下，invited / suspended /
// 软删 / 无行均 403，且拒绝响应不回显默认空间 ID 或名称；active 成员两条
// 路径都 200。补 A20 状态矩阵与「响应不泄露 tenant 详情」的回归锁。
func TestP2R6A19StatusMatrixNoTenantLeak(t *testing.T) {
	const (
		defaultID   = "10024"
		defaultName = "tenant-10024"
	)
	statuses := []string{"invited", "suspended", "soft-deleted", "no-row"}

	mutateStatus := func(t *testing.T, env *p2R5A18Env, userID, status string) {
		t.Helper()
		switch status {
		case "invited":
			p2R6A19SetMemberStatus(t, env, userID, p2R4DefaultTenant,
				types.TenantMemberStatusInvited)
		case "suspended":
			p2R6A19SetMemberStatus(t, env, userID, p2R4DefaultTenant,
				types.TenantMemberStatusSuspended)
		case "soft-deleted":
			p2R6A19SoftDeleteMember(t, env, userID, p2R4DefaultTenant)
		case "no-row":
			p2R6A19HardDeleteMember(t, env, userID, p2R4DefaultTenant)
		default:
			t.Fatalf("未知状态 %q", status)
		}
	}

	assertNoTenantLeak := func(t *testing.T, body, label string) {
		t.Helper()
		require.NotEmpty(t, body, "%s：403 响应体不应为空（保证泄露断言非空跑）", label)
		require.NotContains(t, body, defaultID, "%s：拒绝响应不得回显默认空间 ID，body=%s", label, body)
		require.NotContains(t, body, defaultName, "%s：拒绝响应不得回显默认空间名称，body=%s", label, body)
	}

	for _, status := range statuses {
		t.Run("old-jwt/"+status, func(t *testing.T) {
			env := newP2R6A19Env(t, true, false, false)
			p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
			user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-old",
				"p2-r6-a19-matrix-old@example.com", p2R4DefaultTenant, false, false)
			env.seedMember(t, user.ID, p2R4DefaultTenant,
				types.TenantRoleAdmin, types.TenantMemberStatusActive)

			login := env.login(t, user.Email)
			require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
				"前置：active 成员登录应签发旧 home 10024 JWT")

			mutateStatus(t, env, user.ID, status)

			code, body := p2R6A19ProbeRaw(t, env, login.Token, "")
			require.Equal(t, http.StatusForbidden, code,
				"%s：旧 JWT 数据路由必须 403，body=%s", status, body)
			assertNoTenantLeak(t, body, "old-jwt/"+status)
		})

		t.Run("header/"+status, func(t *testing.T) {
			env := newP2R6A19Env(t, true, false, false)
			p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
			userID := "p2-r6-a19-matrix-hdr-" + status
			user := p2R6A19SeedUser(t, env, userID, userID+"@example.com",
				p2R4DefaultTenant, false, false)

			// 先以非 active 成员/待接受邀请登录拿到 tenant=0 受限会话，
			// 再切到目标状态，覆盖「受限 JWT + 伪造 X-Tenant-ID」路径。
			if status == "no-row" {
				env.seedPendingInvitation(t, user.ID, p2R4DefaultTenant,
					types.TenantRoleViewer, "p2-r6-a19-matrix-"+status)
			} else {
				env.seedMember(t, user.ID, p2R4DefaultTenant,
					types.TenantRoleViewer, types.TenantMemberStatusInvited)
			}
			login := env.login(t, user.Email)
			require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
				"%s：前置受限会话必须是 tenant=0", status)

			if status == "no-row" {
				require.NoError(t, env.db.Unscoped().
					Where("tenant_id = ? AND invitee_user_id = ?", p2R4DefaultTenant, user.ID).
					Delete(&types.TenantInvitation{}).Error)
				row, err := env.members.Get(context.Background(), user.ID, p2R4DefaultTenant)
				require.NoError(t, err)
				require.Nil(t, row, "前置：默认空间不得有成员行")
			} else {
				mutateStatus(t, env, user.ID, status)
			}

			code, body := p2R6A19ProbeRaw(t, env, login.Token, defaultID)
			require.Equal(t, http.StatusForbidden, code,
				"%s：头路径数据路由必须 403，body=%s", status, body)
			assertNoTenantLeak(t, body, "header/"+status)
		})
	}

	t.Run("active/old-jwt", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-active",
			"p2-r6-a19-matrix-active@example.com", p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		code, tenantID := p2R6A19Probe(t, env, login.Token, "")
		require.Equal(t, http.StatusOK, code, "active 成员旧 JWT 必须 200")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})

	t.Run("active/header", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-matrix-active-hdr",
			"p2-r6-a19-matrix-active-hdr@example.com", p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		code, tenantID := p2R6A19Probe(t, env, login.Token, defaultID)
		require.Equal(t, http.StatusOK, code, "active 成员头路径必须 200")
		require.Equal(t, p2R4DefaultTenant, tenantID)
	})
}

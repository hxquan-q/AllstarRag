package handler

// P2 CP3 R6 A19 红阶段与拒绝矩阵（Codex P2R5-HOME：stale home 绕过默认空间
// 成员校验；R7 拆出状态矩阵文件）。
//
// 问题：internal/middleware/access.go 对 user.TenantID == targetTenantID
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
//   - active 成员走旧 JWT 与头路径都 200（守卫，见状态矩阵文件）；
//   - 系统管理员 / 跨租户超管 enabled 下仍可访问默认空间（守卫，见状态矩阵
//     文件）；
//   - enabled=false 时保留 home 快捷放行的旧语义（守卫，见状态矩阵文件）；
//   - 通用跨租户 ACL（非默认空间、无成员）仍拒绝（守卫，见状态矩阵文件）；
//   - R7 low 守卫：CanAccessAllTenants=true 但 EnableCrossTenantAccess=false
//     不构成平台豁免；成员查询报错必须 403 fail-closed。
//
// 形态：真实 middleware.Auth + 真实 handler + 真实 userService/memberService
// + SQLite 仓储；租户目录仅 GetTenantByID/GetTenantsByIDs 只读替身。
// 本文件放置共享夹具与拒绝矩阵；放行守卫与状态矩阵见
// p2_cp3_r6_a19_status_matrix_test.go。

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

// A19-9（R7 low 守卫）：CanAccessAllTenants=true 但 EnableCrossTenantAccess=false
// 不构成平台级跨租户超管；默认空间无可见 active 成员行时，旧 JWT 与伪造头
// 两条路径都必须 403，不得借属性单独豁免。
func TestP2R6A19CrossTenantFlagOffNotExempt(t *testing.T) {
	t.Run("old-jwt", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-flagoff",
			"p2-r6-a19-flagoff@example.com", p2R4DefaultTenant, false, true)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
			"前置：active 成员登录应签发旧 home 10024 JWT")
		p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

		p2R6A19AssertStaleHomeRejected(t, env, login.Token, "",
			"flag-off/old-jwt")
	})

	t.Run("header", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-flagoff-hdr",
			"p2-r6-a19-flagoff-hdr@example.com", p2R4OldTenant, false, true)
		// invited 行让登录保持 tenant=0 受限会话，随后软删成「无可见行」。
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleViewer, types.TenantMemberStatusInvited)

		login := env.login(t, user.Email)
		require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
			"前置：默认空间 invited 行登录应是 tenant=0 受限会话")
		p2R6A19SoftDeleteMember(t, env, user.ID, p2R4DefaultTenant)

		p2R6A19AssertStaleHomeRejected(t, env, login.Token, "10024",
			"flag-off/header")
	})
}

// A19-10（R7 low 守卫）：成员查询报错必须 fail-closed 403，不得 500 或
// 凭 RBAC=false 放行；旧 JWT 与伪造头两条入口都要锁住。
func TestP2R6A19MemberLookupErrorFailClosed(t *testing.T) {
	t.Run("old-jwt", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-dberr",
			"p2-r6-a19-dberr@example.com", p2R4DefaultTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleAdmin, types.TenantMemberStatusActive)

		login := env.login(t, user.Email)
		require.Equal(t, p2R4DefaultTenant, p2R4TokenTenant(t, login.Token),
			"前置：active 成员登录应签发旧 home 10024 JWT")
		// 移除成员表制造真实查询错误（不 mock service）。
		require.NoError(t, env.db.Migrator().DropTable(&types.TenantMember{}))

		code, body := p2R6A19ProbeRaw(t, env, login.Token, "")
		require.Equal(t, http.StatusForbidden, code,
			"成员查询报错必须 fail-closed 403，不得 500/放行（当前 status=%d body=%s）",
			code, body)
	})

	t.Run("header", func(t *testing.T) {
		env := newP2R6A19Env(t, true, false, false)
		p2R6A19SeedActiveOwner(t, env, p2R4DefaultTenant)
		user := p2R6A19SeedUser(t, env, "p2-r6-a19-dberr-hdr",
			"p2-r6-a19-dberr-hdr@example.com", p2R4OldTenant, false, false)
		env.seedMember(t, user.ID, p2R4DefaultTenant,
			types.TenantRoleViewer, types.TenantMemberStatusInvited)

		login := env.login(t, user.Email)
		require.Equal(t, uint64(0), p2R4TokenTenant(t, login.Token),
			"前置：默认空间 invited 行登录应是 tenant=0 受限会话")
		require.NoError(t, env.db.Migrator().DropTable(&types.TenantMember{}))

		code, body := p2R6A19ProbeRaw(t, env, login.Token, "10024")
		require.Equal(t, http.StatusForbidden, code,
			"成员查询报错必须 fail-closed 403，不得 500/放行（当前 status=%d body=%s）",
			code, body)
	})
}

package handler

// P2 CP3 修复轮红阶段（A1）：单租户下「用户管理 → 新增账号」不得 409 回滚。
//
// 用真实 SQLite 仓储 + 真实 userService / tenantMemberService 走完整
// POST /tenants/:id/members/create：enabled 时 AdminCreateUser 会先按
// join_default 写入 10024 成员关系，随后 handler 再 AddMember 命中
// ErrMembershipAlreadyExists 并回滚，当前实现必然 409。修复后应 201、
// 成员 active 且角色为请求角色，账号不被删除。

import (
	"context"
	"encoding/json"
	"net/http"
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
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type p2A1Env struct {
	db        *gorm.DB
	users     interfaces.UserRepository
	members   interfaces.TenantMemberRepository
	memberSvc interfaces.TenantMemberService
	userSvc   interfaces.UserService
}

func newP2A1Env(t *testing.T, enabled bool) *p2A1Env {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "p2-a1.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.TenantMember{}))

	users := repository.NewUserRepository(db)
	members := repository.NewTenantMemberRepository(db)
	tokenRepo := &fixSuspendedResetTokenRepo{}
	memberSvc := service.NewTenantMemberService(members, nil, users, tokenRepo)
	userSvc := service.NewUserService(&config.Config{Auth: &config.AuthConfig{}},
		users, tokenRepo, nil, memberSvc, nil)
	userSvc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t07ShellSwitch{
		enabled: enabled, defaultID: 10024, platformID: 10000, role: "viewer",
	})
	return &p2A1Env{db: db, users: users, members: members, memberSvc: memberSvc, userSvc: userSvc}
}

func p2A1Router(env *p2A1Env) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	cfg := &config.Config{Tenant: &config.TenantConfig{EnableCrossTenantAccess: true}}
	h := NewTenantMemberHandler(env.memberSvc, env.userSvc)
	g := r.Group("/tenants/:id", middleware.RequirePathTenantMatch(cfg))
	g.POST("/members/create", h.CreateMemberAccount)
	return r
}

func TestP2A1CreateMemberAccountWithShellEnabled(t *testing.T) {
	cases := []struct {
		name        string
		role        types.TenantRole
		systemAdmin bool
		actorRole   types.TenantRole
	}{
		{name: "系统管理员建 viewer", role: types.TenantRoleViewer, systemAdmin: true, actorRole: types.TenantRoleOwner},
		{name: "系统管理员建 admin", role: types.TenantRoleAdmin, systemAdmin: true, actorRole: types.TenantRoleOwner},
		{name: "空间 owner 建 admin", role: types.TenantRoleAdmin, actorRole: types.TenantRoleOwner},
		{name: "空间 admin 建 viewer", role: types.TenantRoleViewer, actorRole: types.TenantRoleAdmin},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env := newP2A1Env(t, true)
			r := p2A1Router(env)
			email := "p2-a1-" + string(tc.role) + "@example.com"
			body := map[string]any{
				"username": "p2-a1-user", "email": email,
				"password": "TestPass123!", "role": string(tc.role),
			}
			w := doAccountJSON(t, r, http.MethodPost, "/tenants/10024/members/create", body,
				accountCtxOpts{
					tenantID: 10024, userID: "actor-1", role: tc.actorRole,
					systemAdmin: tc.systemAdmin,
				})
			require.Equal(t, http.StatusCreated, w.Code,
				"单租户下建号不得 409/500；body=%s", w.Body.String())

			var resp struct {
				Success bool                       `json:"success"`
				Data    types.TenantMemberResponse `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.True(t, resp.Success)
			require.Equal(t, tc.role, resp.Data.Role)
			require.Equal(t, types.TenantMemberStatusActive, resp.Data.Status)

			user, err := env.users.GetUserByEmail(context.Background(), email)
			require.NoError(t, err, "成功后账号不得被回滚删除")
			require.NotNil(t, user)

			row, err := env.members.Get(context.Background(), user.ID, 10024)
			require.NoError(t, err)
			require.NotNil(t, row)
			require.Equal(t, tc.role, row.Role, "成员角色必须是请求角色，而非登录补入的 viewer")
			require.Equal(t, types.TenantMemberStatusActive, row.Status)
		})
	}
}

func TestP2A1CreateMemberAccountRestoresUpstreamSemanticsWhenDisabled(t *testing.T) {
	env := newP2A1Env(t, false)
	r := p2A1Router(env)
	email := "p2-a1-disabled@example.com"
	body := map[string]any{
		"username": "p2-a1-disabled", "email": email,
		"password": "TestPass123!", "role": "admin",
	}
	w := doAccountJSON(t, r, http.MethodPost, "/tenants/10024/members/create", body,
		accountCtxOpts{tenantID: 10024, userID: "actor-2", role: types.TenantRoleOwner})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	user, err := env.users.GetUserByEmail(context.Background(), email)
	require.NoError(t, err)
	require.NotNil(t, user)
	row, err := env.members.Get(context.Background(), user.ID, 10024)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
}

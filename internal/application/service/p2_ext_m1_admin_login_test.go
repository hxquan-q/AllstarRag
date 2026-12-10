package service

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：M1 后端。
//
// 用户 2026-12-04 Q2 决策（D56 修订后）：系统管理员在 10024 完全没有成员行时，
// 登录自动加入默认空间；D56 进一步规定默认空间**没有 owner** 时由第一个登录
// 的系统管理员成为 owner，已有 owner 时新加入者为 admin。密码登录、OIDC、
// refresh 三处口径一致；已有软删/suspended/invited 行照旧不复活；普通用户仍
// viewer；外壳关闭恢复旧行为。
//
// 预期红：
//   - M1-BE-1 密码登录：系统管理员无行、无 owner → 当前自动加入 admin（期望 owner）；
//   - M1-BE-2 OIDC 登录：同上；
//   - M1-BE-3 refresh/重新签发：无 active 行仍受限（守卫）；已有 active admin
//     行且默认空间无 owner 时与登录同口径提升为 owner；登录补成员后重新签发
//     保留 10024 与成员角色。
// 守卫：普通用户 viewer、软删/suspended/invited 不复活、关闭外壳旧行为。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// seedDeleted 给 t08MemberService 补一条软删成员行（默认空间「完全不复活」
// 的守卫需要 DeletedAt 有效）。
func (m *t08MemberService) seedDeleted(
	userID string, tenantID uint64, role types.TenantRole, status types.TenantMemberStatus,
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status,
		JoinedAt:  time.Now(),
		DeletedAt: gorm.DeletedAt{Time: time.Now(), Valid: true},
	}
}

func p2ExtSystemAdmin(user *types.User) {
	user.IsSystemAdmin = true
	user.CanAccessAllTenants = true
}

// M1-BE-1（预期红）：密码登录路径，系统管理员在 10024 无任何行、无 owner
// → owner（D56 首个登录的系统管理员）。
func TestP2ExtM1BE1SystemAdminPasswordLoginJoinsOwnerWhenNoOwner(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p2-ext-m1-be1@example.com", p2ExtSystemAdmin)

	resp, err := env.svc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.ActiveTenant)
	require.Equal(t, t08DefaultTenant, resp.ActiveTenant.ID)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, t08DefaultTenant, resp.Memberships[0].TenantID)
	require.Equal(t, types.TenantRoleOwner, resp.Memberships[0].Role,
		"无 owner 时首个登录的系统管理员必须成为默认空间 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// newP2ExtOIDCEnv 与 newT08Env 同构，但注入 OIDC 配置。
func newP2ExtOIDCEnv(t *testing.T, oidc *config.OIDCAuthConfig) *t08Env {
	t.Helper()
	env := &t08Env{
		users:   newYZJT03UserRepo(),
		members: newT08MemberService(),
		tenants: newT08TenantService(t08DefaultTenant, t08PlatformTenant, t08OtherTenant),
		tokens:  &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}},
	}
	env.svc = NewUserService(
		&config.Config{Auth: &config.AuthConfig{}, OIDCAuth: oidc},
		env.users, env.tokens, env.tenants, env.members, nil,
	)
	env.svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: true})
	return env
}

// p2ExtOIDCServer 起一个最小 OIDC 提供方：token + userinfo。
func p2ExtOIDCServer(t *testing.T, email string) *config.OIDCAuthConfig {
	t.Helper()
	withOIDCSSRFWhitelist(t, "127.0.0.1")
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"access_token": "p2-ext-access", "token_type": "Bearer",
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"email": email, "name": "p2-ext-oidc-admin",
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &config.OIDCAuthConfig{
		Enable:                true,
		IssuerURL:             "https://idp.example",
		ClientID:              "p2-ext-client",
		ClientSecret:          "p2-ext-secret",
		AuthorizationEndpoint: server.URL + "/authorize",
		TokenEndpoint:         server.URL + "/token",
		UserInfoEndpoint:      server.URL + "/userinfo",
		JwksURI:               server.URL + "/keys",
		UserInfoMapping:       &config.OIDCUserInfoMapping{Username: "name", Email: "email"},
	}
}

// M1-BE-2（预期红）：OIDC 登录路径，系统管理员无行、无 owner → owner。
func TestP2ExtM1BE2SystemAdminOIDCLoginJoinsOwnerWhenNoOwner(t *testing.T) {
	cfg := p2ExtOIDCServer(t, "p2-ext-m1-be2@example.com")
	env := newP2ExtOIDCEnv(t, cfg)
	user := env.seedUser(t, "p2-ext-m1-be2@example.com", p2ExtSystemAdmin)

	resp, err := env.svc.LoginWithOIDC(
		context.Background(), "p2-ext-code", "http://localhost/callback",
		types.TenantProvisioningJoinDefault)
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	require.NotNil(t, resp.Tenant)
	require.Equal(t, t08DefaultTenant, resp.Tenant.ID)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleOwner, resp.Memberships[0].Role,
		"OIDC 路径同样按 D56：无 owner 时首个系统管理员成为 owner")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role)
	require.Equal(t, types.TenantMemberStatusActive, row.Status)
}

// M1-BE-3a（守卫，预期绿）：refresh/重新签发不补成员，无 active 行保持受限。
func TestP2ExtM1BE3RefreshKeepsRestrictedWithoutActiveRow(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "p2-ext-m1-be3-a@example.com", p2ExtSystemAdmin)

	svc := env.svc.(*userService)
	require.Equal(t, uint64(0), svc.resolveLoginTenantID(ctx, user),
		"无 active 成员行时 refresh/重新签发必须保持受限（tenant_id=0）")
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant),
		"refresh 不得悄悄创建成员行")

	_, _, err := env.svc.GenerateTokens(ctx, user)
	require.NoError(t, err)
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant),
		"GenerateTokens 不得悄悄创建成员行")
}

// M1-BE-3b（预期红）：登录自动补 owner 后，refresh/重新签发保留 10024，
// 且成员角色仍是 owner。refresh 与登录同口径：已有 active admin 行且默认
// 空间无 owner 时同样提升为 owner（2026-12-09 C3-OWNER-RULE，见
// TestP3D56RefreshPromotesExistingAdmin）；本用例先登录成为 owner，refresh
// 只延续该行。
func TestP2ExtM1BE3bRefreshRetainsOwnerAfterLogin(t *testing.T) {
	ctx := context.Background()
	env := newT08Env(true)
	user := env.seedUser(t, "p2-ext-m1-be3-b@example.com", p2ExtSystemAdmin)

	resp, err := env.svc.Login(ctx, &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleOwner, row.Role,
		"无 owner 时登录自动加入必须是 owner，refresh 才能延续主管理员身份")

	svc := env.svc.(*userService)
	require.Equal(t, t08DefaultTenant, svc.resolveLoginTenantID(ctx, user),
		"已有 active owner 行时 refresh 必须继续落 10024")
	require.Equal(t, types.TenantRoleOwner,
		env.members.get(user.ID, t08DefaultTenant).Role)
}

// M1 守卫：普通用户无行仍是 viewer。
func TestP2ExtM1GuardOrdinaryUserJoinsViewer(t *testing.T) {
	env := newT08Env(true)
	user := env.seedUser(t, "p2-ext-m1-guard-viewer@example.com", nil)

	resp, err := env.svc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleViewer, resp.Memberships[0].Role)
	require.Equal(t, types.TenantRoleViewer, env.members.get(user.ID, t08DefaultTenant).Role)
}

// M1 守卫：系统管理员已有 suspended/invited/软删行时照旧不复活，受限会话。
func TestP2ExtM1GuardSystemAdminExistingRowsNotRevived(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		status  types.TenantMemberStatus
		deleted bool
	}{
		{name: "suspended", status: types.TenantMemberStatusSuspended},
		{name: "invited", status: types.TenantMemberStatusInvited},
		{name: "soft-deleted", status: types.TenantMemberStatusActive, deleted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newT08Env(true)
			user := env.seedUser(t, "p2-ext-m1-guard-"+tc.name+"@example.com", p2ExtSystemAdmin)
			if tc.deleted {
				env.members.seedDeleted(user.ID, t08DefaultTenant,
					types.TenantRoleViewer, tc.status)
			} else {
				env.members.seed(user.ID, t08DefaultTenant, types.TenantRoleViewer, tc.status)
			}

			resp, err := env.svc.Login(ctx, &types.LoginRequest{
				Email: user.Email, Password: t08Password,
			})
			require.NoError(t, err)
			require.True(t, resp.Success, resp.Message)
			require.Empty(t, resp.Memberships,
				"已有非 active（含软删）行时系统管理员也必须保持受限，不得复活")
			join, _, _ := env.members.counts()
			require.Zero(t, join, "不得为已有非 active 行补成员")

			row := env.members.get(user.ID, t08DefaultTenant)
			require.NotNil(t, row)
			require.Equal(t, tc.status, row.Status, "原有状态不得被改写")
			require.Equal(t, tc.deleted, row.DeletedAt.Valid, "软删状态不得被复活")
			require.Equal(t, types.TenantRoleViewer, row.Role, "原有角色不得被改写")
		})
	}
}

// M1 守卫：外壳关闭时系统管理员无行保持旧行为（不自动加入 10024）。
func TestP2ExtM1GuardDisabledShellKeepsLegacy(t *testing.T) {
	env := newT08Env(false)
	user := env.seedUser(t, "p2-ext-m1-guard-off@example.com", p2ExtSystemAdmin)

	resp, err := env.svc.Login(context.Background(), &types.LoginRequest{
		Email: user.Email, Password: t08Password,
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	join, _, _ := env.members.counts()
	require.Zero(t, join, "关闭外壳后不得自动加入 10024")
	require.Nil(t, env.members.get(user.ID, t08DefaultTenant))
}

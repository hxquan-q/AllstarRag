package handler

// P2 T08 票级验收（handler 层，非 TDD，A10 拆分）：登录 / me / 切换 /
// 建空间 / owner-provision / 租户列表。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 3. 登录/切换：can_create_tenant=false；切到非 10024 一律 403
// ---------------------------------------------------------------------------

type t08AuthUserService struct {
	interfaces.UserService
	user        *types.User
	memberships []types.Membership
	switchCalls int
}

func (s *t08AuthUserService) Login(context.Context, *types.LoginRequest) (*types.LoginResponse, error) {
	return &types.LoginResponse{
		Success:      true,
		User:         s.user,
		ActiveTenant: &types.Tenant{ID: 10024, Name: "space-10024"},
		Memberships:  s.memberships,
		Token:        "access",
		RefreshToken: "refresh",
	}, nil
}

func (s *t08AuthUserService) GetCurrentUser(context.Context) (*types.User, error) {
	return s.user, nil
}

func (s *t08AuthUserService) SwitchTenant(
	_ context.Context, user *types.User, target uint64, _ string,
) (*types.LoginResponse, error) {
	s.switchCalls++
	return &types.LoginResponse{
		Success:      true,
		User:         user,
		ActiveTenant: &types.Tenant{ID: target, Name: fmt.Sprintf("space-%d", target)},
		Memberships:  []types.Membership{{TenantID: target, TenantName: fmt.Sprintf("space-%d", target)}},
		Token:        "access",
		RefreshToken: "refresh",
	}, nil
}

func (s *t08AuthUserService) BuildLoginMemberships(
	context.Context, *types.User, *types.Tenant,
) []types.Membership {
	return s.memberships
}

func TestT08LoginDisablesCanCreateTenant(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			user := &types.User{
				ID: "t08-login-user", Email: "t08-login@example.com",
				IsSystemAdmin: true, CanAccessAllTenants: true,
				Preferences: types.UserPreferences{},
			}
			us := &t08AuthUserService{
				user: user,
				memberships: []types.Membership{{
					TenantID: 10024, TenantName: "space-10024", Role: types.TenantRoleViewer,
				}},
			}
			h := &AuthHandler{
				configInfo:       &config.Config{Tenant: &config.TenantConfig{EnableCrossTenantAccess: true}},
				userService:      us,
				systemSettingSvc: &tenantPolicySettingService{enabled: true},
			}
			h.singleTenant = t07ShellSwitch{enabled: enabled, defaultID: 10024, platformID: 10000, role: "viewer"}

			r := t08Router(func(r *gin.Engine) { r.POST("/auth/login", h.Login) })
			w := t08JSONRequest(t, r, http.MethodPost, "/auth/login",
				`{"email":"t08-login@example.com","password":"secret"}`)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())

			var payload struct {
				Memberships  []types.Membership `json:"memberships"`
				Capabilities struct {
					CanCreateTenant *bool `json:"can_create_tenant"`
				} `json:"capabilities"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
			require.NotNil(t, payload.Capabilities.CanCreateTenant)
			if enabled {
				require.False(t, *payload.Capabilities.CanCreateTenant,
					"单租户开启时系统管理员也不得建空间")
			} else {
				require.True(t, *payload.Capabilities.CanCreateTenant, "关闭外壳恢复上游能力投影")
			}
			require.Len(t, payload.Memberships, 1)
			require.Equal(t, uint64(10024), payload.Memberships[0].TenantID)
		})
	}
}

func TestT08SwitchTenantRejectsNonDefault(t *testing.T) {
	roles := []struct {
		name        string
		systemAdmin bool
	}{
		{"owner", false}, {"admin", false}, {"viewer", false}, {"system_admin", true},
	}
	for _, role := range roles {
		role := role
		t.Run(role.name, func(t *testing.T) {
			user := &types.User{
				ID: "switch-" + role.name, TenantID: 10024,
				IsSystemAdmin: role.systemAdmin, CanAccessAllTenants: role.systemAdmin,
			}
			us := &t08AuthUserService{user: user, memberships: []types.Membership{{TenantID: 10024}}}
			h := &AuthHandler{userService: us}
			h.singleTenant = t08EnabledShell()
			r := t08Router(func(r *gin.Engine) { r.POST("/auth/switch-tenant", h.SwitchTenant) })

			w := t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":42}`)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Zero(t, us.switchCalls, "非默认空间不得调用切换服务")

			w = t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":10024}`)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, 1, us.switchCalls, "切到默认空间必须幂等放行")
		})
	}

	t.Run("关闭外壳恢复上游切换", func(t *testing.T) {
		user := &types.User{ID: "switch-off", TenantID: 10024}
		us := &t08AuthUserService{user: user, memberships: []types.Membership{{TenantID: 10024}}}
		h := &AuthHandler{userService: us}
		h.singleTenant = t08DisabledShell()
		r := t08Router(func(r *gin.Engine) { r.POST("/auth/switch-tenant", h.SwitchTenant) })
		w := t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":42}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, 1, us.switchCalls)
	})
}

func TestT08AuthMeKeepsCrossTenantFlagButFiltersMemberships(t *testing.T) {
	user := &types.User{
		ID: "t08-me", Email: "t08-me@example.com", TenantID: 10024,
		IsSystemAdmin: true, CanAccessAllTenants: true,
		Preferences: types.UserPreferences{},
	}
	us := &t08AuthUserService{
		user:        user,
		memberships: []types.Membership{{TenantID: 10024, TenantName: "space-10024", Role: types.TenantRoleViewer}},
	}
	h := &AuthHandler{
		configInfo:       &config.Config{Tenant: &config.TenantConfig{EnableCrossTenantAccess: true}},
		userService:      us,
		tenantService:    t08TenantNameService{},
		systemSettingSvc: &tenantPolicySettingService{enabled: true},
	}
	h.singleTenant = t08EnabledShell()
	r := t08Router(func(r *gin.Engine) { r.GET("/auth/me", h.GetCurrentUser) })

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10024))
	w := t08JSONRequestCtx(ctx, t, r, http.MethodGet, "/auth/me", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var payload struct {
		Data struct {
			User struct {
				CanAccessAllTenants bool `json:"can_access_all_tenants"`
			} `json:"user"`
			Memberships  []types.Membership `json:"memberships"`
			Capabilities struct {
				CanCreateTenant *bool `json:"can_create_tenant"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	require.True(t, payload.Data.User.CanAccessAllTenants, "系统管理员跨空间能力位必须保留")
	require.Len(t, payload.Data.Memberships, 1)
	require.Equal(t, uint64(10024), payload.Data.Memberships[0].TenantID)
	require.NotNil(t, payload.Data.Capabilities.CanCreateTenant)
	require.False(t, *payload.Data.Capabilities.CanCreateTenant)
}

// ---------------------------------------------------------------------------
// 4. 建空间：POST /tenants 对所有角色 403；owner.provision 403；关闭恢复
// ---------------------------------------------------------------------------

func TestT08CreateTenantForbiddenForAllRoles(t *testing.T) {
	roles := []struct {
		name        string
		role        types.TenantRole
		systemAdmin bool
	}{
		{"owner", types.TenantRoleOwner, false},
		{"admin", types.TenantRoleAdmin, false},
		{"viewer", types.TenantRoleViewer, false},
		{"system_admin", types.TenantRoleOwner, true},
	}
	for _, tc := range roles {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			user := &types.User{ID: "ct-" + tc.name, TenantID: 1, IsSystemAdmin: tc.systemAdmin}
			h, tenants := t11CreateTenantHandler(user, true)
			h.singleTenant = t08EnabledShell()
			r := t11NewCreateTenantRouter(h, tc.role, tc.systemAdmin)
			w := t11PostTenant(t, r, `{"name":"should-not-exist"}`)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Zero(t, tenants.createCalls, "单租户开启时任何角色都不得创建空间")
		})
	}

	t.Run("关闭外壳恢复系统管理员建空间", func(t *testing.T) {
		user := &types.User{ID: "ct-off", TenantID: 1, IsSystemAdmin: true}
		h, tenants := t11CreateTenantHandler(user, false)
		h.singleTenant = t08DisabledShell()
		r := t11NewCreateTenantRouter(h, types.TenantRoleOwner, true)
		w := t11PostTenant(t, r, `{"name":"restored"}`)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.Equal(t, 1, tenants.createCalls)
	})
}

type t08OwnerService struct {
	interfaces.UserManagementService
	calls int
}

func (s *t08OwnerService) ProvisionOwnerSpace(
	_ context.Context, _, spaceName string,
) (*types.Tenant, error) {
	s.calls++
	return &types.Tenant{ID: 30001, Name: spaceName}, nil
}

func TestT08OwnerProvisionBlocked(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			svc := &t08OwnerService{}
			h := &OwnerManagementHandler{userManagementService: svc}
			var shell interfaces.SingleTenantService = t08EnabledShell()
			if !enabled {
				shell = t08DisabledShell()
			}
			h.WithSingleTenantService(shell)
			r := t08Router(func(r *gin.Engine) {
				r.POST("/system/admin/users/:user_id/owner-space", h.ProvisionOwnerSpace)
			})
			w := t08JSONRequest(t, r, http.MethodPost,
				"/system/admin/users/target-user/owner-space", `{}`)
			if enabled {
				require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				require.Zero(t, svc.calls, "单租户开启时不得产生新空间")
			} else {
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Equal(t, 1, svc.calls)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 5. 租户列表：enabled 隐藏 10000，关闭恢复
// ---------------------------------------------------------------------------

type t08TenantListService struct {
	interfaces.TenantService
	all    []*types.Tenant
	search []*types.Tenant
	total  int64
}

func (s *t08TenantListService) ListAllTenants(context.Context) ([]*types.Tenant, error) {
	return s.all, nil
}

func (s *t08TenantListService) SearchTenants(
	_ context.Context, _ string, _ uint64, _, _ int,
) ([]*types.Tenant, int64, error) {
	return s.search, s.total, nil
}

// SearchTenantsExcluding 模拟生产查询层排除：单租户开启时 handler 必须走
// 这条真实路径（不再依赖已删除的 handler 回退）。
func (s *t08TenantListService) SearchTenantsExcluding(
	_ context.Context, _ string, _, excludeID uint64, _, _ int,
) ([]*types.Tenant, int64, error) {
	items := make([]*types.Tenant, 0, len(s.search))
	for _, tenant := range s.search {
		if tenant == nil || tenant.ID == excludeID {
			continue
		}
		items = append(items, tenant)
	}
	total := s.total
	if total > 0 {
		for _, tenant := range s.all {
			if tenant != nil && tenant.ID == excludeID {
				total--
				break
			}
		}
	}
	return items, total, nil
}

type t08TenantListPayload struct {
	Success bool `json:"success"`
	Data    struct {
		Items []struct {
			ID uint64 `json:"id"`
		} `json:"items"`
		Total int64 `json:"total"`
	} `json:"data"`
}

func TestT08TenantListsHidePlatformSpace(t *testing.T) {
	tenants := []*types.Tenant{
		{ID: 10000, Name: "platform", Status: "active"},
		{ID: 10024, Name: "default", Status: "active"},
	}
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			svc := &t08TenantListService{
				all: tenants, search: tenants, total: 2,
			}
			h := &TenantHandler{service: svc}
			if enabled {
				h.singleTenant = t08EnabledShell()
			} else {
				h.singleTenant = t08DisabledShell()
			}
			r := t08Router(func(r *gin.Engine) {
				r.GET("/tenants/all", h.ListAllTenants)
				r.GET("/tenants/search", h.SearchTenants)
			})

			w := t08JSONRequest(t, r, http.MethodGet, "/tenants/all", "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var all t08TenantListPayload
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &all))
			allIDs := make([]uint64, 0, len(all.Data.Items))
			for _, item := range all.Data.Items {
				allIDs = append(allIDs, item.ID)
			}
			wantAll := []uint64{10000, 10024}
			if enabled {
				wantAll = []uint64{10024}
			}
			require.Equal(t, wantAll, allIDs)

			w = t08JSONRequest(t, r, http.MethodGet, "/tenants/search?keyword=x", "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var search t08TenantListPayload
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &search))
			searchIDs := make([]uint64, 0, len(search.Data.Items))
			for _, item := range search.Data.Items {
				searchIDs = append(searchIDs, item.ID)
			}
			if enabled {
				require.Equal(t, []uint64{10024}, searchIDs)
				require.Equal(t, int64(1), search.Data.Total, "命中当前页时 total 同步修正")
			} else {
				require.Equal(t, []uint64{10000, 10024}, searchIDs)
				require.Equal(t, int64(2), search.Data.Total)
			}

			if enabled {
				w = t08JSONRequest(t, r, http.MethodGet, "/tenants/search?tenant_id=10000", "")
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				var exact t08TenantListPayload
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &exact))
				require.Empty(t, exact.Data.Items, "显式搜索平台空间必须为空")
				require.Zero(t, exact.Data.Total)
			}
		})
	}
}

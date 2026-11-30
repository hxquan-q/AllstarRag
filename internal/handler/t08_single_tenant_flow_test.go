package handler

// P2 T08 票级验收（handler 层，非 TDD）：注册/登录/切换/建空间/租户列表与
// D41 调用点。断言均为 HTTP/返回体行为；D41 另加 AST 守卫，防止后续把绑定
// 过滤塞进读外壳开关的 if 里。
//
// 复用既有夹具：t07ShellSwitch、t11CreateTenantHandler、cp3HistoricUser、
// cp3BindingHandler、cp3Serve、requireCP3FilteredBindings、errorCapture。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func t08EnabledShell() t07ShellSwitch {
	return t07ShellSwitch{enabled: true, defaultID: 10024, platformID: 10000, role: "viewer"}
}

func t08DisabledShell() t07ShellSwitch {
	return t07ShellSwitch{enabled: false, defaultID: 10024, platformID: 10000, role: "viewer"}
}

func t08JSONRequest(
	t *testing.T, r http.Handler, method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return t08JSONRequestCtx(context.Background(), t, r, method, path, body)
}

func t08JSONRequestCtx(
	ctx context.Context, t *testing.T, r http.Handler, method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func t08Router(reg func(*gin.Engine), handlers ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	for _, h := range handlers {
		r.Use(h)
	}
	reg(r)
	return r
}

// ---------------------------------------------------------------------------
// 1. 注册：enabled 强制 join_default，registration_mode 原限制不变
// ---------------------------------------------------------------------------

func TestT08RegisterForcesJoinDefaultAndKeepsModeLimit(t *testing.T) {
	cases := []struct {
		name        string
		mode        string
		defaultMode string
		attach      bool
		enabled     bool
		wantStatus  int
		wantMode    types.TenantProvisioningMode
		wantCalled  bool
	}{
		{
			name: "self_serve + enabled 强制 join_default", mode: config.AuthRegistrationModeSelfServe,
			defaultMode: config.AuthDefaultTenantModeCreatePersonal,
			attach:      true, enabled: true, wantStatus: http.StatusCreated,
			wantMode: types.TenantProvisioningJoinDefault, wantCalled: true,
		},
		{
			name: "default_tenant_mode=tenantless 也被覆盖", mode: config.AuthRegistrationModeSelfServe,
			defaultMode: config.AuthDefaultTenantModeTenantless,
			attach:      true, enabled: true, wantStatus: http.StatusCreated,
			wantMode: types.TenantProvisioningJoinDefault, wantCalled: true,
		},
		{
			name: "invite_only 原限制不变（enabled 也 403）", mode: config.AuthRegistrationModeInviteOnly,
			defaultMode: config.AuthDefaultTenantModeCreatePersonal,
			attach:      true, enabled: true, wantStatus: http.StatusForbidden, wantCalled: false,
		},
		{
			name: "关闭外壳恢复 create_personal", mode: config.AuthRegistrationModeSelfServe,
			defaultMode: config.AuthDefaultTenantModeCreatePersonal,
			attach:      true, enabled: false, wantStatus: http.StatusCreated,
			wantMode: types.TenantProvisioningCreatePersonal, wantCalled: true,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			us := &stubRegisterUserService{
				register: func(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
					calls++
					require.Equal(t, tc.wantMode, req.TenantProvisioning)
					return &types.User{ID: "u-t08", TenantID: 10024}, nil
				},
			}
			h := &AuthHandler{
				configInfo: &config.Config{Auth: &config.AuthConfig{
					RegistrationMode:  tc.mode,
					DefaultTenantMode: tc.defaultMode,
				}},
				userService: us,
			}
			if tc.attach {
				h.singleTenant = t07ShellSwitch{
					enabled: tc.enabled, defaultID: 10024, platformID: 10000, role: "viewer",
				}
			}
			w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			require.Equal(t, tc.wantCalled, calls > 0, "registration_mode 限制必须保持不变")
		})
	}
}

// ---------------------------------------------------------------------------
// 2. 邀请注册：10024 保留角色；其他空间强制 10024 viewer
// ---------------------------------------------------------------------------

type t08InviteUserService struct {
	interfaces.UserService
	updatedTenants []uint64
	user           *types.User
}

func (s *t08InviteUserService) GetUserByEmail(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *t08InviteUserService) Register(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
	user := *s.user
	user.Username = req.Username
	user.Email = req.Email
	return &user, nil
}

func (s *t08InviteUserService) UpdateUser(_ context.Context, user *types.User) error {
	s.updatedTenants = append(s.updatedTenants, user.TenantID)
	return nil
}

func (s *t08InviteUserService) DeleteUser(context.Context, string) error { return nil }

func (s *t08InviteUserService) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "access", "refresh", nil
}

type t08InvitationService struct {
	interfaces.TenantInvitationService
	inv         *types.TenantInvitation
	acceptCalls int
}

func (s *t08InvitationService) LookupByToken(context.Context, string) (*types.TenantInvitation, error) {
	return s.inv, nil
}

func (s *t08InvitationService) AcceptByToken(context.Context, string, string) (*types.TenantMember, error) {
	s.acceptCalls++
	return &types.TenantMember{TenantID: s.inv.TenantID, Role: s.inv.Role}, nil
}

func (s *t08InvitationService) ReserveRegistrationQuota(context.Context, uint64) error { return nil }

func (s *t08InvitationService) ReleaseRegistrationQuota(context.Context, uint64) error { return nil }

type t08MemberAdd struct {
	userID   string
	tenantID uint64
	role     types.TenantRole
}

type t08HandlerMemberService struct {
	interfaces.TenantMemberService
	adds []t08MemberAdd
}

func (m *t08HandlerMemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	m.adds = append(m.adds, t08MemberAdd{userID: userID, tenantID: tenantID, role: role})
	return &types.TenantMember{UserID: userID, TenantID: tenantID, Role: role}, nil
}

type t08TenantNameService struct {
	interfaces.TenantService
}

func (s t08TenantNameService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: fmt.Sprintf("space-%d", id), Status: "active"}, nil
}

func t08InviteHandler(
	t *testing.T, invTenant uint64, invRole types.TenantRole, enabled bool,
) (*AuthHandler, *t08InviteUserService, *t08InvitationService, *t08HandlerMemberService) {
	t.Helper()
	users := &t08InviteUserService{
		user: &types.User{
			ID: "invite-user-t08",
			Preferences: types.UserPreferences{
				BoundAgentIDsByTenant: map[string][]string{"tips": {"x"}},
			},
		},
	}
	invites := &t08InvitationService{inv: &types.TenantInvitation{
		ID: 1, TenantID: invTenant, Role: invRole,
	}}
	members := &t08HandlerMemberService{}
	h := &AuthHandler{
		configInfo: &config.Config{Auth: &config.AuthConfig{
			RegistrationMode: config.AuthRegistrationModeSelfServe,
		}},
		userService:        users,
		invitationSvc:      invites,
		memberService:      members,
		tenantService:      t08TenantNameService{},
		customAgentService: &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{}},
		disabledAgentRepo:  &bindingDisabledRepo{byTenant: map[uint64][]string{}},
	}
	h.singleTenant = t07ShellSwitch{enabled: enabled, defaultID: 10024, platformID: 10000, role: "viewer"}
	return h, users, invites, members
}

func t08PostInvite(t *testing.T, h *AuthHandler) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)
	body := `{"token":"t08-invite","email":"invite-t08@example.com","username":"invite-t08","password":"supersecret1"}`
	return t08JSONRequest(t, r, http.MethodPost, "/auth/register-by-invite", body, nil)
}

type t08InviteResponse struct {
	Success      bool `json:"success"`
	ActiveTenant struct {
		ID uint64 `json:"id"`
	} `json:"active_tenant"`
	Memberships []types.Membership `json:"memberships"`
	User        struct {
		TenantID uint64 `json:"tenant_id"`
	} `json:"user"`
}

func TestT08InviteRegistrationTargetsDefaultSpace(t *testing.T) {
	t.Run("邀请租户=10024：保留邀请角色", func(t *testing.T) {
		h, users, invites, members := t08InviteHandler(t, 10024, types.TenantRoleAdmin, true)
		w := t08PostInvite(t, h)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		var payload t08InviteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
		require.Equal(t, uint64(10024), payload.ActiveTenant.ID)
		require.Len(t, payload.Memberships, 1)
		require.Equal(t, types.TenantRoleAdmin, payload.Memberships[0].Role, "默认空间邀请必须保留原角色")
		require.Equal(t, uint64(10024), payload.User.TenantID)
		require.Equal(t, 1, invites.acceptCalls)
		require.Empty(t, members.adds, "默认空间邀请走 AcceptByToken，不再补写成员")
		require.Equal(t, []uint64{10024}, users.updatedTenants)
	})

	t.Run("邀请租户≠10024：强制 10024 viewer，不写旧租户成员", func(t *testing.T) {
		h, users, invites, members := t08InviteHandler(t, 42, types.TenantRoleOwner, true)
		w := t08PostInvite(t, h)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		var payload t08InviteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
		require.Equal(t, uint64(10024), payload.ActiveTenant.ID)
		require.Len(t, payload.Memberships, 1)
		require.Equal(t, uint64(10024), payload.Memberships[0].TenantID)
		require.Equal(t, types.TenantRoleViewer, payload.Memberships[0].Role,
			"旧空间的 owner 角色不得带进默认空间")
		require.Equal(t, uint64(10024), payload.User.TenantID)
		require.Zero(t, invites.acceptCalls, "强制改投时不得接受旧邀请")
		require.Len(t, members.adds, 1)
		require.Equal(t, uint64(10024), members.adds[0].tenantID)
		require.Equal(t, types.TenantRoleViewer, members.adds[0].role)
		require.Equal(t, []uint64{10024}, users.updatedTenants)
	})

	t.Run("关闭外壳：保留邀请租户与原角色", func(t *testing.T) {
		h, _, invites, members := t08InviteHandler(t, 42, types.TenantRoleOwner, false)
		w := t08PostInvite(t, h)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		var payload t08InviteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
		require.Equal(t, uint64(42), payload.ActiveTenant.ID)
		require.Equal(t, types.TenantRoleOwner, payload.Memberships[0].Role)
		require.Equal(t, 1, invites.acceptCalls)
		require.Empty(t, members.adds)
	})
}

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
				`{"email":"t08-login@example.com","password":"secret"}`, nil)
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

			w := t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":42}`, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Zero(t, us.switchCalls, "非默认空间不得调用切换服务")

			w = t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":10024}`, nil)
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
		w := t08JSONRequest(t, r, http.MethodPost, "/auth/switch-tenant", `{"tenant_id":42}`, nil)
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
				"/system/admin/users/target-user/owner-space", `{}`, nil)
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

			w := t08JSONRequest(t, r, http.MethodGet, "/tenants/all", "", nil)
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

			w = t08JSONRequest(t, r, http.MethodGet, "/tenants/search?keyword=x", "", nil)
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
				w = t08JSONRequest(t, r, http.MethodGet, "/tenants/search?tenant_id=10000", "", nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				var exact t08TenantListPayload
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &exact))
				require.Empty(t, exact.Data.Items, "显式搜索平台空间必须为空")
				require.Zero(t, exact.Data.Total)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 6. D41 调用点：enabled=false 时六个出口的 bound_agent_ids 仍被过滤
// ---------------------------------------------------------------------------

func TestT08D41BindingFilterStillRunsWhenShellDisabled(t *testing.T) {
	shells := []struct {
		name   string
		attach bool
		shell  t07ShellSwitch
	}{
		{"unwired", false, t07ShellSwitch{}},
		{"enabled=false", true, t08DisabledShell()},
		{"enabled=true", true, t08EnabledShell()},
	}
	for _, sc := range shells {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			t.Run("login", func(t *testing.T) {
				user := cp3HistoricUser()
				h := cp3BindingHandler(t, user)
				h.userService = &cp3BindingUserService{
					user: user, activeTenant: cp3FilterTenant,
					loginResp: &types.LoginResponse{
						Success: true, User: user,
						ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
					},
				}
				if sc.attach {
					h.singleTenant = sc.shell
				}
				w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodPost, "/auth/login",
					`{"email":"t08-d41@example.com","password":"secret"}`, nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
			})

			t.Run("auth-me", func(t *testing.T) {
				user := cp3HistoricUser()
				h := cp3BindingHandler(t, user)
				if sc.attach {
					h.singleTenant = sc.shell
				}
				w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/me", "", nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), true))
			})

			t.Run("validate", func(t *testing.T) {
				user := cp3HistoricUser()
				h := cp3BindingHandler(t, user)
				if sc.attach {
					h.singleTenant = sc.shell
				}
				w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/validate", "", nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
			})

			// 单租户开启时切到非默认空间会被 T08 拦截（403），D41 的
			// 「开关关闭仍过滤」只在 unwired / enabled=false 下验证切换出口；
			// 开启态的行为由 TestT08SwitchTenantRejectsNonDefault 覆盖。
			if !sc.attach || !sc.shell.enabled {
				t.Run("switch-tenant", func(t *testing.T) {
					user := cp3HistoricUser()
					h := cp3BindingHandler(t, user)
					h.userService = &cp3BindingUserService{
						user: user, activeTenant: cp3FilterTenant,
						switchResp: &types.LoginResponse{
							Success: true, User: user,
							ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
						},
					}
					if sc.attach {
						h.singleTenant = sc.shell
					}
					w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodPost, "/auth/switch-tenant",
						`{"tenant_id":7}`, nil)
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
				})
			}
		})
	}
}

// t08OIDCHandler 按 cp3R2M5 的装配复刻 OIDC 回调出口，额外挂外壳开关。
func t08OIDCHandler(t *testing.T, user *types.User, attach bool, shell t07ShellSwitch) *AuthHandler {
	t.Helper()
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	svc := &cp3R2OIDCUserService{resp: &types.OIDCCallbackResponse{
		Success: true, User: user,
		Tenant:       &types.Tenant{ID: cp3FilterTenant},
		Memberships:  []types.Membership{{TenantID: cp3FilterTenant, Role: types.TenantRoleViewer}},
		Token:        "token",
		RefreshToken: "refresh",
	}}
	agents := &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
		cp3FilterTenant: {
			"agent-allowed":  {ID: "agent-allowed", TenantID: cp3FilterTenant},
			"agent-disabled": {ID: "agent-disabled", TenantID: cp3FilterTenant},
		},
	}}
	h := &AuthHandler{
		userService:        svc,
		configInfo:         &config.Config{Tenant: &config.TenantConfig{}},
		customAgentService: agents,
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{
			cp3FilterTenant: {"agent-disabled"},
		}},
	}
	if attach {
		h.singleTenant = shell
	}
	return h
}

func TestT08D41OIDCCallbackStillFiltersWhenShellDisabled(t *testing.T) {
	user := &types.User{
		ID: "t08-oidc-d41",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": {
					types.BuiltinQuickAnswerID, types.BuiltinWikiFixerID,
					"agent-allowed", "agent-disabled", "agent-secret",
				},
				"8": {"other-tenant-agent"},
			},
		},
	}
	h := t08OIDCHandler(t, user, true, t08DisabledShell())

	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce: "t08-nonce", RedirectURI: "/", IssuedAt: time.Now().Unix(),
	})
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(access.WithKBReadACL(c.Request.Context(), cp3R2ViewerACL{
			agentIDs: []string{"agent-allowed", "agent-disabled", "agent-secret"},
		}))
		c.Next()
	})
	r.GET("/auth/oidc/callback", h.OIDCRedirectCallback)

	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=abc&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcNonceCookieName, Value: "t08-nonce"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	const marker = "#oidc_result="
	idx := strings.Index(loc, marker)
	require.GreaterOrEqual(t, idx, 0, loc)
	raw, err := base64.RawURLEncoding.DecodeString(loc[idx+len(marker):])
	require.NoError(t, err)

	var payload struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	prefs := payload.User.Preferences.BoundAgentIDsByTenant
	require.Contains(t, prefs["7"], types.BuiltinQuickAnswerID)
	require.Contains(t, prefs["7"], "agent-allowed")
	for _, drop := range []string{
		types.BuiltinWikiFixerID, "agent-disabled", "agent-secret",
	} {
		require.NotContains(t, prefs["7"], drop, "OIDC 出口在关闭外壳时仍必须过滤 %s", drop)
	}
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

type t08YunzhijiaLoginService struct {
	interfaces.YunzhijiaLoginService
	resp *types.LoginResponse
}

func (s *t08YunzhijiaLoginService) Login(context.Context, string) (*types.LoginResponse, error) {
	return s.resp, nil
}

func TestT08D41YunzhijiaLoginStillFiltersWhenShellDisabled(t *testing.T) {
	user := cp3HistoricUser()
	h := &YunzhijiaAuthHandler{
		cfg: &config.YunzhijiaSSOConfig{
			Enabled: true, BaseURL: "https://yunzhijia.invalid",
			EmployeePath: "/employees", TicketUserPath: "/queryUserName",
			AppID: "app-t08", TenantDefault: 10024, TenantHR: 10022,
			HRDepartmentKeyword: "人力资源部", SyncCron: "0 3 * * *",
			Timezone: "Asia/Shanghai", PageSize: 500, HTTPTimeoutSeconds: 10,
		},
		loginSvc: &t08YunzhijiaLoginService{resp: &types.LoginResponse{
			Success: true, User: user,
			ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
			Memberships:  []types.Membership{{TenantID: cp3FilterTenant, Role: types.TenantRoleViewer}},
		}},
		agents: &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
			cp3FilterTenant: {
				"agent-allowed":  {ID: "agent-allowed", TenantID: cp3FilterTenant},
				"agent-disabled": {ID: "agent-disabled", TenantID: cp3FilterTenant},
			},
		}},
		disabled: &bindingDisabledRepo{byTenant: map[uint64][]string{
			cp3FilterTenant: {"agent-disabled"},
		}},
	}

	ctx := access.WithKBReadACL(cp3BindingACLContext(), cp3R2ViewerACL{
		agentIDs: []string{"agent-allowed", "agent-disabled", "agent-secret"},
	})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/auth/yunzhijia/login", h.Login)
	w := t08JSONRequestCtx(ctx, t, r, http.MethodPost, "/auth/yunzhijia/login",
		`{"ticket":"t08-ticket"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

// ---------------------------------------------------------------------------
// 7. D41 静态守卫：绑定过滤调用不得包在读外壳开关的 if 里
// ---------------------------------------------------------------------------

func t08ExprMentionsShell(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.Ident:
			name := strings.ToLower(node.Name)
			if strings.Contains(name, "singletenant") || strings.Contains(name, "tenantshell") {
				found = true
			}
		case *ast.SelectorExpr:
			name := strings.ToLower(node.Sel.Name)
			if strings.Contains(name, "singletenant") || strings.Contains(name, "tenantshell") {
				found = true
			}
		}
		return true
	})
	return found
}

func t08FilterCallSiteHits(t *testing.T, path string) (hits []string, calls int) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	require.NoError(t, err, "解析 %s 失败", path)

	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			return false
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		case *ast.Ident:
			name = fun.Name
		}
		if name != "filterActiveTenantBoundAgents" && name != "filterBoundAgentPreferences" {
			return true
		}
		calls++
		for _, ancestor := range stack[:len(stack)-1] {
			if ifs, ok := ancestor.(*ast.IfStmt); ok && t08ExprMentionsShell(ifs.Cond) {
				hits = append(hits, fmt.Sprintf("%s:%d", path, fset.Position(call.Pos()).Line))
			}
		}
		return true
	})
	return hits, calls
}

func TestT08D41FilterCallsNotGatedByShellSwitch(t *testing.T) {
	cases := []struct {
		path     string
		minCalls int
	}{
		{"auth.go", 6},                    // Login / OIDC / me / switch / auto-setup / validate
		{"auth_yunzhijia.go", 1},          // 云之家免密登录
		{"auth_register_by_invite.go", 1}, // 邀请注册出口
	}
	for _, tc := range cases {
		hits, calls := t08FilterCallSiteHits(t, tc.path)
		require.Empty(t, hits, "绑定过滤调用不得放在读外壳开关的 if 分支里: %v", hits)
		require.GreaterOrEqual(t, calls, tc.minCalls,
			"%s 的绑定过滤调用点疑似被移除（实际 %d < 期望 %d）", tc.path, calls, tc.minCalls)
	}
}

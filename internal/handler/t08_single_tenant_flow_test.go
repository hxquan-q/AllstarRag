package handler

// P2 T08 票级验收（handler 层，非 TDD，A10 拆分）：注册 / 邀请注册。
// 断言均为 HTTP/返回体行为；复用 t07ShellSwitch 等既有夹具。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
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
		ID:        1,
		TenantID:  invTenant,
		Role:      invRole,
		Status:    types.TenantInvitationStatusPending,
		ExpiresAt: time.Now().Add(time.Hour),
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
	return t08JSONRequest(t, r, http.MethodPost, "/auth/register-by-invite", body)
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

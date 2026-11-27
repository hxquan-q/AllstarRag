package handler

// T21 红阶段：非标准登录/序列化出口（AutoSetup、register-by-invite）仍会回显
// bound_agent_ids。它们属页面/登录类出口：过滤失败应回显空集，不得 500 阻断；
// 当前活动工作区以外的键保持原样（与 /auth/me、云之家、OIDC 同一口径）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const t21OutletTenant = uint64(1)

type t21AutoSetupUsers struct {
	interfaces.UserService
	user *types.User
}

func (s *t21AutoSetupUsers) GetUserByEmail(context.Context, string) (*types.User, error) {
	return s.user, nil
}

func (s *t21AutoSetupUsers) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "t21-access", "t21-refresh", nil
}

func t21OutletUser() *types.User {
	return &types.User{
		ID: "t21-outlet-user", Username: "t21", Email: "t21@example.com",
		TenantID: t21OutletTenant, IsActive: true,
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"1": {"agent-t21-secret"},
				"8": {"other-tenant-agent"},
			},
		},
	}
}

func t21OutletHandler(user *types.User) *AuthHandler {
	return &AuthHandler{
		userService:   &t21AutoSetupUsers{user: user},
		tenantService: t04TenantService{},
		customAgentService: &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
			t21OutletTenant: {
				"agent-t21-secret": {ID: "agent-t21-secret", TenantID: t21OutletTenant},
			},
		}},
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{}},
	}
}

func t21AutoSetup(t *testing.T, acl access.KBReadACL) *httptest.ResponseRecorder {
	t.Helper()
	oldEdition, oldToken := Edition, liteSetupToken
	t.Cleanup(func() { Edition = oldEdition; liteSetupToken = oldToken })
	Edition = "lite"
	SetLiteSetupToken("t21-native-capability")

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/auto-setup", nil)
	c.Request.Header.Set("X-WeKnora-Desktop-Token", "t21-native-capability")
	if acl != nil {
		c.Request = c.Request.WithContext(access.WithKBReadACL(c.Request.Context(), acl))
	}
	t21OutletHandler(t21OutletUser()).AutoSetup(c)
	return recorder
}

func t21LoginPrefs(t *testing.T, recorder *httptest.ResponseRecorder) map[string][]string {
	t.Helper()
	var payload struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	return payload.User.Preferences.BoundAgentIDsByTenant
}

func TestT21AutoSetupFiltersUnreadableBindings(t *testing.T) {
	recorder := t21AutoSetup(t, &t04HandlerACL{access: types.EffectiveAccess{}})
	require.Equal(t, http.StatusOK, recorder.Code,
		"过滤结果只能回显空集，不得 500 阻断: %s", recorder.Body.String())
	prefs := t21LoginPrefs(t, recorder)
	require.Empty(t, prefs["1"], "未授权绑定不得从 auto-setup 回显")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"], "其他工作区键原样保留")
}

func TestT21AutoSetupFailOpenWhenResolverErrors(t *testing.T) {
	recorder := t21AutoSetup(t, &t04HandlerACL{err: errors.New("acl unavailable")})
	require.Equal(t, http.StatusOK, recorder.Code)
	prefs := t21LoginPrefs(t, recorder)
	require.Empty(t, prefs["1"])
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

func TestT21AutoSetupKeepsReadableBindings(t *testing.T) {
	recorder := t21AutoSetup(t, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-t21-secret": {}},
	}})
	require.Equal(t, http.StatusOK, recorder.Code)
	prefs := t21LoginPrefs(t, recorder)
	require.Equal(t, []string{"agent-t21-secret"}, prefs["1"], "已授权绑定行为不变")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

type t21InviteUsers struct {
	interfaces.UserService
	registered *types.User
}

func (s *t21InviteUsers) GetUserByEmail(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *t21InviteUsers) Register(
	_ context.Context, req *types.RegisterRequest,
) (*types.User, error) {
	user := *s.registered
	user.Username = req.Username
	user.Email = req.Email
	return &user, nil
}

func (s *t21InviteUsers) UpdateUser(context.Context, *types.User) error {
	return nil
}

func (s *t21InviteUsers) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "t21-access", "t21-refresh", nil
}

func t21InviteUser() *types.User {
	user := t21OutletUser()
	user.Preferences.BoundAgentIDsByTenant = map[string][]string{
		"42": {"agent-t21-secret"},
		"8":  {"other-tenant-agent"},
	}
	return user
}

func TestT21RegisterByInviteFiltersUnreadableBindings(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AuthHandler{
		configInfo: &config.Config{Auth: &config.AuthConfig{
			RegistrationMode: config.AuthRegistrationModeSelfServe,
		}},
		userService:   &t21InviteUsers{registered: t21InviteUser()},
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &invitedRegistrationInvitationService{},
		customAgentService: &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
			42: {"agent-t21-secret": {ID: "agent-t21-secret", TenantID: 42}},
		}},
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{}},
	}
	router := gin.New()
	router.Use(errorCapture())
	router.POST("/auth/register-by-invite", h.RegisterByInvite)

	body := `{"token":"t21-invite","email":"t21@example.com","username":"t21","password":"supersecret1"}`
	req := httptest.NewRequest(http.MethodPost, "/auth/register-by-invite", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(access.WithKBReadACL(req.Context(),
		&t04HandlerACL{err: errors.New("acl unavailable")}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusCreated, recorder.Code,
		"注册出口过滤失败只能回显空集，不得阻断注册: %s", recorder.Body.String())
	var payload struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	prefs := payload.User.Preferences.BoundAgentIDsByTenant
	require.Empty(t, prefs["42"], "邀请空间的未授权绑定不得回显")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"], "其他工作区键原样保留")
}

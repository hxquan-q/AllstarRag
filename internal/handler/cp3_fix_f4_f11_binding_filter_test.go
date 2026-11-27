package handler

// CP3 修复红阶段 F4 / F11（D53）：
//   1) 绑定过滤统一下沉到用户序列化出口，覆盖 Login、/auth/validate、
//      SwitchTenant、/auth/me 四个出口；
//   2) 非法历史绑定 = 内部 3 个 agent（wiki-fixer / skill-installer /
//      weknora-assistant）+ 已停用 + 已删除/不存在 + ACL 未授权；
//   3) 正向：quick-answer、smart-reasoning 等 7 个产线内建 agent 必须保留；
//   4) 组绑定写接口不得因内置 agent 返回 400。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const cp3FilterTenant = uint64(7)

type cp3BindingUserService struct {
	interfaces.UserService
	user         *types.User
	activeTenant uint64
	loginResp    *types.LoginResponse
	switchResp   *types.LoginResponse
}

func (s *cp3BindingUserService) Login(
	context.Context, *types.LoginRequest,
) (*types.LoginResponse, error) {
	return s.loginResp, nil
}

func (s *cp3BindingUserService) ValidateToken(
	context.Context, string,
) (*types.User, uint64, error) {
	return s.user, s.activeTenant, nil
}

func (s *cp3BindingUserService) GetCurrentUser(context.Context) (*types.User, error) {
	return s.user, nil
}

func (s *cp3BindingUserService) SwitchTenant(
	context.Context, *types.User, uint64, string,
) (*types.LoginResponse, error) {
	return s.switchResp, nil
}

func (s *cp3BindingUserService) BuildLoginMemberships(
	context.Context, *types.User, *types.Tenant,
) []types.Membership {
	return nil
}

func cp3HistoricUser() *types.User {
	return &types.User{
		ID: "u-1",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": append(append([]string{}, types.GetBuiltinAgentIDs()...),
					types.BuiltinWikiFixerID,
					types.BuiltinSkillInstallerID,
					types.BuiltinWeKnoraAssistantID,
					"agent-allowed",
					"agent-disabled",
					"agent-deleted",
					"agent-secret",
				),
				"8": {"other-tenant-agent"},
			},
		},
	}
}

func cp3BindingHandler(t *testing.T, user *types.User) *AuthHandler {
	t.Helper()
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	tenantAgents := map[string]*types.CustomAgent{
		"agent-allowed":  {ID: "agent-allowed", TenantID: 7},
		"agent-disabled": {ID: "agent-disabled", TenantID: 7},
		"agent-secret":   {ID: "agent-secret", TenantID: 7},
	}
	// 内建 agent 在生产不在 DB 行里；这里也放进 fake，确保「被剔除」只可能来自
	// F11 内置/停用规则，而不是测试装配差异。
	for _, id := range append(append([]string{}, types.GetBuiltinAgentIDs()...),
		types.BuiltinWikiFixerID, types.BuiltinSkillInstallerID, types.BuiltinWeKnoraAssistantID) {
		tenantAgents[id] = &types.CustomAgent{ID: id, TenantID: 7, IsBuiltin: true}
	}
	agents := &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
		7: tenantAgents,
	}}
	return &AuthHandler{
		userService:        &cp3BindingUserService{user: user, activeTenant: cp3FilterTenant},
		tenantService:      t04TenantService{},
		configInfo:         &config.Config{Tenant: &config.TenantConfig{}},
		customAgentService: agents,
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{
			7: {"agent-disabled"},
		}},
	}
}

// cp3BindingACL 只允许 agent-allowed；builtin 由 EffectiveAccess 恒放行，
// 但内部 3 个必须由 F11 规则额外剔除。
func cp3BindingACLContext() context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, cp3FilterTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: cp3FilterTenant, UserID: "u-1", Role: types.TenantRoleViewer,
	})
	return access.WithKBReadACL(ctx, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-allowed": {}},
	}})
}

func cp3PrefsFromUserBody(t *testing.T, body []byte, nested bool) map[string][]string {
	t.Helper()
	if nested {
		var out struct {
			Data struct {
				User struct {
					Preferences types.UserPreferences `json:"preferences"`
				} `json:"user"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &out))
		return out.Data.User.Preferences.BoundAgentIDsByTenant
	}
	var out struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(body, &out))
	return out.User.Preferences.BoundAgentIDsByTenant
}

func cp3Serve(
	ctx context.Context, t *testing.T, h *AuthHandler, method, path, body string, setup func(*gin.Context),
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.Handle(method, path, func(c *gin.Context) {
		if setup != nil {
			setup(c)
		}
		switch path {
		case "/auth/login":
			h.Login(c)
		case "/auth/validate":
			h.ValidateToken(c)
		case "/auth/switch-tenant":
			h.SwitchTenant(c)
		case "/auth/me":
			h.GetCurrentUser(c)
		}
	})
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if path == "/auth/validate" {
		req.Header.Set("Authorization", "Bearer token")
	}
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func requireCP3FilteredBindings(t *testing.T, prefs map[string][]string) {
	t.Helper()
	current := prefs["7"]
	registered := 0
	for _, keep := range types.GetBuiltinAgentIDs() {
		// 产线内建清单以当前加载的注册表为准：仓库 config 只注册了其中一部分，
		// 未注册的 ID 不属于「内置恒可见」集合，不能强求保留。
		if !types.IsBuiltinAgentID(keep) {
			continue
		}
		registered++
		require.Contains(t, current, keep, "产线内建 agent %s 必须保留（F11 正向）", keep)
	}
	require.GreaterOrEqual(t, registered, 4, "至少应注册 quick-answer/smart-reasoning 等产线内建")
	require.Contains(t, current, "agent-allowed")
	for _, drop := range []string{
		types.BuiltinWikiFixerID,
		types.BuiltinSkillInstallerID,
		types.BuiltinWeKnoraAssistantID,
		"agent-disabled",
		"agent-deleted",
		"agent-secret",
	} {
		require.NotContains(t, current, drop, "非法历史绑定 %s 必须剔除", drop)
	}
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"],
		"非当前工作区的键原样保留")
}

func TestCP3F4LoginFiltersHistoricBindings(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3BindingHandler(t, user)
	h.userService = &cp3BindingUserService{
		user:         user,
		activeTenant: cp3FilterTenant,
		loginResp: &types.LoginResponse{
			Success:      true,
			User:         user,
			ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
		},
	}

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodPost, "/auth/login",
		`{"email":"cp3-f4-login@example.com","password":"secret"}`, nil)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

func TestCP3F4ValidateTokenFiltersHistoricBindings(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3BindingHandler(t, user)

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/validate", "", nil)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

func TestCP3F4SwitchTenantFiltersHistoricBindings(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3BindingHandler(t, user)
	h.userService = &cp3BindingUserService{
		user:         user,
		activeTenant: cp3FilterTenant,
		switchResp: &types.LoginResponse{
			Success:      true,
			User:         user,
			ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
		},
	}

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodPost, "/auth/switch-tenant",
		`{"tenant_id":7}`, nil)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), false))
}

func TestCP3F11AuthMeDropsInternalDisabledDeleted(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3BindingHandler(t, user)

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/me", "", nil)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireCP3FilteredBindings(t, cp3PrefsFromUserBody(t, w.Body.Bytes(), true))
}

// F11 正向：组绑定写接口不得因内置 agent 返回 400（含内部 3 个也不新增 400 规则）。
func TestCP3F11GroupBindingAcceptsBuiltinAgents(t *testing.T) {
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	h, repo := newBulkReplaceHandler(t)
	session := pgHandlerSession{tenantID: 10024, userID: "sysadmin-1", systemAdmin: true}

	ids := append(append([]string{}, types.GetBuiltinAgentIDs()...),
		types.BuiltinWikiFixerID, types.BuiltinSkillInstallerID, types.BuiltinWeKnoraAssistantID)
	body, err := json.Marshal(map[string]any{"agent_ids": ids})
	require.NoError(t, err)

	c, w := newPGHandlerTestContext(http.MethodPut,
		"/api/v1/system/admin/permission-groups/g-own/agents", string(body), session, "g-own")
	h.ReplaceAgents(c)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.ElementsMatch(t, ids, repo.agents["g-own"])
}

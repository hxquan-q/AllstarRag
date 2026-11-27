package handler

// CP3 修复第 2 轮红阶段 R2-M2 / R2-M3 / R2-M4 / R2-M5 / R2-L2：
//   M2 读取侧必须先判停用、再判内建；被停用的产线内建 agent 也要剔除；
//   M3 disabledAgentRepo / customAgentService 缺失时 fail-closed（500），
//      生产代码不得保留只为测试夹具的放行分支；
//   M4 Login 出口对「无成员行的系统管理员」按 Admin/AllowAll 处理，
//      与 /auth/me 一致，不得误删 bound_agent_ids；
//   M5 OIDC 回调返回的 preferences.bound_agent_ids 也走统一过滤；
//      云之家免密登录入口必须接入同一过滤（源码级断言）。
//   L2 读取过滤里的测试专用 nil 分支与过期注释必须清掉。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// cp3R2ViewerACL 是「按 ACL 授权集合」的解析器；系统管理员/Admin 由
// SystemAdminContextKey 或 Caller.Role 触发 AllowAll，模拟生产
// PermissionGroupService.EffectiveAccess 的口径。
type cp3R2ViewerACL struct {
	agentIDs []string
}

func (a cp3R2ViewerACL) EffectiveAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	if types.IsSystemAdminFromContext(ctx) ||
		caller.Role.HasPermission(types.TenantRoleAdmin) {
		return types.EffectiveAccess{AllowAll: true}, nil
	}
	set := make(map[string]struct{}, len(a.agentIDs))
	for _, id := range a.agentIDs {
		set[id] = struct{}{}
	}
	return types.EffectiveAccess{AgentIDs: set}, nil
}

func cp3R2HandlerForUser(t *testing.T, user *types.User) *AuthHandler {
	t.Helper()
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	agents := &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
		cp3FilterTenant: {
			"agent-allowed":       {ID: "agent-allowed", TenantID: cp3FilterTenant},
			"agent-sysadmin-only": {ID: "agent-sysadmin-only", TenantID: cp3FilterTenant},
			"agent-disabled":      {ID: "agent-disabled", TenantID: cp3FilterTenant},
			"agent-secret":        {ID: "agent-secret", TenantID: cp3FilterTenant},
		},
	}}
	return &AuthHandler{
		userService: &cp3BindingUserService{
			user: user, activeTenant: cp3FilterTenant,
			loginResp: &types.LoginResponse{
				Success: true, User: user,
				ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
			},
			switchResp: &types.LoginResponse{
				Success: true, User: user,
				ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
			},
		},
		tenantService:      t04TenantService{},
		configInfo:         &config.Config{Tenant: &config.TenantConfig{}},
		customAgentService: agents,
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{
			cp3FilterTenant: {"agent-disabled"},
		}},
	}
}

func TestCP3R2M2AuthMeDropsDisabledBuiltin(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3R2HandlerForUser(t, user)
	h.disabledAgentRepo = &bindingDisabledRepo{byTenant: map[uint64][]string{
		cp3FilterTenant: {types.BuiltinQuickAnswerID},
	}}

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/me", "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	prefs := cp3PrefsFromUserBody(t, w.Body.Bytes(), true)
	require.NotContains(t, prefs["7"], types.BuiltinQuickAnswerID,
		"被停用的产线内建 agent 也必须从历史绑定中剔除")
	require.Contains(t, prefs["7"], types.BuiltinSmartReasoningID,
		"未被停用的产线内建 agent 必须保留")
}

// 防回归：写侧对停用 agent 仍是 400，不因 M2 改动放宽。
func TestCP3R2M2WriteStillRejectsDisabledBuiltin(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3R2HandlerForUser(t, user)
	h.disabledAgentRepo = &bindingDisabledRepo{byTenant: map[uint64][]string{
		cp3FilterTenant: {types.BuiltinQuickAnswerID},
	}}

	_, err := h.validateBoundAgentIDs(cp3BindingACLContext(), cp3FilterTenant,
		[]string{types.BuiltinQuickAnswerID})
	require.Error(t, err, "写侧绑定被停用 agent 仍必须拒绝")
}

func TestCP3R2M3NilDisabledRepoFailsClosed(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3R2HandlerForUser(t, user)
	h.disabledAgentRepo = nil

	cases := []struct {
		name, method, path, body string
	}{
		{"me", http.MethodGet, "/auth/me", ""},
		{"validate", http.MethodGet, "/auth/validate", ""},
		{"login", http.MethodPost, "/auth/login", `{"email":"r2-m3@example.com","password":"secret"}`},
		{"switch", http.MethodPost, "/auth/switch-tenant", `{"tenant_id":7}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := cp3Serve(cp3BindingACLContext(), t, h, tc.method, tc.path, tc.body, nil)
			require.Equal(t, http.StatusInternalServerError, w.Code,
				"disabledAgentRepo 缺失时必须 fail-closed（500），不得放行历史绑定")
		})
	}
}

func TestCP3R2M3NilAgentServiceFailsClosed(t *testing.T) {
	user := cp3HistoricUser()
	h := cp3R2HandlerForUser(t, user)
	h.customAgentService = nil

	w := cp3Serve(cp3BindingACLContext(), t, h, http.MethodGet, "/auth/me", "", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code,
		"customAgentService 缺失时必须 fail-closed（500），不得放行历史绑定")
}

func cp3R2SystemAdminUser() *types.User {
	return &types.User{
		ID:            "sysadmin-r2",
		IsSystemAdmin: true,
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": {"agent-allowed", "agent-sysadmin-only"},
				"8": {"other-tenant-agent"},
			},
		},
	}
}

// Login 请求没有认证中间件，也没有成员行；系统管理员必须按 Admin 处理，
// 不能因为 role 缺失被当作受限 viewer 而误删绑定。
func TestCP3R2M4LoginKeepsSystemAdminBindings(t *testing.T) {
	user := cp3R2SystemAdminUser()
	h := cp3R2HandlerForUser(t, user)

	// 真实登录请求：只有全局 KBReadACL 中间件注入的解析器，没有 Caller/租户。
	ctx := access.WithKBReadACL(context.Background(), cp3R2ViewerACL{
		agentIDs: []string{"agent-allowed"},
	})

	w := cp3Serve(ctx, t, h, http.MethodPost, "/auth/login",
		`{"email":"sysadmin-r2@example.com","password":"secret"}`, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	prefs := cp3PrefsFromUserBody(t, w.Body.Bytes(), false)
	got := prefs["7"]
	require.Contains(t, got, "agent-allowed")
	require.Contains(t, got, "agent-sysadmin-only",
		"无成员行的系统管理员登录时必须按 Admin/AllowAll 处理，不得误删绑定")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

// 与 /auth/me 一致：认证中间件会给系统管理员写入 SystemAdminContextKey。
func TestCP3R2M4AuthMeConsistentForSystemAdmin(t *testing.T) {
	user := cp3R2SystemAdminUser()
	h := cp3R2HandlerForUser(t, user)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, cp3FilterTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: cp3FilterTenant, UserID: user.ID, Role: types.TenantRoleAdmin,
	})
	ctx = context.WithValue(ctx, types.SystemAdminContextKey, true)
	ctx = access.WithKBReadACL(ctx, cp3R2ViewerACL{agentIDs: []string{"agent-allowed"}})

	w := cp3Serve(ctx, t, h, http.MethodGet, "/auth/me", "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	prefs := cp3PrefsFromUserBody(t, w.Body.Bytes(), true)
	require.Contains(t, prefs["7"], "agent-sysadmin-only",
		"/auth/me 对系统管理员保留全部绑定")
}

type cp3R2OIDCUserService struct {
	interfaces.UserService
	resp *types.OIDCCallbackResponse
}

func (s *cp3R2OIDCUserService) LoginWithOIDC(
	context.Context, string, string, types.TenantProvisioningMode,
) (*types.OIDCCallbackResponse, error) {
	return s.resp, nil
}

func TestCP3R2M5OIDCCallbackFiltersBindings(t *testing.T) {
	user := &types.User{
		ID: "oidc-r2",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": append(append([]string{types.BuiltinQuickAnswerID},
					types.BuiltinWikiFixerID, types.BuiltinSkillInstallerID,
					types.BuiltinWeKnoraAssistantID),
					"agent-allowed", "agent-disabled", "agent-deleted", "agent-secret"),
				"8": {"other-tenant-agent"},
			},
		},
	}
	svc := &cp3R2OIDCUserService{resp: &types.OIDCCallbackResponse{
		Success:      true,
		User:         user,
		Tenant:       &types.Tenant{ID: cp3FilterTenant},
		Memberships:  []types.Membership{{TenantID: cp3FilterTenant, Role: types.TenantRoleViewer}},
		Token:        "token",
		RefreshToken: "refresh",
	}}
	agents := &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
		cp3FilterTenant: {
			"agent-allowed":  {ID: "agent-allowed", TenantID: cp3FilterTenant},
			"agent-disabled": {ID: "agent-disabled", TenantID: cp3FilterTenant},
			"agent-secret":   {ID: "agent-secret", TenantID: cp3FilterTenant},
			// agent-deleted 缺失 => 已删除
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

	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce: "r2-nonce", RedirectURI: "/", IssuedAt: time.Now().Unix(),
	})
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(
			access.WithKBReadACL(c.Request.Context(), cp3R2ViewerACL{
				agentIDs: []string{"agent-allowed", "agent-disabled", "agent-deleted"},
			}))
		c.Next()
	})
	router.GET("/auth/oidc/callback", h.OIDCRedirectCallback)

	req := httptest.NewRequest(http.MethodGet,
		"/auth/oidc/callback?code=abc&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcNonceCookieName, Value: "r2-nonce"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	const marker = "#oidc_result="
	idx := strings.Index(loc, marker)
	require.GreaterOrEqual(t, idx, 0, "OIDC 回调必须返回 oidc_result: %s", loc)
	raw, err := base64.RawURLEncoding.DecodeString(loc[idx+len(marker):])
	require.NoError(t, err)

	var payload struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	prefs := payload.User.Preferences.BoundAgentIDsByTenant
	got := prefs["7"]
	require.Contains(t, got, types.BuiltinQuickAnswerID,
		"产线内建 agent 必须保留")
	require.Contains(t, got, "agent-allowed")
	for _, drop := range []string{
		types.BuiltinWikiFixerID,
		types.BuiltinSkillInstallerID,
		types.BuiltinWeKnoraAssistantID,
		"agent-disabled",
		"agent-deleted",
		"agent-secret",
	} {
		require.NotContains(t, got, drop,
			"OIDC 回调返回的历史绑定 %s 必须剔除", drop)
	}
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

// 云之家免密登录是生产主登录路径；源码级断言它接入了统一绑定过滤，
// 避免只在 auth.go 四个出口过滤而漏掉这条链路。
func TestCP3R2M5YunzhijiaWiresUnifiedFilter(t *testing.T) {
	src, err := os.ReadFile("auth_yunzhijia.go")
	require.NoError(t, err)
	text := string(src)
	require.Regexp(t,
		`(?i)(filter|sanitize)[A-Za-z]*BoundAgent`,
		text,
		"云之家登录必须调用统一绑定过滤函数（filter/sanitize BoundAgent...）")
	require.Contains(t, text, "Preferences",
		"云之家登录成功响应必须重写 user.Preferences")
}

func TestCP3R2L2NoTestOnlyNilBranchesInReadFilter(t *testing.T) {
	src, err := os.ReadFile("preferences_agent_binding.go")
	require.NoError(t, err)
	text := string(src)

	start := strings.Index(text, "func (h *AuthHandler) sanitizeBoundAgentIDs")
	require.GreaterOrEqual(t, start, 0)
	rest := text[start+len("func (h *AuthHandler) sanitizeBoundAgentIDs"):]
	end := strings.Index(rest, "\nfunc ")
	require.GreaterOrEqual(t, end, 0)
	body := rest[:end]

	require.NotContains(t, body, "h.disabledAgentRepo != nil",
		"读取过滤不得保留只为测试夹具的 disabledAgentRepo nil 放行分支")
	require.NotContains(t, body, "h.customAgentService == nil",
		"读取过滤不得保留只为测试夹具的 customAgentService nil 放行分支")
	require.NotContains(t, text, "生产路径总会注入",
		"过期注释「生产路径总会注入」必须清理")
}

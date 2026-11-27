package handler

// CP3 修复第 3 轮红阶段 · R3-M1（独立复审 N-M1）：
//   停用 agent 列表查询报错时，不得阻断任何用户可见登录出口。
//
// 契约（用户 2026-11-27 裁决 A′）：
//   Login / 云之家免密登录 / OIDC 回调 / `/auth/me` / SwitchTenant /
//   ValidateToken 六个出口在 disabledAgentRepo.ListDisabledOwnAgentIDs
//   返回错误时必须仍然成功（HTTP 200 / OIDC 302 带结果），当前活动工作区的
//   bound_agent_ids 返回空集，其他工作区的键原样保留；不得 500、不得
//   重定向到 oidc_error。token 已经签发，查询失败不能把登录本身打回去。
//
// 实现方向（复审 N-M1）：Warn 后按空集返回，与同函数 ACL 解析器失败的
// 口径一致；删除 errBoundAgentFilterUnavailable 与 nil 依赖分支，夹具必须
// 像生产装配一样显式注入 customAgentService 与非 nil disabledAgentRepo。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// cp3R3FailingDisabledRepo 模拟停用列表查询的数据库故障。
type cp3R3FailingDisabledRepo struct {
	interfaces.TenantDisabledSharedAgentRepository
	err error
}

func (r cp3R3FailingDisabledRepo) ListDisabledOwnAgentIDs(
	context.Context, uint64,
) ([]string, error) {
	return nil, r.err
}

var _ interfaces.TenantDisabledSharedAgentRepository = cp3R3FailingDisabledRepo{}

// cp3R3ResilientHandler 按生产装配注入全部依赖，只让停用列表查询失败。
func cp3R3ResilientHandler(t *testing.T, user *types.User) *AuthHandler {
	t.Helper()
	h := cp3BindingHandler(t, user)
	h.disabledAgentRepo = cp3R3FailingDisabledRepo{
		err: errors.New("disabled agent list db down"),
	}
	h.userService = &cp3BindingUserService{
		user:         user,
		activeTenant: cp3FilterTenant,
		loginResp: &types.LoginResponse{
			Success:      true,
			User:         user,
			ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
		},
		switchResp: &types.LoginResponse{
			Success:      true,
			User:         user,
			ActiveTenant: &types.Tenant{ID: cp3FilterTenant},
		},
	}
	return h
}

func cp3R3AssertDisabledListFailureDegradesToEmpty(
	t *testing.T, prefs map[string][]string,
) {
	t.Helper()
	require.Empty(t, prefs["7"],
		"停用列表查询失败时当前工作区绑定按空集返回，不得阻断登录、不得 500")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"],
		"其他工作区的绑定键必须原样保留")
}

// 四个由 auth.go 直接序列化用户的出口：Login / /auth/me / SwitchTenant / ValidateToken。
func TestCP3R3M1DisabledListErrorDoesNotBlockAuthExits(t *testing.T) {
	cases := []struct {
		name, method, path, body string
	}{
		{
			"login", http.MethodPost, "/auth/login",
			`{"email":"r3-m1@example.com","password":"secret"}`,
		},
		{"auth-me", http.MethodGet, "/auth/me", ""},
		{"switch-tenant", http.MethodPost, "/auth/switch-tenant", `{"tenant_id":7}`},
		{"validate-token", http.MethodGet, "/auth/validate", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user := cp3HistoricUser()
			h := cp3R3ResilientHandler(t, user)

			w := cp3Serve(cp3BindingACLContext(), t, h, tc.method, tc.path, tc.body, nil)

			require.Equal(t, http.StatusOK, w.Code,
				"停用列表查询失败不得阻断 %s（N-M1），body=%s", tc.name, w.Body.String())
			prefs := cp3PrefsFromUserBody(t, w.Body.Bytes(), tc.path == "/auth/me")
			cp3R3AssertDisabledListFailureDegradesToEmpty(t, prefs)
		})
	}
}

// OIDC 回调：必须仍重定向到带 oidc_result 的成功分支，当前工作区绑定为空集。
func TestCP3R3M1DisabledListErrorDoesNotBlockOIDCCallback(t *testing.T) {
	user := &types.User{
		ID: "oidc-r3-m1",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": {"agent-allowed", "agent-disabled"},
				"8": {"other-tenant-agent"},
			},
		},
	}
	svc := &cp3R2OIDCUserService{resp: &types.OIDCCallbackResponse{
		Success: true,
		User:    user,
		Tenant:  &types.Tenant{ID: cp3FilterTenant},
		Memberships: []types.Membership{{
			TenantID: cp3FilterTenant, Role: types.TenantRoleViewer,
		}},
		Token:        "token",
		RefreshToken: "refresh",
	}}
	h := &AuthHandler{
		userService: svc,
		configInfo:  &config.Config{Tenant: &config.TenantConfig{}},
		customAgentService: &bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
			cp3FilterTenant: {
				"agent-allowed":  {ID: "agent-allowed", TenantID: cp3FilterTenant},
				"agent-disabled": {ID: "agent-disabled", TenantID: cp3FilterTenant},
			},
		}},
		disabledAgentRepo: cp3R3FailingDisabledRepo{
			err: errors.New("disabled agent list db down"),
		},
	}

	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce: "r3-m1-nonce", RedirectURI: "/", IssuedAt: time.Now().Unix(),
	})
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(
			access.WithKBReadACL(c.Request.Context(), cp3R2ViewerACL{
				agentIDs: []string{"agent-allowed", "agent-disabled"},
			}))
		c.Next()
	})
	router.GET("/auth/oidc/callback", h.OIDCRedirectCallback)

	req := httptest.NewRequest(http.MethodGet,
		"/auth/oidc/callback?code=abc&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcNonceCookieName, Value: "r3-m1-nonce"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	loc := w.Header().Get("Location")
	require.Equal(t, http.StatusFound, w.Code, loc)
	require.NotContains(t, loc, "oidc_error",
		"停用列表查询失败不得把 OIDC 登录打成失败重定向（N-M1）")
	const marker = "#oidc_result="
	idx := strings.Index(loc, marker)
	require.GreaterOrEqual(t, idx, 0, "OIDC 回调必须返回成功结果：%s", loc)
	raw, err := base64.RawURLEncoding.DecodeString(loc[idx+len(marker):])
	require.NoError(t, err)

	var payload struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	cp3R3AssertDisabledListFailureDegradesToEmpty(
		t, payload.User.Preferences.BoundAgentIDsByTenant)
}

// 云之家免密登录是生产主登录路径，同样不得被停用列表故障阻断。
func TestCP3R3M1DisabledListErrorDoesNotBlockYunzhijiaLogin(t *testing.T) {
	const tenantID = uint64(10024)
	user := &types.User{
		ID: "yzj-r3-m1",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"10024": {"agent-allowed", "agent-disabled"},
				"8":     {"other-tenant-agent"},
			},
		},
	}
	stub := &yzjT03LoginStub{resp: &types.LoginResponse{
		Success:      true,
		User:         user,
		ActiveTenant: &types.Tenant{ID: tenantID},
		Memberships: []types.Membership{{
			TenantID: tenantID, Role: types.TenantRoleViewer,
		}},
		Token:        "token",
		RefreshToken: "refresh",
	}}
	h := NewYunzhijiaAuthHandlerWithBoundAgentDeps(
		yzjT03EnabledConfig(), stub,
		&bindingAgentService{agents: map[uint64]map[string]*types.CustomAgent{
			tenantID: {
				"agent-allowed":  {ID: "agent-allowed", TenantID: tenantID},
				"agent-disabled": {ID: "agent-disabled", TenantID: tenantID},
			},
		}},
		cp3R3FailingDisabledRepo{err: errors.New("disabled agent list db down")},
	)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(
			access.WithKBReadACL(c.Request.Context(), cp3R2ViewerACL{
				agentIDs: []string{"agent-allowed", "agent-disabled"},
			}))
		c.Next()
	})
	router.POST("/api/v1/auth/yunzhijia/login", h.Login)

	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/yunzhijia/login", strings.NewReader(`{"ticket":"r3-m1-ticket"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code,
		"停用列表查询失败不得阻断云之家免密登录（N-M1），body=%s", w.Body.String())
	var got dto.AuthLoginResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.NotNil(t, got.User)
	prefs := got.User.Preferences.BoundAgentIDsByTenant
	require.Empty(t, prefs["10024"], "当前工作区绑定按空集返回")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"],
		"其他工作区的绑定键必须原样保留")
}

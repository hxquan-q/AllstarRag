package handler

// P2 T08 票级验收（handler 层，非 TDD，A10 拆分）：D41 六出口调用点守卫。
// D41 另加 AST 守卫，防止后续把绑定过滤塞进读外壳开关的 if 里。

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
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)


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

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 本文件是 T04 红阶段契约（AC-11/13/26/29/32，D41/D44）：
// 自助绑定只能选择有效集合内的 agent；越界 ID 返回 4xx；
// 读取历史绑定时非法值静默丢弃（不报错、不泄露）。

type t04HandlerACL struct {
	access types.EffectiveAccess
	err    error
}

func (a *t04HandlerACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	if a.err != nil {
		return types.EffectiveAccess{}, a.err
	}
	return a.access, nil
}

func t04BindingContext(tenantID uint64, userID string, acl access.KBReadACL) context.Context {
	ctx := tenantContext(tenantID)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: tenantID, UserID: userID, Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t04CallerOnlyContext(userID string, tenantID uint64, acl access.KBReadACL) context.Context {
	// M8：/auth/me 不再从 Caller.TenantID 回退推导活动租户，测试必须同时
	// 写入租户上下文（生产认证中间件两者都写）。
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: tenantID, UserID: userID, Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func putPreferencesWithContext(
	ctx context.Context, t *testing.T, h *AuthHandler, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.PUT("/auth/me/preferences", h.UpdateMyPreferences)
	req := httptest.NewRequest(http.MethodPut, "/auth/me/preferences", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// TestValidateBoundAgentIDsT04RejectsOutOfEffectiveSet 覆盖 AC-11：
// 有效集合外的 agent 即使存在也不可绑定，返回 4xx 且不写偏好。
func TestValidateBoundAgentIDsT04RejectsOutOfEffectiveSet(t *testing.T) {
	h, _, _ := newBindingHandler(
		map[uint64][]string{7: {"agent-a", "agent-secret"}}, nil, types.UserPreferences{})
	ctx := t04BindingContext(7, "u-1", &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-a": {}},
	}})

	_, err := h.validateBoundAgentIDs(ctx, 7, []string{"agent-a", "agent-secret"})
	require.Error(t, err)

	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, http.StatusBadRequest, appErr.HTTPCode)
	require.Contains(t, err.Error(), "agent-secret")
	require.NotContains(t, err.Error(), "workspace 8")
	require.NotContains(t, err.Error(), "tenant 8")

	// 越权与不存在必须给同一类结论，不泄露「存在但不可见」。
	_, unknownErr := h.validateBoundAgentIDs(ctx, 7, []string{"agent-unknown"})
	var unknownAppErr *apperrors.AppError
	require.ErrorAs(t, unknownErr, &unknownAppErr)
	require.Equal(t, appErr.HTTPCode, unknownAppErr.HTTPCode)
}

// TestValidateBoundAgentIDsT04AllowsEffectiveAndBuiltin 是防过拦守卫：
// 有效集合内的 agent 与内置 agent 仍可绑定（内置恒可见）。
func TestValidateBoundAgentIDsT04AllowsEffectiveAndBuiltin(t *testing.T) {
	// 内置 agent 的唯一事实源：生产启动时 LoadConfig 会加载 YAML 注册表；
	// 裸单测进程需显式加载，否则内置 ID 会被误判为不存在。
	require.NoError(t, types.LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))
	h, _, _ := newBindingHandler(
		map[uint64][]string{7: {"agent-a", types.BuiltinQuickAnswerID}},
		nil, types.UserPreferences{})
	ctx := t04BindingContext(7, "u-1", &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-a": {}},
	}})

	got, err := h.validateBoundAgentIDs(
		ctx, 7, []string{types.BuiltinQuickAnswerID, "agent-a"})

	require.NoError(t, err)
	require.Equal(t, []string{types.BuiltinQuickAnswerID, "agent-a"}, got)
}

// TestValidateBoundAgentIDsT04FailsClosedWithoutACL 覆盖 AC-29/D41：
// 解析器缺失时拒绝绑定（5xx fail-closed），不得跳过校验直接放行。
func TestValidateBoundAgentIDsT04FailsClosedWithoutACL(t *testing.T) {
	h, _, _ := newBindingHandler(
		map[uint64][]string{7: {"agent-a"}}, nil, types.UserPreferences{})
	ctx := t04BindingContext(7, "u-1", nil)

	_, err := h.validateBoundAgentIDs(ctx, 7, []string{"agent-a"})

	require.Error(t, err)
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, http.StatusInternalServerError, appErr.HTTPCode)
}

// TestValidateBoundAgentIDsT04MapsResolverErrorTo500 覆盖 AC-29：
// 解析器报错按内部错误 5xx 处理，不误报成 4xx 的可绑定性结论。
func TestValidateBoundAgentIDsT04MapsResolverErrorTo500(t *testing.T) {
	h, _, _ := newBindingHandler(
		map[uint64][]string{7: {"agent-a"}}, nil, types.UserPreferences{})
	ctx := t04BindingContext(7, "u-1", &t04HandlerACL{err: context.DeadlineExceeded})

	_, err := h.validateBoundAgentIDs(ctx, 7, []string{"agent-a"})

	require.Error(t, err)
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, http.StatusInternalServerError, appErr.HTTPCode)
}

// TestUpdateMyPreferencesT04RejectsUnauthorizedBinding 覆盖 AC-11：
// 整批校验失败时不得写入任何偏好。
func TestUpdateMyPreferencesT04RejectsUnauthorizedBinding(t *testing.T) {
	h, users, _ := newBindingHandler(
		map[uint64][]string{7: {"agent-a", "agent-secret"}}, nil, types.UserPreferences{})
	ctx := t04BindingContext(7, "u-1", &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-a": {}},
	}})

	w := putPreferencesWithContext(ctx, t, h,
		`{"bound_agent_ids":["agent-a","agent-secret"]}`)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Zero(t, users.calls, "校验失败不得调用 UpdateUserPreferences")
}

// t04AuthUserService 是最小的 UserService fake，只覆盖 /auth/me 读取路径。
type t04AuthUserService struct {
	interfaces.UserService
	user *types.User
}

func (s *t04AuthUserService) GetCurrentUser(context.Context) (*types.User, error) {
	return s.user, nil
}

func (s *t04AuthUserService) BuildLoginMemberships(
	context.Context, *types.User, *types.Tenant,
) []types.Membership {
	return nil
}

// t04TenantService 只实现 /auth/me 读取活动租户所需的方法。
// 写入租户上下文后 GetCurrentUser 会查租户信息，nil 服务会 panic。
type t04TenantService struct {
	interfaces.TenantService
}

func (t04TenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id}, nil
}

func newT04AuthMeHandler(user *types.User) *AuthHandler {
	// R2-M3 后读取侧依赖缺失会 fail-closed（500），/auth/me 用例必须按生产
	// 装配注入 agent 服务与停用仓库；agent-a 是租户 7 的有效 agent，历史绑定
	// 里的 stale-agent 仍应由 ACL 过滤，断言意图不变。
	return &AuthHandler{
		userService: &t04AuthUserService{user: user},
		customAgentService: &bindingAgentService{
			agents: map[uint64]map[string]*types.CustomAgent{
				7: {"agent-a": {ID: "agent-a", TenantID: 7}},
			},
		},
		disabledAgentRepo: &bindingDisabledRepo{byTenant: map[uint64][]string{}},
		tenantService:     t04TenantService{},
		configInfo:        &config.Config{Tenant: &config.TenantConfig{}},
	}
}

type t04AuthMeBody struct {
	Data struct {
		User struct {
			Preferences types.UserPreferences `json:"preferences"`
		} `json:"user"`
	} `json:"data"`
}

func serveT04AuthMe(ctx context.Context, t *testing.T, h *AuthHandler) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/auth/me", h.GetCurrentUser)
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func t04HistoricBindings() *types.User {
	return &types.User{
		ID: "u-1",
		Preferences: types.UserPreferences{
			BoundAgentIDsByTenant: map[string][]string{
				"7": {"agent-a", "stale-agent"},
				"8": {"other-tenant-agent"},
			},
		},
	}
}

// TestAuthMeT04DropsHistoricUnauthorizedBoundAgents 覆盖 AC-11 读取侧：
// 历史绑定中的越权 id 在返回前静默丢弃，不报错、不泄露；
// 其他工作区的键不属于当前 ACL 作用域，原样保留。
func TestAuthMeT04DropsHistoricUnauthorizedBoundAgents(t *testing.T) {
	h := newT04AuthMeHandler(t04HistoricBindings())
	ctx := t04CallerOnlyContext("u-1", 7, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-a": {}},
	}})

	w := serveT04AuthMe(ctx, t, h)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "stale-agent", "越权历史值不得回显")
	var body t04AuthMeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	prefs := body.Data.User.Preferences.BoundAgentIDsByTenant
	require.Equal(t, []string{"agent-a"}, prefs["7"])
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"],
		"非当前工作区的键不得被当前 ACL 过滤")
}

// TestAuthMeT04FailsClosedWhenACLMissing 覆盖 AC-29/D41：
// 解析器缺失时页面仍可打开，但当前工作区的历史绑定整体不回显。
func TestAuthMeT04FailsClosedWhenACLMissing(t *testing.T) {
	h := newT04AuthMeHandler(t04HistoricBindings())
	ctx := t04CallerOnlyContext("u-1", 7, nil)

	w := serveT04AuthMe(ctx, t, h)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "stale-agent")
	require.NotContains(t, w.Body.String(), "agent-a")
	var body t04AuthMeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	prefs := body.Data.User.Preferences.BoundAgentIDsByTenant
	require.Empty(t, prefs["7"], "解析器缺失时当前工作区不得回显任何绑定")
	require.Equal(t, []string{"other-tenant-agent"}, prefs["8"])
}

// TestAuthMeT04NoLongerFallsBackToCallerTenant 覆盖 M8：
// 活动租户只认 TenantIDContextKey，缺失时不再用 Caller.TenantID 兜底。
// 认证中间件生产路径两者都写；这里构造「只有 Caller」证明回退已删除。
func TestAuthMeT04NoLongerFallsBackToCallerTenant(t *testing.T) {
	h := newT04AuthMeHandler(t04HistoricBindings())
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 7, UserID: "u-1", Role: types.TenantRoleViewer,
	})
	ctx = access.WithKBReadACL(ctx, &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-a": {}},
	}})

	w := serveT04AuthMe(ctx, t, h)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	// 旧行为会回退到 Caller.TenantID=7 并把 stale-agent 过滤掉；新行为不
	// 确定活动租户就不做过滤，历史值保持原样（页面刷新后可被后续列表纠正）。
	require.Contains(t, w.Body.String(), "stale-agent",
		"缺少租户上下文时不得用 Caller.TenantID 回退过滤")
	var body t04AuthMeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	prefs := body.Data.User.Preferences.BoundAgentIDsByTenant
	require.Equal(t, []string{"agent-a", "stale-agent"}, prefs["7"])
}

// TestBoundAgentBindingSourceHasNoShellSwitch 覆盖 D41 源码面：
// 绑定校验不得读取 single_tenant 外壳开关（ACL 恒生效）。
func TestBoundAgentBindingSourceHasNoShellSwitch(t *testing.T) {
	src, err := os.ReadFile("preferences_agent_binding.go")
	require.NoError(t, err)
	code := string(src)
	for _, forbidden := range []string{"single_tenant", "SingleTenant", "IsEnabled()"} {
		require.NotContainsf(t, code, forbidden,
			"preferences_agent_binding.go 不得引用外壳开关 %q（D41）", forbidden)
	}
}

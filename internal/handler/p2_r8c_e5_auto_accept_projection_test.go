package handler

// P2 R8c 红阶段（E5，沿用 Codex #5 / C5）：GET /auth/me 的
// capabilities.auto_accept_invitation 必须与单租户下真实生效值一致。
//
// 单租户外壳开启时 tenant_invitation.go 会跳过自动加入、一律生成 pending
// 邀请，因此投影必须为 false；外壳关闭时保留原始配置（守卫）。
// 当前 handler 直接回显 system_settings 原值 → 首例预期红。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type p2R8CE5MePayload struct {
	Success bool `json:"success"`
	Data    struct {
		Capabilities struct {
			AutoAcceptInvitation bool `json:"auto_accept_invitation"`
		} `json:"capabilities"`
	} `json:"data"`
}

func p2R8CE5AuthMe(
	t *testing.T, autoAccept, shellEnabled bool,
) p2R8CE5MePayload {
	t.Helper()
	h := &AuthHandler{
		configInfo: &config.Config{
			Tenant: &config.TenantConfig{EnableCrossTenantAccess: false},
		},
		userService: &t08AuthUserService{
			user: &types.User{
				ID: "p2-r8c-e5", Email: "e5@example.com",
				TenantID: 10024, IsActive: true,
			},
		},
		// 外壳关闭时 /auth/me 会回退 home 租户并查询租户信息，需要只读替身。
		tenantService:    &r2ScopeTenantService{},
		systemSettingSvc: &autoAcceptSettingSvc{enabled: autoAccept},
	}
	// 受限会话：上下文没有活动租户（tenantless），外壳开启时不回退 home。
	h.singleTenant = r2ScopeShell{enabled: shellEnabled}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/auth/me", h.GetCurrentUser)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/me", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var payload p2R8CE5MePayload
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	return payload
}

// E5-BE-1（预期红）：外壳开启 + 设置 true → 投影必须为 false（实际一律
// pending 邀请，开关不生效）。
func TestP2R8CE5AutoAcceptProjectionDisabledInSingleTenant(t *testing.T) {
	payload := p2R8CE5AuthMe(t, true, true)
	require.False(t, payload.Data.Capabilities.AutoAcceptInvitation,
		"单租户外壳开启时 auto_accept 实际不生效，/auth/me 必须投影 false")
}

// E5-BE-2（守卫）：外壳关闭 + 设置 true → 保持原始 true。
func TestP2R8CE5AutoAcceptProjectionRetainedWhenShellDisabled(t *testing.T) {
	payload := p2R8CE5AuthMe(t, true, false)
	require.True(t, payload.Data.Capabilities.AutoAcceptInvitation,
		"外壳关闭时必须保留原始 auto_accept 配置")
}

// E5-BE-3（守卫）：外壳开启 + 设置 false → false。
func TestP2R8CE5AutoAcceptProjectionOffStaysOff(t *testing.T) {
	payload := p2R8CE5AuthMe(t, false, true)
	require.False(t, payload.Data.Capabilities.AutoAcceptInvitation,
		"设置为 false 时投影必须为 false")
}

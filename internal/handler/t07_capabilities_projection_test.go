package handler

// P2 T07 票级验收：能力投影 single_tenant（AC-1 / AC-26 / T07-4）。
// 断言行为：字段真实出现在 JSON 中、取值随注入开关变化、既有能力矩阵不被改写。
// 复用 capabilities_test.go 的 capabilitiesUserService / newCapabilitiesRouter /
// capabilityNames，不改既有用例。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// t07ShellSwitch 实现 handler 内的消费接口，模拟容器注入的外壳服务。
type t07ShellSwitch struct {
	enabled    bool
	defaultID  uint64
	platformID uint64
	role       string
}

func (s t07ShellSwitch) IsEnabled() bool         { return s.enabled }
func (s t07ShellSwitch) DefaultTenantID() uint64 { return s.defaultID }
func (s t07ShellSwitch) PlatformTenantID() uint64 {
	return s.platformID
}
func (s t07ShellSwitch) DefaultRole() string { return s.role }

type t07CapabilitiesPayload struct {
	Success bool `json:"success"`
	Data    struct {
		Role          string   `json:"role"`
		IsSystemAdmin bool     `json:"is_system_admin"`
		SingleTenant  bool     `json:"single_tenant"`
		Capabilities  []string `json:"capabilities"`
	} `json:"data"`
}

func t07CapabilitiesRequest(t *testing.T, r http.Handler) (*httptest.ResponseRecorder, t07CapabilitiesPayload) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/capabilities", nil))

	var payload t07CapabilitiesPayload
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	}
	return w, payload
}

func TestT07CapabilitiesSingleTenantProjection(t *testing.T) {
	cases := []struct {
		name    string
		attach  bool
		enabled bool
		want    bool
	}{
		{"unwired defaults true (D47)", false, false, true},
		{"explicit true", true, true, true},
		{"explicit false", true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &AuthHandler{userService: &capabilitiesUserService{
				user: &types.User{ID: "caller"},
			}}
			if tc.attach {
				h.singleTenant = t07ShellSwitch{
					enabled: tc.enabled, defaultID: 10024, platformID: 10000, role: "viewer",
				}
			}
			r := newCapabilitiesRouter(h, types.TenantRoleOwner, false)

			w, payload := t07CapabilitiesRequest(t, r)

			require.Equal(t, http.StatusOK, w.Code)
			require.True(t, payload.Success)
			require.Equal(t, tc.want, payload.Data.SingleTenant)
			// 字段必须真实出现在 JSON 里，而不是被 omitempty 吞掉。
			var raw map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
			data, ok := raw["data"].(map[string]any)
			require.True(t, ok)
			require.Contains(t, data, "single_tenant")
			require.Equal(t, tc.want, data["single_tenant"])
		})
	}
}

func TestT07CapabilitiesMatrixUnchangedByShellSwitch(t *testing.T) {
	roles := []types.TenantRole{
		types.TenantRoleOwner, types.TenantRoleAdmin,
		types.TenantRoleContributor, types.TenantRoleViewer,
	}
	type combo struct {
		role    types.TenantRole
		sys     bool
		enabled bool
	}
	var combos []combo
	for _, enabled := range []bool{true, false} {
		for _, role := range roles {
			for _, sys := range []bool{false, true} {
				combos = append(combos, combo{role, sys, enabled})
			}
		}
	}
	for _, c := range combos {
		name := fmt.Sprintf("%s/sys=%t/enabled=%t", c.role, c.sys, c.enabled)
		t.Run(name, func(t *testing.T) {
			h := &AuthHandler{userService: &capabilitiesUserService{
				user: &types.User{ID: "caller", IsSystemAdmin: c.sys},
			}}
			h.singleTenant = t07ShellSwitch{enabled: c.enabled, defaultID: 10024, platformID: 10000, role: "viewer"}
			r := newCapabilitiesRouter(h, c.role, c.sys)

			_, payload := t07CapabilitiesRequest(t, r)

			require.Equal(t, string(c.role), payload.Data.Role)
			require.Equal(t, c.sys, payload.Data.IsSystemAdmin)
			require.Equal(t, c.enabled, payload.Data.SingleTenant)
			require.ElementsMatch(t,
				capabilityNames(types.CapabilitiesFor(c.role, c.sys)),
				payload.Data.Capabilities,
				"外壳开关不得改写既有能力矩阵（AC-12b）")
		})
	}
}

func TestT07CapabilitiesUnauthenticatedWithShell(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AuthHandler{
		userService:  &capabilitiesUserService{err: errors.New("no authenticated user")},
		singleTenant: t07ShellSwitch{enabled: true},
	}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/api/v1/auth/capabilities", h.GetCapabilities)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/capabilities", nil))

	require.Equal(t, http.StatusUnauthorized, w.Code)
}

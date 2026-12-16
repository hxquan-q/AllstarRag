package service

// P2 T07 票级验收：外壳服务 NewSingleTenantService 的投影行为（T07-2 / D47）。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestT07SingleTenantServiceDefaults(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
	}{
		{"nil config", nil},
		{"nil section", &config.Config{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewSingleTenantService(tc.cfg)

			require.NotNil(t, svc)
			require.True(t, svc.IsEnabled(), "D47：未配置时默认 true")
			require.Equal(t, uint64(10024), svc.DefaultTenantID())
			require.Equal(t, uint64(10000), svc.PlatformTenantID())
			require.Equal(t, string(types.TenantRoleViewer), svc.DefaultRole())
		})
	}
}

func TestT07SingleTenantServiceExplicitConfig(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		t.Run(map[bool]string{true: "enabled_true", false: "enabled_false"}[enabled], func(t *testing.T) {
			cfg := &config.Config{SingleTenant: &config.SingleTenantConfig{
				Enabled:          &enabled,
				DefaultTenantID:  20001,
				PlatformTenantID: 20000,
				DefaultRole:      string(types.TenantRoleViewer),
			}}

			svc := NewSingleTenantService(cfg)

			require.Equal(t, enabled, svc.IsEnabled())
			require.Equal(t, uint64(20001), svc.DefaultTenantID())
			require.Equal(t, uint64(20000), svc.PlatformTenantID())
			require.Equal(t, string(types.TenantRoleViewer), svc.DefaultRole())
		})
	}
}

// TestT07SingleTenantServiceEnabledNilDefaultsTrue 覆盖「段存在但未写 enabled」。
func TestT07SingleTenantServiceEnabledNilDefaultsTrue(t *testing.T) {
	cfg := &config.Config{SingleTenant: &config.SingleTenantConfig{
		DefaultTenantID:  10024,
		PlatformTenantID: 10000,
	}}
	require.True(t, NewSingleTenantService(cfg).IsEnabled(), "D47：enabled 缺省 true")
}

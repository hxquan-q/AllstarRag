package config

// P2 T07 票级验收：single_tenant 配置在加载/校验路径上的合法与非法（T07-3 / D47 / D52）。
// 直接复刻 LoadConfig 的顺序：applySingleTenantDefaults -> ValidateConfig。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestT07LoadPathMissingSectionIsValid(t *testing.T) {
	cfg := &Config{}
	applySingleTenantDefaults(cfg)

	require.NoError(t, ValidateConfig(cfg), "整段缺失必须可直接启动")
	require.True(t, cfg.SingleTenant.IsEnabled())
	require.Equal(t, uint64(10024), cfg.SingleTenant.DefaultTenantID)
	require.Equal(t, uint64(10000), cfg.SingleTenant.PlatformTenantID)
	require.Equal(t, string(types.TenantRoleViewer), cfg.SingleTenant.DefaultRole)
}

func TestT07LoadPathRejectsInvalidSection(t *testing.T) {
	valid := func() *Config {
		enabled := true
		return &Config{SingleTenant: &SingleTenantConfig{
			Enabled:          &enabled,
			DefaultTenantID:  10024,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		}}
	}
	cases := []struct {
		name   string
		mutate func(*SingleTenantConfig)
	}{
		{"default id zero", func(c *SingleTenantConfig) { c.DefaultTenantID = 0 }},
		{"platform id zero", func(c *SingleTenantConfig) { c.PlatformTenantID = 0 }},
		{"ids equal", func(c *SingleTenantConfig) { c.PlatformTenantID = c.DefaultTenantID }},
		{"role admin", func(c *SingleTenantConfig) { c.DefaultRole = string(types.TenantRoleAdmin) }},
		{"role owner", func(c *SingleTenantConfig) { c.DefaultRole = string(types.TenantRoleOwner) }},
		{"role contributor", func(c *SingleTenantConfig) { c.DefaultRole = string(types.TenantRoleContributor) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid()
			tc.mutate(cfg.SingleTenant)
			applySingleTenantDefaults(cfg)

			err := ValidateConfig(cfg)
			require.Error(t, err, "非法 single_tenant 必须让启动失败")
			require.Contains(t, err.Error(), "single_tenant")
		})
	}
}

func TestT07LoadPathExplicitFalseIsValid(t *testing.T) {
	disabled := false
	cfg := &Config{SingleTenant: &SingleTenantConfig{
		Enabled:          &disabled,
		DefaultTenantID:  10024,
		PlatformTenantID: 10000,
		DefaultRole:      string(types.TenantRoleViewer),
	}}
	applySingleTenantDefaults(cfg)

	require.NoError(t, ValidateConfig(cfg))
	require.False(t, cfg.SingleTenant.IsEnabled())
}

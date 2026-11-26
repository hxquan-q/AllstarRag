package config

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// T01：single_tenant 配置骨架。
//
// 缺段时按代码默认值生效（enabled=true、10024/10000、viewer），保证既有
// 不带该段的 config.yaml 可直接启动；出现该段时非法 ID 组合/角色必须让
// 启动校验失败（T01 验收条件 4 / D41 / D47）。

func TestApplySingleTenantDefaultsWhenSectionMissing(t *testing.T) {
	cfg := &Config{}
	applySingleTenantDefaults(cfg)

	require.NotNil(t, cfg.SingleTenant)
	require.NotNil(t, cfg.SingleTenant.Enabled, "缺段时 enabled 必须落为显式 true")
	require.True(t, cfg.SingleTenant.IsEnabled())
	require.Equal(t, uint64(10024), cfg.SingleTenant.DefaultTenantID)
	require.Equal(t, uint64(10000), cfg.SingleTenant.PlatformTenantID)
	require.Equal(t, string(types.TenantRoleViewer), cfg.SingleTenant.DefaultRole)
	require.NoError(t, cfg.SingleTenant.Validate())
}

func TestApplySingleTenantDefaultsKeepsExplicitSection(t *testing.T) {
	// 段存在但只写了 default_role 为空：只补 role，不覆盖租户 ID。
	cfg := &Config{SingleTenant: &SingleTenantConfig{
		DefaultTenantID:  20001,
		PlatformTenantID: 20000,
	}}
	applySingleTenantDefaults(cfg)

	require.Equal(t, uint64(20001), cfg.SingleTenant.DefaultTenantID)
	require.Equal(t, uint64(20000), cfg.SingleTenant.PlatformTenantID)
	require.Equal(t, string(types.TenantRoleViewer), cfg.SingleTenant.DefaultRole)
	// 段存在但未写 enabled：IsEnabled 仍默认 true。
	require.Nil(t, cfg.SingleTenant.Enabled)
	require.True(t, cfg.SingleTenant.IsEnabled())
}

func TestSingleTenantEnabledExplicitFalse(t *testing.T) {
	disabled := false
	cfg := &SingleTenantConfig{Enabled: &disabled}
	require.False(t, cfg.IsEnabled())

	// nil 接收者也要安全地默认 true。
	var nilCfg *SingleTenantConfig
	require.True(t, nilCfg.IsEnabled())
}

func TestSingleTenantYAMLParsesExplicitFalse(t *testing.T) {
	// 走真实 YAML 解析，验证 enabled: false 落成非 nil 指针而非被默认值吞掉。
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`
single_tenant:
  enabled: false
  default_tenant_id: 20001
  platform_tenant_id: 20000
  default_role: contributor
`), &cfg))
	require.NotNil(t, cfg.SingleTenant)
	require.False(t, cfg.SingleTenant.IsEnabled())
	require.Equal(t, uint64(20001), cfg.SingleTenant.DefaultTenantID)
	require.Equal(t, string(types.TenantRoleContributor), cfg.SingleTenant.DefaultRole)
	require.NoError(t, cfg.SingleTenant.Validate())
}

func TestSingleTenantValidateRejectsInvalidConfig(t *testing.T) {
	valid := func() *SingleTenantConfig {
		enabled := true
		return &SingleTenantConfig{
			Enabled:          &enabled,
			DefaultTenantID:  10024,
			PlatformTenantID: 10000,
			DefaultRole:      string(types.TenantRoleViewer),
		}
	}

	for _, tc := range []struct {
		name    string
		mutate  func(*SingleTenantConfig)
		wantErr bool
	}{
		{"valid defaults", func(*SingleTenantConfig) {}, false},
		{"default tenant id zero", func(c *SingleTenantConfig) { c.DefaultTenantID = 0 }, true},
		{"platform tenant id zero", func(c *SingleTenantConfig) { c.PlatformTenantID = 0 }, true},
		{"ids equal", func(c *SingleTenantConfig) { c.PlatformTenantID = c.DefaultTenantID }, true},
		{"invalid role", func(c *SingleTenantConfig) { c.DefaultRole = "superuser" }, true},
		{"admin role rejected", func(c *SingleTenantConfig) { c.DefaultRole = string(types.TenantRoleAdmin) }, true},
		{"owner role rejected", func(c *SingleTenantConfig) { c.DefaultRole = string(types.TenantRoleOwner) }, true},
		{"contributor role allowed", func(c *SingleTenantConfig) {
			c.DefaultRole = string(types.TenantRoleContributor)
		}, false},
		{"empty role allowed", func(c *SingleTenantConfig) { c.DefaultRole = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := valid()
			tc.mutate(c)
			err := c.Validate()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}

	// nil 段视为合法（LoadConfig 已填默认值）。
	var nilCfg *SingleTenantConfig
	require.NoError(t, nilCfg.Validate())
}

// TestValidateConfigFailsOnInvalidSingleTenant 验证启动校验入口会拦住非法配置。
func TestValidateConfigFailsOnInvalidSingleTenant(t *testing.T) {
	cfg := &Config{SingleTenant: &SingleTenantConfig{
		DefaultTenantID:  10024,
		PlatformTenantID: 10024, // 与主空间相同：非法
		DefaultRole:      string(types.TenantRoleViewer),
	}}
	err := ValidateConfig(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "single_tenant")

	cfg.SingleTenant.PlatformTenantID = 10000
	require.NoError(t, ValidateConfig(cfg))
}

package config

// CP3 修复红阶段 F9（D52）：single_tenant.default_role 只允许 viewer。
// admin / owner / contributor 一律启动校验失败；viewer 通过；默认值保持 viewer。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func cp3SingleTenantWithRole(role string) *SingleTenantConfig {
	enabled := true
	return &SingleTenantConfig{
		Enabled:          &enabled,
		DefaultTenantID:  10024,
		PlatformTenantID: 10000,
		DefaultRole:      role,
	}
}

func TestCP3F9DefaultRoleOnlyViewer(t *testing.T) {
	require.NoError(t, cp3SingleTenantWithRole(string(types.TenantRoleViewer)).Validate(),
		"viewer 必须通过")

	for _, role := range []string{
		string(types.TenantRoleAdmin),
		string(types.TenantRoleOwner),
		string(types.TenantRoleContributor),
	} {
		err := cp3SingleTenantWithRole(role).Validate()
		require.Errorf(t, err, "default_role=%q 必须启动校验失败（D52）", role)
		require.Contains(t, err.Error(), "viewer", "错误信息必须说明只允许 viewer")
	}
}

// TestCP3F9DefaultRoleDefaultsToViewer 防回归：整段缺失时默认值仍是 viewer。
func TestCP3F9DefaultRoleDefaultsToViewer(t *testing.T) {
	cfg := &Config{}
	applySingleTenantDefaults(cfg)
	require.NotNil(t, cfg.SingleTenant)
	require.Equal(t, string(types.TenantRoleViewer), cfg.SingleTenant.DefaultRole)
	require.NoError(t, cfg.SingleTenant.Validate())
}

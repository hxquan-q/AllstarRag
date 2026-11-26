package config

import (
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// 单租户配置的代码缺省值（D47）。整段 single_tenant 缺失时按这组值生效，
// 保证既有不带该段的 config.yaml 可直接启动。
const (
	// DefaultSingleTenantTenantID 是单租户主空间 10024。
	DefaultSingleTenantTenantID uint64 = 10024
	// DefaultSingleTenantPlatformTenantID 是平台资源空间 10000，
	// 与内置模型租户 DefaultBuiltinModelTenantID 相同。
	DefaultSingleTenantPlatformTenantID uint64 = 10000
)

// SingleTenantConfig 是单租户外壳的配置段。
//
// Enabled 只控制外壳行为（注册、登录过滤、切换、建空间、前端入口）；
// 知识库与 agent 的 ACL 恒生效，不读这个开关（D41 / AC-26）。
//
// Enabled 用指针区分“未配置”和“显式 false”：nil 时代码默认 true（D47），
// 避免宿主机漏配把单租户外壳静默关掉；只有明确写 false 才回退多空间。
type SingleTenantConfig struct {
	Enabled *bool `yaml:"enabled" json:"enabled"`
	// DefaultTenantID 是单租户主空间（10024）。
	DefaultTenantID uint64 `yaml:"default_tenant_id" json:"default_tenant_id"`
	// PlatformTenantID 是平台资源空间（10000），任何用户侧列表都不展示。
	PlatformTenantID uint64 `yaml:"platform_tenant_id" json:"platform_tenant_id"`
	// DefaultRole 是新注册用户加入 DefaultTenantID 时的角色。
	DefaultRole string `yaml:"default_role" json:"default_role"`
}

// IsEnabled 返回有效开关值：未配置 config 段或未写 enabled 时默认 true（D47）。
func (c *SingleTenantConfig) IsEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// Validate 校验 single_tenant 配置。
//
// 整段缺失（nil）视为合法：LoadConfig 已在 applySingleTenantDefaults 里填入
// 代码默认值；直接构造 Config 的调用方不经过校验也不应被阻断。出现该段时
// 要求租户 ID 均 > 0 且互不相同；default_role 非空时只允许自助注册的
// viewer / contributor，拒绝 admin / owner（D18）。
func (c *SingleTenantConfig) Validate() error {
	if c == nil {
		return nil
	}

	var errs []string
	if c.DefaultTenantID == 0 {
		errs = append(errs, "single_tenant.default_tenant_id 必须 > 0")
	}
	if c.PlatformTenantID == 0 {
		errs = append(errs, "single_tenant.platform_tenant_id 必须 > 0")
	}
	if c.DefaultTenantID != 0 && c.DefaultTenantID == c.PlatformTenantID {
		errs = append(errs, "single_tenant.default_tenant_id 与 platform_tenant_id 不能相同")
	}
	if role := strings.TrimSpace(c.DefaultRole); role != "" &&
		role != string(types.TenantRoleViewer) && role != string(types.TenantRoleContributor) {
		errs = append(errs, fmt.Sprintf(
			"single_tenant.default_role 只允许 viewer 或 contributor: %q", role))
	}

	if len(errs) > 0 {
		return fmt.Errorf("single_tenant 配置错误: %s", strings.Join(errs, "; "))
	}
	return nil
}

// applySingleTenantDefaults 补 single_tenant 段的默认值。
//
// 整段缺失时创建完整默认段（enabled=true、10024、10000、viewer）；
// 段存在时只补 default_role，不补租户 ID——显式写 0 仍要由 Validate 拦下。
func applySingleTenantDefaults(cfg *Config) {
	// 唯一的调用方 LoadConfig 传的是 &cfg，入口已保证非 nil。
	if cfg.SingleTenant == nil {
		enabled := true
		cfg.SingleTenant = &SingleTenantConfig{
			Enabled:          &enabled,
			DefaultTenantID:  DefaultSingleTenantTenantID,
			PlatformTenantID: DefaultSingleTenantPlatformTenantID,
			DefaultRole:      string(types.TenantRoleViewer),
		}
		return
	}
	if strings.TrimSpace(cfg.SingleTenant.DefaultRole) == "" {
		cfg.SingleTenant.DefaultRole = string(types.TenantRoleViewer)
	}
}

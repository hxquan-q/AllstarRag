package service

import (
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// singleTenantService 把启动时加载的外壳配置收敛成只读投影。
//
// 配置由 LoadConfig 完成默认值填充与 Validate 校验，本服务不再解释
// yaml 语义，只向 handler 提供统一的读取入口（T07-5 / D41）。
type singleTenantService struct {
	cfg *config.SingleTenantConfig
}

// NewSingleTenantService 由容器注入 *config.Config 构造外壳服务。
func NewSingleTenantService(cfg *config.Config) interfaces.SingleTenantService {
	if cfg == nil {
		return &singleTenantService{}
	}
	return &singleTenantService{cfg: cfg.SingleTenant}
}

// IsEnabled 委托给配置自身的有效值判定：未配置时默认 true（D47）。
func (s *singleTenantService) IsEnabled() bool {
	return s.cfg.IsEnabled()
}

// DefaultTenantID 返回默认空间 ID；整段配置缺失时用代码缺省值。
func (s *singleTenantService) DefaultTenantID() uint64 {
	if s.cfg == nil {
		return config.DefaultSingleTenantTenantID
	}
	return s.cfg.DefaultTenantID
}

// PlatformTenantID 返回平台资源空间 ID；整段配置缺失时用代码缺省值。
func (s *singleTenantService) PlatformTenantID() uint64 {
	if s.cfg == nil {
		return config.DefaultSingleTenantPlatformTenantID
	}
	return s.cfg.PlatformTenantID
}

// DefaultRole 返回注册默认角色；整段配置缺失时用 viewer。
func (s *singleTenantService) DefaultRole() string {
	if s.cfg == nil {
		return string(types.TenantRoleViewer)
	}
	return s.cfg.DefaultRole
}

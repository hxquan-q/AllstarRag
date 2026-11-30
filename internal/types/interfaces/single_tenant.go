package interfaces

// SingleTenantService 是单租户外壳开关的唯一读取入口。
//
// 外壳行为（注册、登录过滤、切换、建空间、前端入口）与能力投影都从这里
// 读取开关和默认空间；handler 不再直接读 config.SingleTenantConfig（T07-5）。
// 知识库与 agent 的 ACL 不读这个开关，恒生效（D41 / AC-26）。
type SingleTenantService interface {
	// IsEnabled 返回有效开关值；未配置时默认 true（D47）。
	IsEnabled() bool
	// DefaultTenantID 返回单租户主空间 ID。
	DefaultTenantID() uint64
	// PlatformTenantID 返回平台资源空间 ID，用户侧列表不得展示。
	PlatformTenantID() uint64
	// DefaultRole 返回新用户加入默认空间时的角色。
	DefaultRole() string
}

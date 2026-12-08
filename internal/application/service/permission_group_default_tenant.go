package service

import "github.com/Tencent/WeKnora/internal/types/interfaces"

// WithSingleTenantService 注入主空间 ID 来源（A3）。这里只取
// DefaultTenantID，不看外壳是否开启：外壳关闭时默认空间仍按 ACL（D41）。
// 单独成文件是为了让 permission_group.go 不出现外壳开关标识（T02 AC-6）。
func (s *PermissionGroupService) WithSingleTenantService(svc interfaces.SingleTenantService) {
	s.defaultTenant = svc
}

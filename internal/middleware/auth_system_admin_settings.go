package middleware

// P2 R8c（E3）：无空间系统管理员的窄放行名单。
//
// authenticateJWTUser 在 targetTenantID == 0 时只放行身份级接口，其余一律
// 409 TENANT_REQUIRED。系统管理员若没有任何空间成员关系，仍需要访问平台
// 设置页；单租户外壳开启时，这里只放行设置读写的五个接口，其余
// /system/admin/* 继续 409。放行后权限仍由路由组 g.SystemAdmin() 判定，
// attachTenantlessUserContext 已把 SystemAdmin 标记写入会话上下文。
//
// 刻意不按整个 /system/admin/ 前缀放开：平台账号、运行时队列等接口可能
// 依赖空间上下文或需要更细的权限，保持原有 fail-closed 行为。

import (
	"net/http"
	"strings"
)

const systemAdminSettingsPrefix = "/api/v1/system/admin/settings"

// isSystemAdminSettingsAPI 精确匹配设置相关路由：
//
//	GET            /api/v1/system/admin/settings
//	GET            /api/v1/system/admin/settings-summary
//	GET|PUT|DELETE /api/v1/system/admin/settings/{key}
//
// 先做全路径相等判断，再做带 key 的前缀判断；POST 等其他方法一律不匹配，
// 避免把同前缀的新增接口带进放行面。
func isSystemAdminSettingsAPI(path, method string) bool {
	path = strings.TrimSuffix(strings.TrimSpace(path), "/")
	switch path {
	case systemAdminSettingsPrefix:
		return method == http.MethodGet
	case systemAdminSettingsPrefix + "-summary":
		return method == http.MethodGet
	}
	keyPrefix := systemAdminSettingsPrefix + "/"
	if !strings.HasPrefix(path, keyPrefix) {
		return false
	}
	if strings.TrimPrefix(path, keyPrefix) == "" {
		return false
	}
	switch method {
	case http.MethodGet, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

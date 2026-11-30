package handler

// 单租户外壳：租户列表隐藏平台资源空间（T08 / AC-1）。
//
// 只过滤展示，不删除上游多空间代码；开关关闭时原样返回。

import (
	"github.com/Tencent/WeKnora/internal/types"
)

// platformTenantHidden 返回需要从用户侧列表隐藏的平台空间 ID；0 表示不过滤。
func (h *TenantHandler) platformTenantHidden() uint64 {
	if !h.tenantShellEnabled() || h.singleTenant == nil {
		return 0
	}
	return h.singleTenant.PlatformTenantID()
}

// filterPlatformTenant 从列表里去掉平台资源空间。
func (h *TenantHandler) filterPlatformTenant(tenants []*types.Tenant) []*types.Tenant {
	platformID := h.platformTenantHidden()
	if platformID == 0 {
		return tenants
	}
	out := make([]*types.Tenant, 0, len(tenants))
	for _, tenant := range tenants {
		if tenant == nil || tenant.ID == platformID {
			continue
		}
		out = append(out, tenant)
	}
	return out
}

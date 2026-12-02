package handler

// 单租户外壳：租户列表隐藏平台资源空间（T08 / AC-1）。
//
// 只过滤展示，不删除上游多空间代码；开关关闭时原样返回。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// tenantSearchExcluder 是服务层「查询层排除指定空间」的可选能力。真实
// tenantService 实现它；只实现基础接口的测试替身/旧装配回退到本页过滤。
type tenantSearchExcluder interface {
	SearchTenantsExcluding(
		ctx context.Context,
		keyword string,
		tenantID, excludeID uint64,
		page, pageSize int,
	) ([]*types.Tenant, int64, error)
}

// platformTenantExists 判断平台资源空间是否真实存在（按主键读取）。
// 供不支持查询层排除的旧服务修正用户侧搜索结果总数。
func (h *TenantHandler) platformTenantExists(ctx context.Context, platformID uint64) bool {
	if platformID == 0 {
		return false
	}
	tenants, err := h.service.GetTenantsByIDs(ctx, []uint64{platformID})
	if err != nil {
		return false
	}
	return tenants[platformID] != nil
}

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

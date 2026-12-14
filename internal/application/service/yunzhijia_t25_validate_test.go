package service

// T25 红阶段（P5 发布阻塞修复）：单租户开启后，云之家同步只校验默认空间 10024，
// 不再要求 TenantHR(10022) 存在；外壳关闭/未接线时保持旧口径，10022 缺失仍 FAIL。

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// 单租户开启 + 默认空间 10024 存在 + 10022 不存在 → PASS。
// 现状：validateTargetTenants 仍查询 [10024, 10022]，因 10022 缺失返回错误。
func TestT25ValidateTargetTenantsSingleTenantOnlyChecksDefault(t *testing.T) {
	cfg := yzjT05Config(2, true)
	svc := NewYunzhijiaSyncService(cfg, nil, nil, nil, nil)
	svc.WithSingleTenantService(&yzjT10SingleTenant{enabled: true, defaultID: 10024})
	stub := &yzjSyncTenantServiceStub{tenants: map[uint64]*types.Tenant{
		10024: {ID: 10024},
	}}
	svc.WithTenantService(stub)

	err := svc.validateTargetTenants(context.Background())
	require.NoError(t, err, "单租户开启时只应校验 10024，不得因 10022 不存在整轮失败")
	require.Equal(t, []uint64{10024}, stub.ids, "单租户开启时只允许查询默认空间")
}

// 守卫：外壳显式关闭 + 10022 不存在 → 仍 FAIL。
func TestT25ValidateTargetTenantsShellDisabledStillChecksHR(t *testing.T) {
	cfg := yzjT05Config(2, true)
	svc := NewYunzhijiaSyncService(cfg, nil, nil, nil, nil)
	svc.WithSingleTenantService(&yzjT10SingleTenant{enabled: false, defaultID: 10024})
	svc.WithTenantService(&yzjSyncTenantServiceStub{tenants: map[uint64]*types.Tenant{
		10024: {ID: 10024},
	}})

	err := svc.validateTargetTenants(context.Background())
	require.Error(t, err, "外壳关闭时 10022 缺失必须继续拒绝整轮同步")
	require.Contains(t, err.Error(), "10022")
}

// 守卫：外壳未接线（nil）+ 10022 不存在 → 仍 FAIL。
func TestT25ValidateTargetTenantsNilShellStillChecksHR(t *testing.T) {
	cfg := yzjT05Config(2, true)
	svc := NewYunzhijiaSyncService(cfg, nil, nil, nil, nil)
	svc.WithTenantService(&yzjSyncTenantServiceStub{tenants: map[uint64]*types.Tenant{
		10024: {ID: 10024},
	}})

	err := svc.validateTargetTenants(context.Background())
	require.Error(t, err, "外壳未接线时必须保持 TenantDefault + TenantHR 旧校验")
	require.Contains(t, err.Error(), "10022")
}

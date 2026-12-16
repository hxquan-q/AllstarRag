package service

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：M7-2。
//
// 合并报告 M7 要求删除生产走不到的回退：服务层仓储不支持查询层排除时，
// 必须直接返回错误，而不是静默回退到 SearchTenants 把平台空间带进结果。
// 本用例锁这个行为契约（handler 侧源码守卫见 handler 包同名测试）。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// p2ExtLegacyRepo 只实现主仓储接口，不实现 SearchTenantsExcluding。
type p2ExtLegacyRepo struct {
	interfaces.TenantRepository
	searchCalls int
}

func (r *p2ExtLegacyRepo) SearchTenants(
	_ context.Context, _ string, _ uint64, _, _ int,
) ([]*types.Tenant, int64, error) {
	r.searchCalls++
	return []*types.Tenant{{ID: 10000, Name: "平台资源空间"}}, 1, nil
}

// M7-2（预期红）：仓储不支持查询层排除时，服务必须报错，不得静默回退。
func TestP2ExtM7ServiceWithoutQueryExclusionReturnsError(t *testing.T) {
	repo := &p2ExtLegacyRepo{}
	svc := NewTenantService(repo, nil, nil)
	excluder, ok := svc.(interface {
		SearchTenantsExcluding(
			ctx context.Context,
			keyword string,
			tenantID, excludeID uint64,
			page, pageSize int,
		) ([]*types.Tenant, int64, error)
	})
	require.True(t, ok, "生产 tenantService 必须实现 SearchTenantsExcluding")

	items, total, err := excluder.SearchTenantsExcluding(
		context.Background(), "", 0, 10000, 1, 10)
	require.Error(t, err,
		"仓储不支持查询层排除时必须报错，不能静默回退把平台空间带进结果")
	require.Nil(t, items)
	require.Zero(t, total)
}

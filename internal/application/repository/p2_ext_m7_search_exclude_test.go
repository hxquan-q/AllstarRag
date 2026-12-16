package repository

// P2 外部审查合并修复轮（fix_round 9，CP3-FIX-P2-EXT-RED1）红阶段：M7 真实仓储。
//
// 合并报告 M7 / 原始 logic-backend M2：平台空间排除只有「旧服务回退」用例，
// 生产真正走的 repository.searchTenants(excludeID) 无用例（PITFALLS D-12：
// 替身绿、真实路径没验证）。本文件用真实 SQLite 仓储覆盖：
//   - 排除发生在 COUNT 之前，total 与实际条数一致；
//   - keyword + tenant_id 组合下排除条件同样作用于 OR 分支（括号优先级）。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type p2ExtTenantExcluder interface {
	SearchTenantsExcluding(
		ctx context.Context,
		keyword string,
		tenantID, excludeID uint64,
		page, pageSize int,
	) ([]*types.Tenant, int64, error)
}

func p2ExtSeedTenants(t *testing.T) (p2ExtTenantExcluder, *types.Tenant, *types.Tenant, *types.Tenant) {
	t.Helper()
	db := setupTestDB(t)
	platform := &types.Tenant{ID: 10000, Name: "平台资源空间", Status: "active"}
	main := &types.Tenant{ID: 10024, Name: "主系统空间", Status: "active"}
	other := &types.Tenant{ID: 20000, Name: "其他业务空间", Status: "active"}
	require.NoError(t, db.Create(platform).Error)
	require.NoError(t, db.Create(main).Error)
	require.NoError(t, db.Create(other).Error)

	repo := NewTenantRepository(db)
	excluder, ok := repo.(p2ExtTenantExcluder)
	require.True(t, ok, "生产仓储必须实现 SearchTenantsExcluding")
	return excluder, platform, main, other
}

// M7-1a（守卫，预期绿）：无关键词时排除平台空间，items 与 total 一致。
func TestP2ExtM7RepositorySearchExcludingRemovesPlatformBeforeCount(t *testing.T) {
	ctx := context.Background()
	excluder, platform, main, other := p2ExtSeedTenants(t)

	items, total, err := excluder.SearchTenantsExcluding(ctx, "", 0, platform.ID, 1, 10)
	require.NoError(t, err)
	require.Equal(t, int64(2), total, "total 必须在 COUNT 前排除平台空间")
	require.Len(t, items, 2)
	for _, item := range items {
		require.NotEqual(t, platform.ID, item.ID, "items 不得包含平台空间")
	}
	ids := map[uint64]bool{}
	for _, item := range items {
		ids[item.ID] = true
	}
	require.True(t, ids[main.ID], "业务空间必须保留")
	require.True(t, ids[other.ID], "业务空间必须保留")
	require.Equal(t, int64(len(items)), total, "total 与实际条数一致")
}

// M7-1b（守卫）：分页时 total 仍按排除后的口径，分页结果一致。
func TestP2ExtM7RepositorySearchExcludingPaginatesConsistently(t *testing.T) {
	ctx := context.Background()
	excluder, platform, _, _ := p2ExtSeedTenants(t)

	first, total, err := excluder.SearchTenantsExcluding(ctx, "", 0, platform.ID, 1, 1)
	require.NoError(t, err)
	require.Equal(t, int64(2), total)
	require.Len(t, first, 1)
	require.NotEqual(t, platform.ID, first[0].ID)

	second, total2, err := excluder.SearchTenantsExcluding(ctx, "", 0, platform.ID, 2, 1)
	require.NoError(t, err)
	require.Equal(t, int64(2), total2)
	require.Len(t, second, 1)
	require.NotEqual(t, platform.ID, second[0].ID)
	require.NotEqual(t, first[0].ID, second[0].ID)
}

// M7-1c（守卫）：keyword + tenant_id 组合下，排除条件必须同时作用于 OR
// 分支（否则 id = 平台空间 的 OR 分支会把平台空间带回来）。
func TestP2ExtM7RepositorySearchExcludingKeywordAndTenantID(t *testing.T) {
	ctx := context.Background()
	excluder, platform, _, _ := p2ExtSeedTenants(t)

	items, total, err := excluder.SearchTenantsExcluding(
		ctx, "平台", platform.ID, platform.ID, 1, 10)
	require.NoError(t, err)
	require.Empty(t, items, "keyword/tenant_id 命中平台空间时排除仍须生效")
	require.Zero(t, total, "COUNT 也必须排除平台空间")
}

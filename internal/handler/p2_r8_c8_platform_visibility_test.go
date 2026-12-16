package handler

// P2 R8 红阶段（C8，Codex #8）：平台空间在用户侧列表 / 搜索结果 / 邀请候选
// 中必须彻底隐藏，且计数与分页口径一致；平台维护能力（管理端）不受影响。
//
// 预期红：
//   - C8-1 当前空间=平台空间时 /tenants 仍返回它；
//   - C8-2 平台空间不在本页时 total 仍把它算进去（先统计后隐藏）；
//   - C8-3 组织邀请候选仍能解析出平台空间。
// 守卫：关闭外壳恢复原样；显式按平台 ID 搜索仍为空（已实现）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type r8TenantSearchService struct {
	interfaces.TenantService
	all    []*types.Tenant
	search []*types.Tenant
	total  int64

	// 记录查询层排除调用，证明 handler 走的是真实排除路径而非已删除的
	// handler 回退（platformTenantExists / 本页过滤）。
	excludingCalls     int
	excludingExcludeID uint64
}

func (s *r8TenantSearchService) ListAllTenants(context.Context) ([]*types.Tenant, error) {
	return s.all, nil
}

func (s *r8TenantSearchService) SearchTenants(
	context.Context, string, uint64, int, int,
) ([]*types.Tenant, int64, error) {
	return s.search, s.total, nil
}

// SearchTenantsExcluding 模拟真实仓储的查询层排除：items 剔除 excludeID，
// total 在计数前同样排除（平台空间最多一条）。
func (s *r8TenantSearchService) SearchTenantsExcluding(
	_ context.Context, _ string, _, excludeID uint64, _, _ int,
) ([]*types.Tenant, int64, error) {
	s.excludingCalls++
	s.excludingExcludeID = excludeID

	items := make([]*types.Tenant, 0, len(s.search))
	for _, tenant := range s.search {
		if tenant == nil || tenant.ID == excludeID {
			continue
		}
		items = append(items, tenant)
	}
	total := s.total
	if total > 0 {
		for _, tenant := range s.all {
			if tenant != nil && tenant.ID == excludeID {
				total--
				break
			}
		}
	}
	return items, total, nil
}

func (s *r8TenantSearchService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := map[uint64]*types.Tenant{}
	for _, id := range ids {
		for _, tenant := range s.all {
			if tenant.ID == id {
				out[id] = tenant
			}
		}
	}
	return out, nil
}

type r8OrgServiceForInvite struct {
	interfaces.OrganizationService
}

func (s *r8OrgServiceForInvite) IsTenantOrgAdmin(context.Context, string, uint64) (bool, error) {
	return true, nil
}

func (s *r8OrgServiceForInvite) ListTenantMembers(
	context.Context, string,
) ([]*types.OrganizationTenantMember, error) {
	return nil, nil
}

func r8TenantHandler(svc interfaces.TenantService, enabled bool) *TenantHandler {
	return &TenantHandler{service: svc, singleTenant: r2ScopeShell{enabled: enabled}}
}

// C8-1（预期红）：当前空间为平台资源空间时，用户侧 /tenants 不得展示。
func TestP2R8C8CurrentTenantListHidesPlatformSpace(t *testing.T) {
	svc := &r8TenantSearchService{all: []*types.Tenant{{ID: 10000, Name: "平台资源"}}}
	h := r8TenantHandler(svc, true)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ctx := c.Request.Context()
		ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(10000))
		ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 10000, Name: "平台资源"})
		c.Request = c.Request.WithContext(ctx)
	}, errorCapture())
	r.GET("/tenants", h.ListTenants)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tenants", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Empty(t, resp.Data.Items, "用户侧空间列表不得出现平台资源空间")
}

// C8-2：平台空间不在当前页时，total 也必须先排除平台空间。
// 走生产真实的查询层排除路径（service 实现 tenantSearchExcluder），
// 不再依赖将被删除的 handler 回退。
func TestP2R8C8SearchTotalExcludesPlatformSpace(t *testing.T) {
	// 模拟：关键词命中 1 个业务空间 + 平台空间；平台空间不在本页返回的
	// 列表中（分页顺序把它放到后页），旧实现只修正本页条数，total 仍为 2。
	svc := &r8TenantSearchService{
		all:    []*types.Tenant{{ID: 10000, Name: "平台资源"}, {ID: 10024, Name: "主系统"}},
		search: []*types.Tenant{{ID: 10024, Name: "主系统"}},
		total:  2,
	}
	h := r8TenantHandler(svc, true)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.GET("/tenants/search", h.SearchTenants)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tenants/search?keyword=%E7%B3%BB%E7%BB%9F", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp struct {
		Data struct {
			Items []map[string]any `json:"items"`
			Total int64            `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Items, 1)
	require.Equal(t, int64(1), resp.Data.Total,
		"分页总数必须按同样口径排除平台空间（不能先 Count 再过滤本页）")
	require.Equal(t, 1, svc.excludingCalls,
		"单租户开启时必须走服务层查询层排除，不能依赖 handler 回退")
	require.Equal(t, uint64(10000), svc.excludingExcludeID,
		"查询层排除必须传入平台空间 ID")
}

// C8-3（预期红）：组织邀请候选不得解析出平台资源空间。
func TestP2R8C8InviteCandidatesExcludePlatformSpace(t *testing.T) {
	tenantSvc := &r8TenantSearchService{all: []*types.Tenant{{ID: 10000, Name: "平台资源"}}}
	h := &OrganizationHandler{
		orgService:    &r8OrgServiceForInvite{},
		tenantService: tenantSvc,
	}
	// 通过可选 setter WithSingleTenantService 注入外壳（不存在时 no-op → 红）。
	// 原写法用反射设置未导出字段，CanSet() 恒为 false，外壳从未注入。
	r2WireSingleTenant(h, r2ScopeShell{enabled: true})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(10024))
		c.Request = c.Request.WithContext(ctx)
	}, errorCapture())
	r.GET("/organizations/:id/search-tenants", h.SearchTenantsForInvite)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/organizations/org-1/search-tenants?q=10000", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Empty(t, resp.Data, "邀请候选不得暴露平台资源空间")
}

// C8-4（守卫，预期绿）：关闭外壳时保持上游多空间行为。
func TestP2R8C8DisabledShellRestoresPlatformVisibility(t *testing.T) {
	svc := &r8TenantSearchService{
		all:    []*types.Tenant{{ID: 10000, Name: "平台资源"}},
		search: []*types.Tenant{{ID: 10000, Name: "平台资源"}},
		total:  1,
	}
	h := r8TenantHandler(svc, false)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.GET("/tenants/search", h.SearchTenants)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tenants/search?tenant_id=10000", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Data struct {
			Items []map[string]any `json:"items"`
			Total int64            `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Items, 1, "关闭外壳时必须恢复多空间原样")
	require.Equal(t, int64(1), resp.Data.Total)
}

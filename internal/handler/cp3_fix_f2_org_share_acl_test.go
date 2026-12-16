package handler

// CP3 修复红阶段 F2（N-M2 / GPT H1）：组织面四个读出口的 IsMine 项必须过 ACL：
//   - GET /organizations/:id/shared-knowledge-bases
//   - GET /organizations/:id/shares
//   - GET /organizations/:id/agent-shares
//   - 侧栏计数（buildResourceCountsByOrg）
// 管理员 AllowAll 全见；解析器缺失 fail-closed（5xx）。
// 基线：/shares、/agent-shares 与两个计数出口直接返回未过滤的 IsMine 项。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	cp3F2OrgID  = "org-1"
	cp3F2Tenant = uint64(7)
)

type cp3F2OrgService struct {
	interfaces.OrganizationService
}

func (cp3F2OrgService) GetTenantMember(
	context.Context, string, uint64,
) (*types.OrganizationTenantMember, error) {
	return &types.OrganizationTenantMember{Role: types.OrgRoleViewer}, nil
}

type cp3F2UserService struct {
	interfaces.UserService
}

func (cp3F2UserService) GetUserByID(_ context.Context, id string) (*types.User, error) {
	return &types.User{ID: id, Username: id}, nil
}

type cp3F2KnowledgeRepo struct{ interfaces.KnowledgeRepository }

func (cp3F2KnowledgeRepo) CountKnowledgeByKnowledgeBaseID(
	context.Context, uint64, string,
) (int64, error) {
	return 0, nil
}

type cp3F2ChunkRepo struct{ interfaces.ChunkRepository }

func (cp3F2ChunkRepo) CountChunksByKnowledgeBaseID(
	context.Context, uint64, string,
) (int64, error) {
	return 0, nil
}

type cp3F2KBShareService struct {
	interfaces.KBShareService
	shares []*types.KnowledgeBaseShare
	items  []*types.OrganizationSharedKnowledgeBaseItem
	kbIDs  map[string][]string
}

func (s *cp3F2KBShareService) ListSharesByOrganization(
	context.Context, string,
) ([]*types.KnowledgeBaseShare, error) {
	return s.shares, nil
}

func (s *cp3F2KBShareService) ListSharedKnowledgeBasesInOrganization(
	context.Context, string, uint64, types.TenantRole,
) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	return s.items, nil
}

func (s *cp3F2KBShareService) ListSharedKnowledgeBaseIDsByOrganizations(
	context.Context, []string, uint64,
) (map[string][]string, error) {
	return s.kbIDs, nil
}

type cp3F2AgentShareService struct {
	interfaces.AgentShareService
	shares []*types.AgentShare
	items  []*types.OrganizationSharedAgentItem
	byOrg  map[string][]*types.OrganizationSharedAgentItem
	counts map[string]int64
}

func (s *cp3F2AgentShareService) ListSharesByOrganization(
	context.Context, string,
) ([]*types.AgentShare, error) {
	return s.shares, nil
}

func (s *cp3F2AgentShareService) ListSharedAgentsInOrganization(
	context.Context, string, uint64, types.TenantRole,
) ([]*types.OrganizationSharedAgentItem, error) {
	return s.items, nil
}

func (s *cp3F2AgentShareService) ListSharedAgentsInOrganizations(
	context.Context, []string, uint64, types.TenantRole,
) (map[string][]*types.OrganizationSharedAgentItem, error) {
	return s.byOrg, nil
}

func (s *cp3F2AgentShareService) CountByOrganizations(
	context.Context, []string,
) (map[string]int64, error) {
	return s.counts, nil
}

func cp3F2Context(acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, cp3F2Tenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: cp3F2Tenant, UserID: "u-1", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func cp3F2ACL() access.KBReadACL {
	return &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-ok": {}},
		KBIDs:    map[string]struct{}{"kb-ok": {}},
	}}
}

func cp3F2Handler(
	kb *cp3F2KBShareService, agent *cp3F2AgentShareService,
) *OrganizationHandler {
	return &OrganizationHandler{
		orgService:         cp3F2OrgService{},
		shareService:       kb,
		agentShareService:  agent,
		userService:        cp3F2UserService{},
		knowledgeRepo:      cp3F2KnowledgeRepo{},
		chunkRepo:          cp3F2ChunkRepo{},
		customAgentService: nil,
	}
}

func cp3F2Serve(
	ctx context.Context, t *testing.T, path string,
	handler func(*gin.Context),
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	pattern := strings.Replace(path, "/organizations/"+cp3F2OrgID, "/organizations/:id", 1)
	router.GET(pattern, func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), cp3F2Tenant)
		c.Set(types.UserIDContextKey.String(), "u-1")
		c.Request = c.Request.WithContext(ctx)
		handler(c)
	})
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func cp3F2KBItem(kbID string, tenantID uint64) *types.OrganizationSharedKnowledgeBaseItem {
	return &types.OrganizationSharedKnowledgeBaseItem{
		SharedKnowledgeBaseInfo: types.SharedKnowledgeBaseInfo{
			KnowledgeBase: &types.KnowledgeBase{ID: kbID, TenantID: tenantID},
		},
		IsMine: true,
	}
}

func cp3F2AgentItem(agentID string, tenantID uint64) *types.OrganizationSharedAgentItem {
	return &types.OrganizationSharedAgentItem{
		SharedAgentInfo: types.SharedAgentInfo{
			Agent: &types.CustomAgent{ID: agentID, TenantID: tenantID},
		},
		IsMine: true,
	}
}

func cp3F2KBShares() *cp3F2KBShareService {
	share := &types.KnowledgeBaseShare{
		ID: "share-kb-secret", KnowledgeBaseID: "kb-secret", OrganizationID: cp3F2OrgID,
		SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
		KnowledgeBase: &types.KnowledgeBase{ID: "kb-secret", TenantID: cp3F2Tenant},
	}
	shareOK := &types.KnowledgeBaseShare{
		ID: "share-kb-ok", KnowledgeBaseID: "kb-ok", OrganizationID: cp3F2OrgID,
		SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
		KnowledgeBase: &types.KnowledgeBase{ID: "kb-ok", TenantID: cp3F2Tenant},
	}
	return &cp3F2KBShareService{
		shares: []*types.KnowledgeBaseShare{shareOK, share},
		items: []*types.OrganizationSharedKnowledgeBaseItem{
			cp3F2KBItem("kb-ok", cp3F2Tenant),
			cp3F2KBItem("kb-secret", cp3F2Tenant),
		},
		kbIDs: map[string][]string{cp3F2OrgID: {"kb-ok", "kb-secret"}},
	}
}

func cp3F2AgentShares() *cp3F2AgentShareService {
	shareOK := &types.AgentShare{
		ID: "share-agent-ok", AgentID: "agent-ok", OrganizationID: cp3F2OrgID,
		SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
		Agent: &types.CustomAgent{ID: "agent-ok", TenantID: cp3F2Tenant},
	}
	shareSecret := &types.AgentShare{
		ID: "share-agent-secret", AgentID: "agent-secret", OrganizationID: cp3F2OrgID,
		SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
		Agent: &types.CustomAgent{ID: "agent-secret", TenantID: cp3F2Tenant},
	}
	return &cp3F2AgentShareService{
		shares: []*types.AgentShare{shareOK, shareSecret},
		items: []*types.OrganizationSharedAgentItem{
			cp3F2AgentItem("agent-ok", cp3F2Tenant),
			cp3F2AgentItem("agent-secret", cp3F2Tenant),
		},
		byOrg: map[string][]*types.OrganizationSharedAgentItem{
			cp3F2OrgID: {
				{SharedAgentInfo: types.SharedAgentInfo{Agent: &types.CustomAgent{
					ID: "agent-ok", TenantID: cp3F2Tenant,
					Config: types.CustomAgentConfig{KBSelectionMode: "none"},
				}}, IsMine: true},
				{SharedAgentInfo: types.SharedAgentInfo{Agent: &types.CustomAgent{
					ID: "agent-secret", TenantID: cp3F2Tenant,
					Config: types.CustomAgentConfig{KBSelectionMode: "none"},
				}}, IsMine: true},
			},
		},
		counts: map[string]int64{cp3F2OrgID: 2},
	}
}

func cp3F2KBIDsFromBody(t *testing.T, body []byte) []string {
	t.Helper()
	var out struct {
		Data struct {
			Shares []struct {
				KnowledgeBaseID string `json:"knowledge_base_id"`
			} `json:"shares"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &out))
	ids := make([]string, 0, len(out.Data.Shares))
	for _, s := range out.Data.Shares {
		ids = append(ids, s.KnowledgeBaseID)
	}
	return ids
}

func cp3F2AgentIDsFromBody(t *testing.T, body []byte) []string {
	t.Helper()
	var out struct {
		Data struct {
			Shares []struct {
				AgentID string `json:"agent_id"`
			} `json:"shares"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &out))
	ids := make([]string, 0, len(out.Data.Shares))
	for _, s := range out.Data.Shares {
		ids = append(ids, s.AgentID)
	}
	return ids
}

func TestCP3F2OrgSharesFiltersUnauthorizedMineKB(t *testing.T) {
	h := cp3F2Handler(cp3F2KBShares(), cp3F2AgentShares())

	w := cp3F2Serve(cp3F2Context(cp3F2ACL()), t,
		"/organizations/"+cp3F2OrgID+"/shares", h.ListOrgShares)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ids := cp3F2KBIDsFromBody(t, w.Body.Bytes())
	require.Contains(t, ids, "kb-ok")
	require.NotContains(t, ids, "kb-secret", "IsMine 的未授权 KB 不得出现在组织共享列表")
}

func TestCP3F2AgentSharesFiltersUnauthorizedMineAgent(t *testing.T) {
	h := cp3F2Handler(cp3F2KBShares(), cp3F2AgentShares())

	w := cp3F2Serve(cp3F2Context(cp3F2ACL()), t,
		"/organizations/"+cp3F2OrgID+"/agent-shares", h.ListOrgAgentShares)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ids := cp3F2AgentIDsFromBody(t, w.Body.Bytes())
	require.Contains(t, ids, "agent-ok")
	require.NotContains(t, ids, "agent-secret",
		"IsMine 的未授权 agent 不得出现在组织共享列表")
}

func TestCP3F2SidebarCountsFilterUnauthorizedMine(t *testing.T) {
	h := cp3F2Handler(cp3F2KBShares(), cp3F2AgentShares())

	counts := h.buildResourceCountsByOrg(cp3F2Context(cp3F2ACL()),
		[]*types.Organization{{ID: cp3F2OrgID}}, "u-1", cp3F2Tenant)
	require.NotNil(t, counts)
	require.Equal(t, 1, counts.KnowledgeBases.ByOrganization[cp3F2OrgID],
		"侧栏 KB 计数必须排除 IsMine 未授权项")
	require.Equal(t, 1, counts.Agents.ByOrganization[cp3F2OrgID],
		"侧栏 agent 计数必须排除 IsMine 未授权项")
}

func TestCP3F2AdminAllowAllSeesEverything(t *testing.T) {
	h := cp3F2Handler(cp3F2KBShares(), cp3F2AgentShares())

	w := cp3F2Serve(cp3F2Context(&sameTenantAllowHandlerACL{}), t,
		"/organizations/"+cp3F2OrgID+"/shares", h.ListOrgShares)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, cp3F2KBIDsFromBody(t, w.Body.Bytes()), 2,
		"AllowAll 时 IsMine 项全部保留")

	w = cp3F2Serve(cp3F2Context(&sameTenantAllowHandlerACL{}), t,
		"/organizations/"+cp3F2OrgID+"/agent-shares", h.ListOrgAgentShares)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, cp3F2AgentIDsFromBody(t, w.Body.Bytes()), 2,
		"AllowAll 时 IsMine 项全部保留")
}

func TestCP3F2ListOutletsFailClosedWithoutResolver(t *testing.T) {
	h := cp3F2Handler(cp3F2KBShares(), cp3F2AgentShares())

	w := cp3F2Serve(cp3F2Context(nil), t,
		"/organizations/"+cp3F2OrgID+"/shares", h.ListOrgShares)
	require.Equal(t, http.StatusInternalServerError, w.Code,
		"解析器缺失时 KB 共享列表必须 fail-closed（5xx）")

	w = cp3F2Serve(cp3F2Context(nil), t,
		"/organizations/"+cp3F2OrgID+"/agent-shares", h.ListOrgAgentShares)
	require.Equal(t, http.StatusInternalServerError, w.Code,
		"解析器缺失时 agent 共享列表必须 fail-closed（5xx）")
}

package handler

// CP3 修复第 2 轮红阶段 R2-M1 / R2-L4（独立审查 R1 + 逻辑轴 R1）：
//   1) GET /organizations/:id/shared-knowledge-bases 中，本租户 agent 携带的
//      KB（KBSelectionMode = selected / all）必须过 FilterReadableKBs；
//   2) 侧栏 KB 计数（buildResourceCountsByOrg）对本租户 agent 携带的 KB
//      同样先过滤再计数；
//   3) PreviewByInviteCode 与 toOrgResponse 的 ShareCount / AgentShareCount
//      也按 ACL 过滤计数；
//   4) 管理员 AllowAll 全见；解析器缺失 fail-closed（列表出口 500）。
//
// 基线：agent 携带的 KB 直接并入 merged / 计数，未过 ACL；两个计数出口
// 只做 len()，未过滤。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const cp3R2OrgID = "org-r2"

type cp3R2OrgService struct {
	interfaces.OrganizationService
	org *types.Organization
}

func (s *cp3R2OrgService) GetOrganization(context.Context, string) (*types.Organization, error) {
	return s.org, nil
}

func (s *cp3R2OrgService) GetOrganizationByInviteCode(
	context.Context, string,
) (*types.Organization, error) {
	return s.org, nil
}

func (s *cp3R2OrgService) ListTenantMembers(
	context.Context, string,
) ([]*types.OrganizationTenantMember, error) {
	return nil, nil
}

func (s *cp3R2OrgService) GetTenantMember(
	context.Context, string, uint64,
) (*types.OrganizationTenantMember, error) {
	return &types.OrganizationTenantMember{Role: types.OrgRoleViewer}, nil
}

func (s *cp3R2OrgService) GetTenantRoleInOrg(
	context.Context, string, uint64,
) (types.OrgMemberRole, error) {
	return types.OrgRoleViewer, nil
}

func (s *cp3R2OrgService) CountPendingJoinRequests(context.Context, string) (int64, error) {
	return 0, nil
}

func (s *cp3R2OrgService) GetPendingUpgradeRequest(
	context.Context, string, uint64,
) (*types.OrganizationJoinRequest, error) {
	return nil, nil
}

type cp3R2KBService struct {
	interfaces.KnowledgeBaseService
	byID     map[string]*types.KnowledgeBase
	byTenant map[uint64][]*types.KnowledgeBase
}

func (s *cp3R2KBService) GetKnowledgeBaseByIDOnly(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	if kb, ok := s.byID[id]; ok {
		return kb, nil
	}
	return nil, nil
}

func (s *cp3R2KBService) ListKnowledgeBasesByTenantID(
	_ context.Context, tenantID uint64,
) ([]*types.KnowledgeBase, error) {
	return s.byTenant[tenantID], nil
}

type cp3R2KBShareService struct {
	interfaces.KBShareService
	shares []*types.KnowledgeBaseShare
	items  []*types.OrganizationSharedKnowledgeBaseItem
	ids    map[string][]string
}

func (s *cp3R2KBShareService) ListSharesByOrganization(
	context.Context, string,
) ([]*types.KnowledgeBaseShare, error) {
	return s.shares, nil
}

func (s *cp3R2KBShareService) ListSharedKnowledgeBasesInOrganization(
	context.Context, string, uint64, types.TenantRole,
) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	return s.items, nil
}

func (s *cp3R2KBShareService) ListSharedKnowledgeBaseIDsByOrganizations(
	context.Context, []string, uint64,
) (map[string][]string, error) {
	return s.ids, nil
}

type cp3R2AgentShareService struct {
	interfaces.AgentShareService
	shares []*types.AgentShare
	items  []*types.OrganizationSharedAgentItem
	byOrg  map[string][]*types.OrganizationSharedAgentItem
}

func (s *cp3R2AgentShareService) ListSharesByOrganization(
	context.Context, string,
) ([]*types.AgentShare, error) {
	return s.shares, nil
}

func (s *cp3R2AgentShareService) ListSharedAgentsInOrganization(
	context.Context, string, uint64, types.TenantRole,
) ([]*types.OrganizationSharedAgentItem, error) {
	return s.items, nil
}

func (s *cp3R2AgentShareService) ListSharedAgentsInOrganizations(
	context.Context, []string, uint64, types.TenantRole,
) (map[string][]*types.OrganizationSharedAgentItem, error) {
	return s.byOrg, nil
}

func cp3R2KB(id string) *types.KnowledgeBase {
	// 类型用 wiki，避开 list 路径对 knowledge/chunk 计数的依赖。
	return &types.KnowledgeBase{ID: id, Name: id, TenantID: cp3F2Tenant, Type: "wiki"}
}

func cp3R2CarrierAgent(mode string, kbs ...string) *types.OrganizationSharedAgentItem {
	return &types.OrganizationSharedAgentItem{
		SharedAgentInfo: types.SharedAgentInfo{
			Agent: &types.CustomAgent{
				ID: "agent-carrier", TenantID: cp3F2Tenant,
				Config: types.CustomAgentConfig{
					KBSelectionMode: mode,
					KnowledgeBases:  kbs,
				},
			},
			OrganizationID: cp3F2OrgID,
			OrgName:        "R2 空间",
			SourceTenantID: cp3F2Tenant,
			Permission:     types.OrgRoleViewer,
		},
		IsMine: true,
	}
}

func cp3R2Handler(
	kbSvc *cp3R2KBService, kbShare *cp3R2KBShareService, agentShare *cp3R2AgentShareService,
) *OrganizationHandler {
	return &OrganizationHandler{
		orgService:         &cp3R2OrgService{org: &types.Organization{ID: cp3F2OrgID, Name: "R2 空间"}},
		shareService:       kbShare,
		agentShareService:  agentShare,
		userService:        cp3F2UserService{},
		tenantService:      t04TenantService{},
		kbService:          kbSvc,
		knowledgeRepo:      cp3F2KnowledgeRepo{},
		chunkRepo:          cp3F2ChunkRepo{},
		customAgentService: nil,
	}
}

func cp3R2ACL() access.KBReadACL {
	return &t04HandlerACL{access: types.EffectiveAccess{
		AgentIDs: map[string]struct{}{"agent-carrier": {}, "agent-ok": {}},
		KBIDs:    map[string]struct{}{"kb-ok": {}},
	}}
}

func cp3R2ServeGET(
	ctx context.Context, t *testing.T, pattern, path string, handler func(*gin.Context),
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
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

func cp3R2SharedKBIDs(t *testing.T, body []byte) []string {
	t.Helper()
	var out struct {
		Data []struct {
			KnowledgeBase struct {
				ID string `json:"id"`
			} `json:"knowledge_base"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &out))
	ids := make([]string, 0, len(out.Data))
	for _, row := range out.Data {
		ids = append(ids, row.KnowledgeBase.ID)
	}
	return ids
}

func cp3R2CarriedKBFixture(mode string) (
	*cp3R2KBService, *cp3R2KBShareService, *cp3R2AgentShareService,
) {
	kbSvc := &cp3R2KBService{
		byID: map[string]*types.KnowledgeBase{
			"kb-ok":     cp3R2KB("kb-ok"),
			"kb-secret": cp3R2KB("kb-secret"),
		},
		byTenant: map[uint64][]*types.KnowledgeBase{
			cp3F2Tenant: {cp3R2KB("kb-ok"), cp3R2KB("kb-secret")},
		},
	}
	carrier := cp3R2CarrierAgent(mode, "kb-ok", "kb-secret")
	kbShare := &cp3R2KBShareService{
		ids: map[string][]string{cp3F2OrgID: {}},
	}
	agentShare := &cp3R2AgentShareService{
		items: []*types.OrganizationSharedAgentItem{carrier},
		byOrg: map[string][]*types.OrganizationSharedAgentItem{
			cp3F2OrgID: {carrier},
		},
	}
	return kbSvc, kbShare, agentShare
}

func TestCP3R2M1SharedKnowledgeBasesFilterAgentCarriedSelected(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("selected")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	w := cp3R2ServeGET(cp3F2Context(cp3R2ACL()), t,
		"/organizations/:id/shared-knowledge-bases",
		"/organizations/"+cp3F2OrgID+"/shared-knowledge-bases",
		h.ListOrganizationSharedKnowledgeBases)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ids := cp3R2SharedKBIDs(t, w.Body.Bytes())
	require.Contains(t, ids, "kb-ok")
	require.NotContains(t, ids, "kb-secret",
		"agent（selected 模式）携带的未授权 KB 不得出现在空间知识库列表")
}

func TestCP3R2M1SharedKnowledgeBasesFilterAgentCarriedAll(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("all")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	w := cp3R2ServeGET(cp3F2Context(cp3R2ACL()), t,
		"/organizations/:id/shared-knowledge-bases",
		"/organizations/"+cp3F2OrgID+"/shared-knowledge-bases",
		h.ListOrganizationSharedKnowledgeBases)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ids := cp3R2SharedKBIDs(t, w.Body.Bytes())
	require.Contains(t, ids, "kb-ok")
	require.NotContains(t, ids, "kb-secret",
		"agent（all 模式）携带的未授权 KB 不得出现在空间知识库列表")
}

func TestCP3R2M1SidebarCountFiltersAgentCarriedSelected(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("selected")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	counts := h.buildResourceCountsByOrg(cp3F2Context(cp3R2ACL()),
		[]*types.Organization{{ID: cp3F2OrgID}}, "u-1", cp3F2Tenant)
	require.NotNil(t, counts)
	require.Equal(t, 1, counts.KnowledgeBases.ByOrganization[cp3F2OrgID],
		"侧栏 KB 计数必须排除 agent（selected 模式）携带的未授权 KB")
}

func TestCP3R2M1SidebarCountFiltersAgentCarriedAll(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("all")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	counts := h.buildResourceCountsByOrg(cp3F2Context(cp3R2ACL()),
		[]*types.Organization{{ID: cp3F2OrgID}}, "u-1", cp3F2Tenant)
	require.NotNil(t, counts)
	require.Equal(t, 1, counts.KnowledgeBases.ByOrganization[cp3F2OrgID],
		"侧栏 KB 计数必须排除 agent（all 模式）携带的未授权 KB")
}

// 防过拦：管理员 AllowAll 时 agent 携带的 KB 全部保留、计数不缩水。
func TestCP3R2M1AllowAllKeepsAgentCarriedKBs(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("selected")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)
	ctx := cp3F2Context(&sameTenantAllowHandlerACL{})

	w := cp3R2ServeGET(ctx, t,
		"/organizations/:id/shared-knowledge-bases",
		"/organizations/"+cp3F2OrgID+"/shared-knowledge-bases",
		h.ListOrganizationSharedKnowledgeBases)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, cp3R2SharedKBIDs(t, w.Body.Bytes()), 2,
		"AllowAll 时 agent 携带的 KB 全部保留")

	counts := h.buildResourceCountsByOrg(ctx,
		[]*types.Organization{{ID: cp3F2OrgID}}, "u-1", cp3F2Tenant)
	require.NotNil(t, counts)
	require.Equal(t, 2, counts.KnowledgeBases.ByOrganization[cp3F2OrgID],
		"AllowAll 时计数不得缩水")
}

func TestCP3R2M1SharedKnowledgeBasesFailClosedWithoutResolver(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2CarriedKBFixture("selected")
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	w := cp3R2ServeGET(cp3F2Context(nil), t,
		"/organizations/:id/shared-knowledge-bases",
		"/organizations/"+cp3F2OrgID+"/shared-knowledge-bases",
		h.ListOrganizationSharedKnowledgeBases)

	require.Equal(t, http.StatusInternalServerError, w.Code,
		"解析器缺失时空间知识库列表必须 fail-closed（5xx）")
}

func cp3R2ShareCountFixture() (
	*cp3R2KBService, *cp3R2KBShareService, *cp3R2AgentShareService,
) {
	kbShare := &cp3R2KBShareService{
		shares: []*types.KnowledgeBaseShare{
			{
				ID: "share-kb-ok", KnowledgeBaseID: "kb-ok", OrganizationID: cp3F2OrgID,
				SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
				KnowledgeBase: cp3R2KB("kb-ok"),
			},
			{
				ID: "share-kb-secret", KnowledgeBaseID: "kb-secret", OrganizationID: cp3F2OrgID,
				SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
				KnowledgeBase: cp3R2KB("kb-secret"),
			},
		},
	}
	agentShare := &cp3R2AgentShareService{
		shares: []*types.AgentShare{
			{
				ID: "share-agent-ok", AgentID: "agent-ok", OrganizationID: cp3F2OrgID,
				SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
				Agent: &types.CustomAgent{ID: "agent-ok", TenantID: cp3F2Tenant},
			},
			{
				ID: "share-agent-secret", AgentID: "agent-secret", OrganizationID: cp3F2OrgID,
				SourceTenantID: cp3F2Tenant, Permission: types.OrgRoleViewer,
				Agent: &types.CustomAgent{ID: "agent-secret", TenantID: cp3F2Tenant},
			},
		},
	}
	return &cp3R2KBService{}, kbShare, agentShare
}

func TestCP3R2L4PreviewFiltersShareCounts(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2ShareCountFixture()
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	w := cp3R2ServeGET(cp3F2Context(cp3R2ACL()), t,
		"/organizations/preview/:code", "/organizations/preview/invite-r2",
		h.PreviewByInviteCode)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out struct {
		Data struct {
			ShareCount      int `json:"share_count"`
			AgentShareCount int `json:"agent_share_count"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Equal(t, 1, out.Data.ShareCount,
		"预览的 KB 共享计数必须剔除未授权 IsMine 项")
	require.Equal(t, 1, out.Data.AgentShareCount,
		"预览的 agent 共享计数必须剔除未授权 IsMine 项")
}

func TestCP3R2L4ToOrgResponseFiltersShareCounts(t *testing.T) {
	kbSvc, kbShare, agentShare := cp3R2ShareCountFixture()
	h := cp3R2Handler(kbSvc, kbShare, agentShare)

	resp := h.toOrgResponse(cp3F2Context(cp3R2ACL()),
		&types.Organization{ID: cp3F2OrgID, Name: "R2 空间"}, "u-1")
	require.Equal(t, 1, resp.ShareCount,
		"toOrgResponse 的 KB 共享计数必须剔除未授权 IsMine 项")
	require.Equal(t, 1, resp.AgentShareCount,
		"toOrgResponse 的 agent 共享计数必须剔除未授权 IsMine 项")
}

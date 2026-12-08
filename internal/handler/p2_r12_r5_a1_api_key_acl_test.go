package handler

// P2 fix_round 12 CP3 修复红阶段（R12-R5 / A1）。
//
// 来源：06-review-fixes.md「P2 R12-R5」A1；REVIEW-ALLSTARRAG-FULL-FEATURE
// 逻辑 M1。受限 API key 的 /knowledge/search 直接拿 key 的 KB 列表构造
// scopes，没有按 caller 的 ACL 过滤：同一枚 key 读 KB 详情会被拒，但
// 搜索能列出未授权 KB 的文档名/元数据。
//
// 本用例只断言修复后的行为：key 的 KB 列表含「授权库 + 未授权库」时，
// 搜索只允许授权库的 scope / 文档返回。不受限 key 与 shared-agent 分支
// 行为保持守卫（shared-agent 交集已有既有用例）。
//
// 红阶段预期：当前实现会把两个 scope 原样传给 SearchKnowledgeForScopes，
// 未授权库文档出现在响应里 → RED；不是编译/夹具错误。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const r12r5Tenant = uint64(10024)

// r12r5ACL 是只读的 ACL 解析器替身。
type r12r5ACL struct {
	effective types.EffectiveAccess
	err       error
}

func (a r12r5ACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	return a.effective, a.err
}

// r12r5KBService 只为可能的 FilterReadableKBs 实现路径提供同租户 KB 元数据。
type r12r5KBService struct {
	interfaces.KnowledgeBaseService
	kbs []*types.KnowledgeBase
}

func (s *r12r5KBService) ListKnowledgeBasesByTenantID(
	context.Context, uint64,
) ([]*types.KnowledgeBase, error) {
	return s.kbs, nil
}

// GetKnowledgeBaseByID 覆盖另一条可能的修复实现路径（逐 KB 判定）。
func (s *r12r5KBService) GetKnowledgeBaseByID(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	for _, kb := range s.kbs {
		if kb.ID == id {
			return kb, nil
		}
	}
	return nil, nil
}

// r12r5KnowledgeService 记录 SearchKnowledgeForScopes 收到的 scope，并按
// scope 过滤文档，模拟真实检索。
type r12r5KnowledgeService struct {
	interfaces.KnowledgeService
	knowledges []*types.Knowledge
	scopes     []types.KnowledgeSearchScope
	calls      int
}

func (s *r12r5KnowledgeService) SearchKnowledgeForScopes(	_ context.Context,
	scopes []types.KnowledgeSearchScope,
	_ string,
	_, _ int,
	_ []string,
) ([]*types.Knowledge, bool, int64, error) {
	s.calls++
	s.scopes = append([]types.KnowledgeSearchScope(nil), scopes...)
	var out []*types.Knowledge
	for _, knowledge := range s.knowledges {
		for _, scope := range scopes {
			if knowledge.TenantID == scope.TenantID &&
				knowledge.KnowledgeBaseID == scope.KBID {
				out = append(out, knowledge)
				break
			}
		}
	}
	return out, false, int64(len(out)), nil
}

// SearchKnowledge 覆盖不受限 key 走的默认分支。
func (s *r12r5KnowledgeService) SearchKnowledge(
	context.Context, string, int, int, []string,
) ([]*types.Knowledge, bool, int64, error) {
	s.calls++
	return s.knowledges, false, int64(len(s.knowledges)), nil
}

// r12r5SearchHandler 组装一个只挂 /search 的 handler。
func r12r5SearchHandler(
	kg *r12r5KnowledgeService,
	kb *r12r5KBService,
	acl *r12r5ACL,
	scope *types.TenantAPIKeyScope,
) (*gin.Engine, *KnowledgeHandler) {
	gin.SetMode(gin.TestMode)
	h := &KnowledgeHandler{kgService: kg, kbService: kb}
	r := gin.New()
	r.Use(errorCapture(), func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), r12r5Tenant)
		c.Set(types.UserIDContextKey.String(), "r12-r5-user")
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, r12r5Tenant)
		ctx = types.WithCaller(ctx, types.Caller{
			TenantID: r12r5Tenant, UserID: "r12-r5-user", Role: types.TenantRoleViewer,
		})
		if scope != nil {
			ctx = types.WithTenantAPIKeyScope(ctx, *scope)
		}
		// 注意：acl 为 nil 表示「不注入解析器」，只用于不受限 key 的守卫。
		if acl != nil {
			ctx = access.WithKBReadACL(ctx, acl)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	r.GET("/search", h.SearchKnowledge)
	return r, h
}

// A1-1（预期红）：受限 key 的 /knowledge/search 必须按 caller ACL 过滤。
func TestP2R12R5A1RestrictedAPIKeySearchHonorsACL(t *testing.T) {
	kg := &r12r5KnowledgeService{knowledges: []*types.Knowledge{
		{ID: "doc-authorized", TenantID: r12r5Tenant, KnowledgeBaseID: "kb-authorized", Title: "授权文档"},
		{ID: "doc-unauthorized", TenantID: r12r5Tenant, KnowledgeBaseID: "kb-unauthorized", Title: "未授权文档"},
	}}
	kb := &r12r5KBService{kbs: []*types.KnowledgeBase{
		{ID: "kb-authorized", TenantID: r12r5Tenant, Name: "授权库"},
		{ID: "kb-unauthorized", TenantID: r12r5Tenant, Name: "未授权库"},
	}}
	acl := &r12r5ACL{effective: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-authorized": {}},
	}}
	scope := &types.TenantAPIKeyScope{
		KnowledgeBaseIDs: types.StringArray{"kb-authorized", "kb-unauthorized"},
	}
	r, _ := r12r5SearchHandler(kg, kb, acl, scope)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/search?keyword=test", nil))

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []struct {
			ID              string `json:"id"`
			KnowledgeBaseID string `json:"knowledge_base_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	var ids []string
	for _, row := range body.Data {
		ids = append(ids, row.ID)
	}
	require.Equal(t, []string{"doc-authorized"}, ids,
		"受限 key 搜索必须按 caller ACL 过滤：未授权库文档不得返回（实际=%v，scopes=%v）",
		ids, kg.scopes)
	for _, scope := range kg.scopes {
		require.Equal(t, "kb-authorized", scope.KBID,
			"未授权 KB 不得进入 SearchKnowledgeForScopes")
	}
}

// A1 守卫（预期绿）：不受限 key 保持原行为——不注入解析器也不应按 ACL 拒绝。
func TestP2R12R5A1GuardUnrestrictedAPIKeyUnchanged(t *testing.T) {
	kg := &r12r5KnowledgeService{knowledges: []*types.Knowledge{
		{ID: "doc-authorized", TenantID: r12r5Tenant, KnowledgeBaseID: "kb-authorized"},
		{ID: "doc-unauthorized", TenantID: r12r5Tenant, KnowledgeBaseID: "kb-unauthorized"},
	}}
	kb := &r12r5KBService{kbs: []*types.KnowledgeBase{
		{ID: "kb-authorized", TenantID: r12r5Tenant},
		{ID: "kb-unauthorized", TenantID: r12r5Tenant},
	}}
	// nil scope + nil acl：不受限 key，且请求未携带 ACL 解析器。
	r, _ := r12r5SearchHandler(kg, kb, nil, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/search?keyword=test", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	var ids []string
	for _, row := range body.Data {
		ids = append(ids, row.ID)
	}
	require.ElementsMatch(t, []string{"doc-authorized", "doc-unauthorized"}, ids,
		"不受限 key 的搜索行为必须保持不变")
}

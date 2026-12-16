package mcpserver

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：MCP 非 HTTP 构造点（scope.go / tools_retrieve.go）必须按
// 机器主体取有效集合，缺解析器 fail-closed；P1a 已在 MCPEndpointAuth 之后
// 挂 KBReadACL，本文件只做机器范围回归，不重复造路由用例。

type t22MCPACL struct {
	kbIDs map[string]struct{}
	err   error
	calls int
}

func (a *t22MCPACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	a.calls++
	if a.err != nil {
		return types.EffectiveAccess{}, a.err
	}
	return types.EffectiveAccess{KBIDs: a.kbIDs}, nil
}

// t22MCPKBService 复用生产 T03 的 FilterReadableKBs 过滤契约，
// 让非 HTTP MCP 路径的机器主体判定在 stub 上可见。
type t22MCPKBService struct {
	interfaces.KnowledgeBaseService
	kbs map[string]*types.KnowledgeBase
}

func (s *t22MCPKBService) GetKnowledgeBaseByIDOnly(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	if kb, ok := s.kbs[id]; ok {
		return kb, nil
	}
	return nil, access.ErrNotFound
}

func (s *t22MCPKBService) ListKnowledgeBases(ctx context.Context) ([]*types.KnowledgeBase, error) {
	all := make([]*types.KnowledgeBase, 0, len(s.kbs))
	for _, kb := range s.kbs {
		all = append(all, kb)
	}
	return access.FilterReadableKBs(ctx, all)
}

func t22MCPContext(tenantID uint64, ep *types.MCPEndpoint, acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, types.MCPEndpointContextKey, ep)
	ctx = types.WithTenantAPIKeyScope(ctx, types.MCPEndpointScope(ep))
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: tenantID, UserID: "mcp-" + ep.ID, Role: types.TenantRoleViewer,
	})
	ctx = types.WithPrincipal(ctx, types.MCPEndpointPrincipal(tenantID, ep.ID))
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t22MCPFixture(t *testing.T) *Server {
	t.Helper()
	return &Server{kbService: &t22MCPKBService{kbs: map[string]*types.KnowledgeBase{
		"kb-all":  {ID: "kb-all", TenantID: 1, Name: "全员知识库"},
		"kb-dept": {ID: "kb-dept", TenantID: 1, Name: "T22-SECRET-DEPT-KB"},
	}}}
}

// TestT22MCPUnrestrictedEndpointUsesMachineScope 覆盖 AC-31/D43：
// 非受限 endpoint 的 list_knowledge_bases 只返回机器主体可读的全员组资源。
func TestT22MCPUnrestrictedEndpointUsesMachineScope(t *testing.T) {
	srv := t22MCPFixture(t)
	ep := &types.MCPEndpoint{ID: "ep", TenantID: 1}
	ctx := t22MCPContext(1, ep, &t22MCPACL{kbIDs: map[string]struct{}{"kb-all": {}}})

	kbs, err := srv.allowedKnowledgeBases(ctx, ep)
	require.NoError(t, err)
	require.Len(t, kbs, 1)
	assert.Equal(t, "kb-all", kbs[0].ID)
}

// TestT22MCPRestrictedEndpointDropsUnauthorized 覆盖 AC-31：
// 受限 endpoint 的显式 KB ID 仍要逐个按机器主体重新授权，未授权项被丢弃。
func TestT22MCPRestrictedEndpointDropsUnauthorized(t *testing.T) {
	srv := t22MCPFixture(t)
	ep := &types.MCPEndpoint{
		ID: "ep", TenantID: 1, KnowledgeBaseIDs: types.StringArray{"kb-dept", "kb-all"},
	}
	ctx := t22MCPContext(1, ep, &t22MCPACL{kbIDs: map[string]struct{}{"kb-all": {}}})

	kbs, err := srv.allowedKnowledgeBases(ctx, ep)
	require.NoError(t, err)
	require.Len(t, kbs, 1)
	assert.Equal(t, "kb-all", kbs[0].ID)
}

// TestT22MCPFailsClosedWithoutResolver 覆盖 AC-29：
// 未注入解析器时 MCP 列表路径必须报错/返回空，不得回退为租户全量。
func TestT22MCPFailsClosedWithoutResolver(t *testing.T) {
	srv := t22MCPFixture(t)
	ep := &types.MCPEndpoint{ID: "ep", TenantID: 1}
	ctx := t22MCPContext(1, ep, nil)

	kbs, err := srv.allowedKnowledgeBases(ctx, ep)
	require.Error(t, err)
	assert.Empty(t, kbs)
}

// TestT22MCPResolverErrorFailsClosed 覆盖 AC-29：解析器报错同样拒绝。
func TestT22MCPResolverErrorFailsClosed(t *testing.T) {
	srv := t22MCPFixture(t)
	ep := &types.MCPEndpoint{ID: "ep", TenantID: 1}
	ctx := t22MCPContext(1, ep, &t22MCPACL{err: assert.AnError})

	kbs, err := srv.allowedKnowledgeBases(ctx, ep)
	require.Error(t, err)
	assert.Empty(t, kbs)
}

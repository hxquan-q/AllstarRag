package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T22 红阶段：IM 回调注册在全局 Auth/KBReadACL 之前，必须逐条核对 IM 的
// 检索与文件链路。IM 机器主体按全员组 viewer 取权限（D43/AC-31），
// 缺解析器时只能 fail-closed，绝不按租户全量放行（AC-29）。

type t22KBAcl struct {
	kbIDs map[string]struct{}
	err   error
}

func (a t22KBAcl) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	if a.err != nil {
		return types.EffectiveAccess{}, a.err
	}
	return types.EffectiveAccess{KBIDs: a.kbIDs}, nil
}

func t22KBSet(ids ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func t22IMContext(tenantID uint64, acl access.KBReadACL) context.Context {
	caller := types.Caller{TenantID: tenantID, UserID: "system-1", Role: types.TenantRoleViewer}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, types.UserIDContextKey, caller.UserID)
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, caller.Role)
	ctx = types.WithCaller(ctx, caller)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "1:channel:feishu:u1"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

// t22KBService 复现生产 knowledgeBaseService 的两条列表契约：
//   - ListKnowledgeBases 会经 access.FilterReadableKBs 过滤（T03）。
//   - ListKnowledgeBasesByTenantID 不过 ACL，是 IM /info 当前实际调用的入口。
type t22KBService struct {
	interfaces.KnowledgeBaseService
	kbs []*types.KnowledgeBase
}

func (s *t22KBService) ListKnowledgeBasesByTenantID(
	context.Context, uint64,
) ([]*types.KnowledgeBase, error) {
	return s.kbs, nil
}

func (s *t22KBService) ListKnowledgeBases(ctx context.Context) ([]*types.KnowledgeBase, error) {
	return access.FilterReadableKBs(ctx, s.kbs)
}

type t22SessionService struct {
	interfaces.SessionService
	calls    int
	gotKBIDs []string
}

func (s *t22SessionService) SearchKnowledge(
	_ context.Context, knowledgeBaseIDs, _ []string, _ []types.TagScope, _ string,
	_ *types.KnowledgeSearchOptions,
) (*types.RetrievalResult, error) {
	s.calls++
	s.gotKBIDs = append([]string(nil), knowledgeBaseIDs...)
	return &types.RetrievalResult{}, nil
}

func t22IMKBList() []*types.KnowledgeBase {
	return []*types.KnowledgeBase{
		{ID: "kb-all", TenantID: 1, Name: "全员知识库"},
		{ID: "kb-dept", TenantID: 1, Name: "T22-SECRET-DEPT-KB"},
	}
}

func t22AgentAllMode() *types.CustomAgent {
	return &types.CustomAgent{
		ID:     "agent-1",
		Config: types.CustomAgentConfig{KBSelectionMode: "all"},
	}
}

// TestT22IMInfoDoesNotListUnreadableKBs 覆盖 AC-10/AC-29、T22-4：
// /info 只应展示机器主体可读的知识库，当前实现直连 ListKnowledgeBasesByTenantID
// 绕过 ACL，会列出未授权库名（预期红）。
func TestT22IMInfoDoesNotListUnreadableKBs(t *testing.T) {
	cmd := newInfoCommand(&t22KBService{kbs: t22IMKBList()})
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-all")})

	result, err := cmd.Execute(ctx, &CommandContext{
		TenantID:    1,
		AgentName:   "T22 agent",
		CustomAgent: t22AgentAllMode(),
	}, nil)
	require.NoError(t, err)
	assert.NotContains(t, result.Content, "T22-SECRET-DEPT-KB",
		"IM /info 不得列出未授权知识库")
	assert.Contains(t, result.Content, "全员知识库",
		"已授权（全员组）知识库应照常展示")
}

// TestT22IMInfoFailsClosedWithoutResolver 覆盖 AC-29：
// IM context 缺解析器时 /info 也不能退回按租户全量展示（预期红）。
func TestT22IMInfoFailsClosedWithoutResolver(t *testing.T) {
	cmd := newInfoCommand(&t22KBService{kbs: t22IMKBList()})
	ctx := t22IMContext(1, nil)

	result, err := cmd.Execute(ctx, &CommandContext{
		TenantID:    1,
		AgentName:   "T22 agent",
		CustomAgent: t22AgentAllMode(),
	}, nil)
	require.NoError(t, err)
	assert.NotContains(t, result.Content, "T22-SECRET-DEPT-KB",
		"缺解析器时 IM /info 必须 fail-closed，不得列出知识库")
}

// TestT22IMSearchAllModeUsesMachineScope 覆盖 AC-31/D43、T22-4：
// /search 的 all 模式经 ACL 过滤后只检索机器主体可读的知识库（基线守卫）。
func TestT22IMSearchAllModeUsesMachineScope(t *testing.T) {
	sessions := &t22SessionService{}
	cmd := newSearchCommand(sessions, &t22KBService{kbs: t22IMKBList()})
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-all")})

	_, err := cmd.Execute(ctx, &CommandContext{
		TenantID:    1,
		CustomAgent: t22AgentAllMode(),
	}, []string{"退款政策"})
	require.NoError(t, err)
	require.Equal(t, 1, sessions.calls)
	assert.Equal(t, []string{"kb-all"}, sessions.gotKBIDs,
		"/search all 模式只能检索全员组知识库")
}

// TestT22IMSearchAllModeFailsClosedWithoutResolver 覆盖 AC-29：
// /search 的 all 模式在缺解析器时不得退化为全租户检索（基线守卫）。
func TestT22IMSearchAllModeFailsClosedWithoutResolver(t *testing.T) {
	sessions := &t22SessionService{}
	cmd := newSearchCommand(sessions, &t22KBService{kbs: t22IMKBList()})
	ctx := t22IMContext(1, nil)

	_, err := cmd.Execute(ctx, &CommandContext{
		TenantID:    1,
		CustomAgent: t22AgentAllMode(),
	}, []string{"退款政策"})
	require.NoError(t, err)
	assert.Empty(t, sessions.gotKBIDs,
		"缺解析器时 /search 必须传空范围，而不是全租户知识库")
}

type t22IMCatalog struct {
	interfaces.ResourceCatalog
	physical   string
	resource   *types.StoredResource
	kbIDs      []string
	referenced bool
}

func (c *t22IMCatalog) ResolvePath(
	context.Context, string,
) (string, *types.StoredResource, error) {
	return c.physical, c.resource, nil
}

func (c *t22IMCatalog) GetMessageFileBindings(
	context.Context, uint64, string, string,
) (*types.MessageFileBindings, error) {
	return &types.MessageFileBindings{KnowledgeBaseIDs: c.kbIDs}, nil
}

func (c *t22IMCatalog) IsReferencedByKnowledgeBase(
	context.Context, uint64, string, string,
) (bool, error) {
	return c.referenced, nil
}

type t22IMKBLookup struct {
	interfaces.KnowledgeBaseService
	kbs map[string]*types.KnowledgeBase
}

func (s *t22IMKBLookup) GetKnowledgeBaseByIDOnly(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	return s.kbs[id], nil
}

type t22IMKBShare struct {
	interfaces.KBShareService
}

func t22OutboundFixture() (*Service, *t22IMCatalog, *t22IMKBLookup) {
	catalog := &t22IMCatalog{
		physical:   "local://1/exports/t22/file.pdf",
		resource:   &types.StoredResource{ID: "res-1", TenantID: 1},
		kbIDs:      []string{"kb-dept"},
		referenced: true,
	}
	kbSvc := &t22IMKBLookup{kbs: map[string]*types.KnowledgeBase{
		"kb-dept": {ID: "kb-dept", TenantID: 1, Name: "T22-SECRET-DEPT-KB"},
		"kb-all":  {ID: "kb-all", TenantID: 1, Name: "全员知识库"},
	}}
	return &Service{
		resourceCatalog: catalog,
		kbService:       kbSvc,
		kbShareService:  &t22IMKBShare{},
	}, catalog, kbSvc
}

// TestT22IMOutboundResourceChecksKBACLForSameTenant 覆盖 AC-28/AC-29、T22-4：
// IM 出站文件不能因为「路径租户相同」直接放行；资源绑定到未授权 KB 时必须拒绝
// （当前实现同租户短路，预期红）。
func TestT22IMOutboundResourceChecksKBACLForSameTenant(t *testing.T) {
	svc, _, _ := t22OutboundFixture()
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-all")})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, t22AgentAllMode(), nil, "resource://t22filehandle0000000",
	)
	require.Error(t, err, "绑定到未授权 KB 的 IM 文件必须拒绝")
}

// TestT22IMOutboundResourceKeepsAuthorizedKB 覆盖防过拦：
// 已授权（全员组）KB 的 IM 文件照常放行（基线守卫）。
func TestT22IMOutboundResourceKeepsAuthorizedKB(t *testing.T) {
	svc, catalog, _ := t22OutboundFixture()
	catalog.kbIDs = []string{"kb-all"}
	ctx := t22IMContext(1, t22KBAcl{kbIDs: t22KBSet("kb-all")})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, t22AgentAllMode(), nil, "resource://t22filehandle0000000",
	)
	require.NoError(t, err)
}

// TestT22IMOutboundResourceFailsClosedWithoutResolver 覆盖 AC-29：
// 缺解析器时同租户文件同样不得放行（基线守卫）。
func TestT22IMOutboundResourceFailsClosedWithoutResolver(t *testing.T) {
	svc, _, _ := t22OutboundFixture()
	ctx := t22IMContext(1, nil)

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: 1}, t22AgentAllMode(), nil, "resource://t22filehandle0000000",
	)
	require.Error(t, err, "缺解析器时 IM 文件链路必须 fail-closed")
}

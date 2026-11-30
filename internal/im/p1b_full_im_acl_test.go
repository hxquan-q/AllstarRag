package im

// P1b 全量审查增量红阶段（A13/M1 IM 入口、A14/M2、A19/B-L3）：
//   - A13/M1：IM 出站文件与 /files 同语义，裸物理路径的编码变体在反查 KB
//     绑定前必须规范化，否则 hash 落空 → 回落路径租户校验 → 越权放行。
//   - A14/M2：目录不支持 MessageFileBindingLookup 时不得再用「从同一 physical
//     解析出的 owner」做恒真的路径校验兜底，必须直接 ErrForbidden。
//   - A19/B-L3：channel 绑定 agent 的 TenantID==0 应按未绑定处理，不得继续使用。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	p1bIMTenant       = uint64(1)
	p1bIMRegistered   = "local://1/p1b-full/a.pdf"
	p1bIMBoundKB      = "kb-p1b-full-secret"
	p1bIMReadableKB   = "kb-all"
	p1bIMArtifactPath = "local://1/p1b-full/artifact.pdf"
)

var p1bIMRawVariants = []struct {
	name string
	path string
}{
	{"triple_slash", "local:///1/p1b-full/a.pdf"},
	{"double_slash", "local://1//p1b-full/a.pdf"},
	{"dot_segment", "local://1/./p1b-full/a.pdf"},
}

func p1bIMHash(location string) string {
	sum := sha256.Sum256([]byte(location))
	return hex.EncodeToString(sum[:])
}

// p1bIMHashCatalog 与生产 repo 同语义：绑定按登记时的 canonical 物理路径
// 建 location-hash 键，查询时对收到的引用原样取 hash。
type p1bIMHashCatalog struct {
	interfaces.ResourceCatalog
	kBByHash map[string][]string
	lookups  []string
}

func (c *p1bIMHashCatalog) ResolvePath(
	_ context.Context, value string,
) (string, *types.StoredResource, error) {
	return value, nil, nil
}

func (c *p1bIMHashCatalog) GetMessageFileBindings(
	_ context.Context, _ uint64, reference, _ string,
) (*types.MessageFileBindings, error) {
	c.lookups = append(c.lookups, reference)
	return &types.MessageFileBindings{
		KnowledgeBaseIDs: c.kBByHash[p1bIMHash(reference)],
	}, nil
}

func (c *p1bIMHashCatalog) IsReferencedByKnowledgeBase(
	context.Context, uint64, string, string,
) (bool, error) {
	return true, nil
}

func p1bIMOutboundService(catalog interfaces.ResourceCatalog) *Service {
	return &Service{
		resourceCatalog: catalog,
		kbService: &t22IMKBLookup{kbs: map[string]*types.KnowledgeBase{
			p1bIMBoundKB:    {ID: p1bIMBoundKB, TenantID: p1bIMTenant, Name: "P1B-SECRET-KB"},
			p1bIMReadableKB: {ID: p1bIMReadableKB, TenantID: p1bIMTenant, Name: "全员知识库"},
		}},
		kbShareService: &t22IMKBShare{},
	}
}

func p1bIMBoundCatalog() *p1bIMHashCatalog {
	return &p1bIMHashCatalog{kBByHash: map[string][]string{
		p1bIMHash(p1bIMRegistered): {p1bIMBoundKB},
	}}
}

// TestP1bFullIMOutboundRejectsRawPathVariantOfBoundResource 覆盖 A13/M1（IM）：
// 机器主体只能读 kb-all，三种编码变体指向绑定到未授权 KB 的文件，必须拒绝；
// 当前 hash 落空 → 回落路径租户校验（恒真）→ 放行（红）。
func TestP1bFullIMOutboundRejectsRawPathVariantOfBoundResource(t *testing.T) {
	for _, variant := range p1bIMRawVariants {
		t.Run(variant.name, func(t *testing.T) {
			catalog := p1bIMBoundCatalog()
			svc := p1bIMOutboundService(catalog)
			ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMReadableKB)})

			err := svc.authorizeOutboundResource(
				ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, variant.path)
			require.Error(t, err,
				"变体 %q 绑定到不可读 KB，IM 出站必须拒绝", variant.path)
			assert.True(t, errors.Is(err, access.ErrForbidden),
				"应以 ErrForbidden 拒绝，实际 err=%v", err)
			t.Logf("catalog lookups: %v", catalog.lookups)
		})
	}
}

// TestP1bFullIMOutboundServesRawPathVariantWhenAuthorized 是 A13 守卫：
// 机器主体可读绑定 KB 时，同样的三种变体必须照常放行。
func TestP1bFullIMOutboundServesRawPathVariantWhenAuthorized(t *testing.T) {
	for _, variant := range p1bIMRawVariants {
		t.Run(variant.name, func(t *testing.T) {
			catalog := p1bIMBoundCatalog()
			svc := p1bIMOutboundService(catalog)
			ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMBoundKB)})

			err := svc.authorizeOutboundResource(
				ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, variant.path)
			require.NoError(t, err,
				"变体 %q 绑定到可读 KB，IM 出站必须放行", variant.path)
			t.Logf("catalog lookups: %v", catalog.lookups)
		})
	}
}

// p1bIMUnderspecifiedCatalog 只有 ResolvePath + KBResourceLookup，没有
// MessageFileBindingLookup：目录无法回答「引用属于哪些 KB」。
type p1bIMUnderspecifiedCatalog struct {
	interfaces.ResourceCatalog
	physical string
}

func (c *p1bIMUnderspecifiedCatalog) ResolvePath(
	context.Context, string,
) (string, *types.StoredResource, error) {
	return c.physical, nil, nil
}

func (c *p1bIMUnderspecifiedCatalog) IsReferencedByKnowledgeBase(
	context.Context, uint64, string, string,
) (bool, error) {
	return false, nil
}

// TestP1bFullIMOutboundDeniesWhenCatalogCannotLookupBindings 覆盖 A14/M2：
// 目录不支持反查时必须直接 ErrForbidden；当前用「同一 physical 解析出的
// owner」做 ValidateStoragePathTenant，恒真放行（红）。
func TestP1bFullIMOutboundDeniesWhenCatalogCannotLookupBindings(t *testing.T) {
	svc := p1bIMOutboundService(&p1bIMUnderspecifiedCatalog{physical: p1bIMRegistered})
	ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMReadableKB)})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, p1bIMRegistered)
	require.Error(t, err, "目录不支持反查时 IM 出站必须 fail-closed")
	assert.True(t, errors.Is(err, access.ErrForbidden),
		"应以 ErrForbidden 拒绝，实际 err=%v", err)
}

// TestP1bFullIMOutboundAllowsUnboundArtifact 是 A14 守卫：
// 目录完整且确实没有 KB 绑定的同租户消息产物仍按既有路径租户校验放行
// （修复不得把非 KB 资源一并打死）。
func TestP1bFullIMOutboundAllowsUnboundArtifact(t *testing.T) {
	svc := p1bIMOutboundService(p1bIMBoundCatalog())
	ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMReadableKB)})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, p1bIMArtifactPath)
	require.NoError(t, err, "未绑定 KB 的同租户消息产物必须照常放行")
}

// p1bAgentACL 返回固定 agent 有效集合。
type p1bAgentACL struct{ ids map[string]struct{} }

func (a p1bAgentACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{AgentIDs: a.ids}, nil
}

func p1bAgentSet(ids ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

// TestP1bFullIMChannelAgentWithoutTenantTreatedAsUnbound 覆盖 A19/B-L3：
// channel 绑定 agent 的 TenantID==0 时无从判定有效集合，必须按未绑定处理；
// 当前保留该 agent（放行方向，红）。
func TestP1bFullIMChannelAgentWithoutTenantTreatedAsUnbound(t *testing.T) {
	svc := &Service{agentService: &t22DynAgentService{agent: &types.CustomAgent{
		ID:     "agent-p1b-zero-tenant",
		Name:   "P1B-ZERO-TENANT-SECRET",
		Config: types.CustomAgentConfig{KBSelectionMode: "all"},
	}}}
	ctx := t22IMContext(p1bIMTenant, p1bAgentACL{ids: p1bAgentSet("agent-p1b-zero-tenant")})

	agent, agentID := svc.channelAgent(ctx, "agent-p1b-zero-tenant")
	assert.Nil(t, agent, "TenantID==0 的 channel agent 必须按未绑定处理")
	assert.Empty(t, agentID, "未绑定时不得继续回传 agent_id")
}

// TestP1bFullIMChannelAgentReadableStaysBound 是 A19 守卫：
// 有归属租户且在机器主体有效集合内的 channel agent 照常使用。
func TestP1bFullIMChannelAgentReadableStaysBound(t *testing.T) {
	svc := &Service{agentService: &t22DynAgentService{agent: &types.CustomAgent{
		ID:       "agent-p1b-bound",
		TenantID: p1bIMTenant,
		Config:   types.CustomAgentConfig{KBSelectionMode: "all"},
	}}}
	ctx := t22IMContext(p1bIMTenant, p1bAgentACL{ids: p1bAgentSet("agent-p1b-bound")})

	agent, agentID := svc.channelAgent(ctx, "agent-p1b-bound")
	require.NotNil(t, agent, "已授权 channel agent 必须照常使用")
	assert.Equal(t, "agent-p1b-bound", agentID)
}

// B3 组合守卫（IM 出站）：storage://<backendID>/ 包裹后再叠加裸路径编码变体。
const (
	p1bIMWrappedRegistered = "storage://minio/local://1/p1b-full/a.pdf"
	p1bIMWrappedRawVariant = "storage://minio/local:///1/p1b-full/a.pdf"
)

func p1bIMWrappedBoundCatalog() *p1bIMHashCatalog {
	return &p1bIMHashCatalog{kBByHash: map[string][]string{
		p1bIMHash(p1bIMWrappedRegistered): {p1bIMBoundKB},
	}}
}

// TestP1bFullIMOutboundRejectsWrappedRawPathVariantOfBoundResource 覆盖 B3：
// IM 出站对 storage:// 包裹变体同样必须先 unwrap + 清洗内层路径，
// 未授权时以 ErrForbidden 拒绝。
func TestP1bFullIMOutboundRejectsWrappedRawPathVariantOfBoundResource(t *testing.T) {
	catalog := p1bIMWrappedBoundCatalog()
	svc := p1bIMOutboundService(catalog)
	ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMReadableKB)})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, p1bIMWrappedRawVariant)
	require.Error(t, err, "包裹变体绑定到不可读 KB，IM 出站必须拒绝")
	assert.True(t, errors.Is(err, access.ErrForbidden),
		"应以 ErrForbidden 拒绝，实际 err=%v", err)
	t.Logf("catalog lookups: %v", catalog.lookups)
}

// TestP1bFullIMOutboundServesWrappedRawPathVariantWhenAuthorized 是 B3 守卫：
// 机器主体可读绑定 KB 时，包裹变体必须照常放行。
func TestP1bFullIMOutboundServesWrappedRawPathVariantWhenAuthorized(t *testing.T) {
	catalog := p1bIMWrappedBoundCatalog()
	svc := p1bIMOutboundService(catalog)
	ctx := t22IMContext(p1bIMTenant, t22KBAcl{kbIDs: t22KBSet(p1bIMBoundKB)})

	err := svc.authorizeOutboundResource(
		ctx, &types.Tenant{ID: p1bIMTenant}, t22AgentAllMode(), nil, p1bIMWrappedRawVariant)
	require.NoError(t, err, "包裹变体绑定到可读 KB，IM 出站必须放行")
	t.Logf("catalog lookups: %v", catalog.lookups)
}

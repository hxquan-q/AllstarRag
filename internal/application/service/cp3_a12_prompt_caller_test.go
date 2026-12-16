package service

// P1b CP3 修复轮 R1 增量红阶段（A12）：prompt KB 元数据的 caller 判据收口。
//
// A10 已让「ctx 没有显式 Caller」的同租户 KB 元数据 fail-closed，但
// 「显式 Caller 的 TenantID==0」仍会走跨租户分支而直接产出元数据。
// A12 要求：无 Caller 或 caller.TenantID==0 一律不产出元数据；有 Caller 时
// 按 CheckKBRead 过滤。IM 形态（机器 Caller viewer + PrincipalIMUser + 解析器
// 全员组）必须照常产出，防止修复把 IM 正常路径堵死。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const a12KBUnknownTenant = uint64(1)

// a12PromptService 建一个属于租户 1 的知识库，供「零租户 Caller」用例使用。
func a12PromptService() *agentService {
	return &agentService{
		knowledgeBaseService: &t21PromptKBService{kbs: map[string]*types.KnowledgeBase{
			"kb-a12-tenant1": {
				ID: "kb-a12-tenant1", TenantID: a12KBUnknownTenant,
				Name: "A12-KB-NAME", Type: types.KnowledgeBaseTypeDocument,
			},
		}},
		knowledgeService: &t21PromptKnowledgeService{},
	}
}

// TestCP3P1bA12ZeroTenantCallerEmitsNoMetadata 覆盖 A12 第二处缝隙：
// ctx 显式写入 types.Caller{TenantID:0, Role:viewer}，解析器 allowAll，
// KB 属租户 1 —— 不得产出任何元数据（当前 TenantID 不等走跨租户分支 → 红）。
func TestCP3P1bA12ZeroTenantCallerEmitsNoMetadata(t *testing.T) {
	svc := a12PromptService()
	ctx := access.WithKBReadACL(context.Background(), allowAllServiceTestACL{})
	ctx = types.WithCaller(ctx, types.Caller{TenantID: 0, Role: types.TenantRoleViewer})
	// 请求租户已知（与 KB 同租户），模拟「知道租户但调用者身份不可信」的形态。
	ctx = context.WithValue(ctx, types.TenantIDContextKey, a12KBUnknownTenant)

	kbInfos, err := svc.getKnowledgeBaseInfos(ctx, []string{"kb-a12-tenant1"}, nil)
	require.NoError(t, err)
	assert.Empty(t, kbInfos,
		"零租户 Caller 时同租户 KB 元数据必须 fail-closed，不得进入 prompt")
}

// TestCP3P1bA12IMShapedCallerKeepsReadableMetadata 是守卫（预期绿）：
// IM 形态 ctx（显式机器 Caller viewer + PrincipalIMUser + 解析器返回全员组
// KB）必须正常产出元数据，且只含解析器放行的有效集合。
func TestCP3P1bA12IMShapedCallerKeepsReadableMetadata(t *testing.T) {
	svc := t21PromptAgentService()
	ctx := access.WithKBReadACL(context.Background(), &stubServiceKBACL{
		effective: types.EffectiveAccess{
			KBIDs: map[string]struct{}{"kb-t21-allowed": {}},
		},
	})
	ctx = context.WithValue(ctx, types.TenantIDContextKey, t21AgentTenant)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: t21AgentTenant,
		UserID:   "system-7",
		Role:     types.TenantRoleViewer,
	})
	ctx = types.WithPrincipal(ctx, types.Principal{
		Type: types.PrincipalIMUser,
		ID:   "7:channel-1:feishu:open-id-1",
	})

	kbInfos, err := svc.getKnowledgeBaseInfos(
		ctx, []string{"kb-t21-allowed", "kb-t21-secret"}, nil)
	require.NoError(t, err)

	ids := make([]string, 0, len(kbInfos))
	for _, kb := range kbInfos {
		ids = append(ids, kb.ID)
	}
	assert.Equal(t, []string{"kb-t21-allowed"}, ids,
		"IM 形态的显式机器 Caller 必须保留有效集合内的 KB 元数据")
}

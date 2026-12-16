package service

// P1b 全量审查增量红阶段（A16/A-L1）：
// 跨租户 KB 的元数据只能来自 buildSearchTargets 已授权的集合
// （kbTenantMap[kbID] == kb.TenantID）；只凭「知道 UUID」不得把别租户 KB 的
// 名称/描述写进 system prompt。已授权共享的 KB 元数据保持产出。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	p1bPromptForeignKB = "kb-p1b-foreign"
	p1bPromptSharedKB  = "kb-p1b-shared"
	p1bPromptForeignT  = uint64(8)
)

func p1bPromptCrossTenantService() *agentService {
	return &agentService{
		knowledgeBaseService: &t21PromptKBService{kbs: map[string]*types.KnowledgeBase{
			p1bPromptForeignKB: {
				ID: p1bPromptForeignKB, TenantID: p1bPromptForeignT,
				Name: "P1B-FOREIGN-SECRET-KB", Type: types.KnowledgeBaseTypeDocument,
			},
			p1bPromptSharedKB: {
				ID: p1bPromptSharedKB, TenantID: p1bPromptForeignT,
				Name: "P1B-SHARED-KB", Type: types.KnowledgeBaseTypeDocument,
			},
		}},
		knowledgeService: &t21PromptKnowledgeService{},
	}
}

// TestP1bFullPromptSkipsCrossTenantKBOutsideAuthorizedSet 覆盖 A16/A-L1：
// 调用者租户 7 的 agent @提及租户 8 的 KB，但该 KB 不在已授权集合
// （kbTenantMap 为空）时，名称/描述不得进入 prompt；当前跨租户分支无任何
// 校验直接 append（红）。
func TestP1bFullPromptSkipsCrossTenantKBOutsideAuthorizedSet(t *testing.T) {
	svc := p1bPromptCrossTenantService()
	ctx := t21AgentContext(allowAllServiceTestACL{})

	kbInfos, err := svc.getKnowledgeBaseInfos(ctx, []string{p1bPromptForeignKB}, nil)
	require.NoError(t, err)
	assert.Empty(t, kbInfos,
		"未授权跨租户 KB 的元数据不得进入 system prompt")
}

// TestP1bFullPromptKeepsAuthorizedCrossTenantKB 是 A16 守卫：
// kbTenantMap 显式授权（buildSearchTargets 口径）时保留跨租户 KB 元数据。
func TestP1bFullPromptKeepsAuthorizedCrossTenantKB(t *testing.T) {
	svc := p1bPromptCrossTenantService()
	ctx := t21AgentContext(allowAllServiceTestACL{})

	kbInfos, err := svc.getKnowledgeBaseInfos(
		ctx, []string{p1bPromptSharedKB}, map[string]uint64{p1bPromptSharedKB: p1bPromptForeignT})
	require.NoError(t, err)
	require.Len(t, kbInfos, 1, "已授权共享 KB 的元数据应保留")
	assert.Equal(t, "P1B-SHARED-KB", kbInfos[0].Name)
}

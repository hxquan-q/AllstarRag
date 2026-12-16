package service

// CP3 修复轮红阶段（A10/L12）：prompt KB 元数据 fail-closed 收口。
//   - 单个 KB 查询失败必须跳过，不得以「ID-only」形式进入 system prompt；
//   - ctx 没有 caller（TenantID==0）时，同租户 KB 元数据一律不产出。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCP3P1bPromptSkipsKBOnLookupFailure 覆盖 A10 第一处缝隙：
// getKnowledgeBaseInfos 单库查询失败时必须 continue，而不是 append 一条
// Name=ID 的占位元数据（会把不可验证的 KB 以 ID 形式写进 prompt）。
func TestCP3P1bPromptSkipsKBOnLookupFailure(t *testing.T) {
	svc := t21PromptAgentService()
	ctx := t21AgentContext(allowAllServiceTestACL{})

	kbInfos, err := svc.getKnowledgeBaseInfos(ctx, []string{"kb-cp3-missing"}, nil)
	require.NoError(t, err)
	assert.Empty(t, kbInfos,
		"查询失败的 KB 不得以 ID-only 元数据进入 prompt")
}

// TestCP3P1bPromptZeroCallerEmitsNoMetadata 覆盖 A10 第二处缝隙：
// nil/零 caller（TenantID==0）时，同租户 KB 的元数据也不得产出；
// 当前条件 kb.TenantID == caller.TenantID 为假而跳过 ACL，直接泄露元数据。
func TestCP3P1bPromptZeroCallerEmitsNoMetadata(t *testing.T) {
	svc := t21PromptAgentService()
	// 故意不写 caller：TenantID==0；解析器存在且放行也不能产出同租户元数据。
	ctx := access.WithKBReadACL(context.Background(), allowAllServiceTestACL{})
	ctx = context.WithValue(ctx, types.TenantIDContextKey, t21AgentTenant)

	kbInfos, err := svc.getKnowledgeBaseInfos(ctx, []string{"kb-t21-allowed"}, nil)
	require.NoError(t, err)
	assert.Empty(t, kbInfos,
		"零 caller 时同租户 KB 元数据必须 fail-closed，不得进入 prompt")
}

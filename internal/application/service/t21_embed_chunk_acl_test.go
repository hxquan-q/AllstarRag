package service

// T21 红阶段：/embed/:id/chunks/:chunk_id 必须校验父知识库的读权限。
// agent 的 KBSelectionMode=all 只表示"候选范围是全部"，不表示跳过 ACL（AC-28）。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func t21EmbedACLContext(tenantID uint64, acl access.KBReadACL) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
	ctx = types.WithCaller(ctx, types.Caller{
		TenantID: tenantID, UserID: "t21-embed-user", Role: types.TenantRoleViewer,
	})
	if acl != nil {
		ctx = access.WithKBReadACL(ctx, acl)
	}
	return ctx
}

func t21AllModeChunkService(chunk *types.Chunk) *embedChannelService {
	return newEmbedChunkService(
		&types.CustomAgent{ID: "agent-t21", Config: types.CustomAgentConfig{KBSelectionMode: "all"}},
		map[string]*types.Chunk{chunk.ID: chunk},
	)
}

func TestT21EmbedChunkAllModeRejectsUnreadableParentKB(t *testing.T) {
	chunk := &types.Chunk{
		ID: "chunk-t21-secret", TenantID: 5, KnowledgeBaseID: "kb-t21-secret",
	}
	svc := t21AllModeChunkService(chunk)
	ch := &types.EmbedChannel{ID: "ch-t21", TenantID: 5, AgentID: "agent-t21"}
	ctx := t21EmbedACLContext(5, &stubServiceKBACL{effective: types.EffectiveAccess{}})

	got, err := svc.EmbedChunk(ctx, ch, chunk.ID)
	require.Error(t, err, "all 模式不得直接放行未授权父 KB 的 chunk")
	require.Nil(t, got)
}

func TestT21EmbedChunkAllModeServesReadableParentKB(t *testing.T) {
	chunk := &types.Chunk{
		ID: "chunk-t21-ok", TenantID: 5, KnowledgeBaseID: "kb-t21-ok",
	}
	svc := t21AllModeChunkService(chunk)
	ch := &types.EmbedChannel{ID: "ch-t21", TenantID: 5, AgentID: "agent-t21"}
	ctx := t21EmbedACLContext(5, allowAllServiceTestACL{})

	got, err := svc.EmbedChunk(ctx, ch, chunk.ID)
	require.NoError(t, err)
	require.Equal(t, chunk.ID, got.ID)
}

func TestT21EmbedChunkFailsClosedWithoutACLResolver(t *testing.T) {
	chunk := &types.Chunk{
		ID: "chunk-t21-noacl", TenantID: 5, KnowledgeBaseID: "kb-t21-ok",
	}
	svc := t21AllModeChunkService(chunk)
	ch := &types.EmbedChannel{ID: "ch-t21", TenantID: 5, AgentID: "agent-t21"}

	got, err := svc.EmbedChunk(t21EmbedACLContext(5, nil), ch, chunk.ID)
	require.Error(t, err, "解析器缺失必须拒绝，不得回退为放行")
	require.Nil(t, got)
}

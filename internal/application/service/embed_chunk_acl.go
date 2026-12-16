package service

// embed 片段读取的父知识库读权限判定（T21 / AC-28 / AC-29）。
// agent 的 KBSelectionMode=all 只表示候选范围是全部，不表示跳过 ACL；
// 解析器缺失或报错一律拒绝。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// chunkParentKBReadable 报告调用者能否读取 chunk 的父知识库。
func chunkParentKBReadable(ctx context.Context, chunk *types.Chunk) bool {
	if chunk == nil || chunk.KnowledgeBaseID == "" || chunk.TenantID == 0 {
		return false
	}
	allowed, err := access.CheckKBRead(ctx, chunk.KnowledgeBaseID, chunk.TenantID)
	if err != nil {
		return false
	}
	return allowed
}

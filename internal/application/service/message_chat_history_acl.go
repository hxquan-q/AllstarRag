package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// withChatHistoryKBGrant 给配置里的聊天记录 KB 授单库读 grant。
//
// 该 KB 是租户级隐藏临时库：不出现在 KB 列表、无法绑定权限组，也不在
// D13 创建者集合里，同租户 viewer 的 ACL 自然读不到它。但消息搜索结果
// 仍由 restrictToOwnedSessions 按 OwnerID 复核归属，因此只对这个库放行
// 一次读授权，不对 is_temporary 做整体豁免。
func withChatHistoryKBGrant(ctx context.Context, cfg *types.ChatHistoryConfig) context.Context {
	if cfg == nil || !cfg.Enabled || cfg.KnowledgeBaseID == "" {
		return ctx
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID == 0 {
		return ctx
	}
	return (&access.KBAccess{
		KnowledgeBase:     &types.KnowledgeBase{ID: cfg.KnowledgeBaseID, TenantID: caller.TenantID},
		Caller:            caller,
		EffectiveTenantID: caller.TenantID,
		Permission:        types.OrgRoleViewer,
	}).WithGrant(ctx)
}

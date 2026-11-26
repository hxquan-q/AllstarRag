package service

// 组织共享列表的读权限过滤：IsMine 项来自本租户，必须和普通列表一样
// 走有效集合 ACL。跨租户项已由 share 授权表达，不在本文件处理。
// 单独成文件，避免共享服务的既有文件继续变长。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// filterMineOrganizationAgents 只保留 caller 有权读取的本租户 agent。
// 管理员 AllowAll 时全部保留；解析器缺失或报错时整批失败（fail-closed）。
func filterMineOrganizationAgents(
	ctx context.Context, items []*types.OrganizationSharedAgentItem,
) ([]*types.OrganizationSharedAgentItem, error) {
	mine := make([]*types.CustomAgent, 0, len(items))
	for _, item := range items {
		if item != nil && item.IsMine && item.Agent != nil {
			mine = append(mine, item.Agent)
		}
	}
	allowed, err := readableAgentSet(ctx, mine)
	if err != nil {
		return nil, err
	}
	if allowed == nil {
		return items, nil
	}
	filtered := make([]*types.OrganizationSharedAgentItem, 0, len(items))
	for _, item := range items {
		if item != nil && item.IsMine && item.Agent != nil {
			if _, ok := allowed[item.Agent.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// filterMineOrganizationKnowledgeBases 只保留 caller 有权读取的本租户知识库。
func filterMineOrganizationKnowledgeBases(
	ctx context.Context, items []*types.OrganizationSharedKnowledgeBaseItem,
) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	mine := make([]*types.KnowledgeBase, 0, len(items))
	for _, item := range items {
		if item != nil && item.IsMine && item.KnowledgeBase != nil {
			mine = append(mine, item.KnowledgeBase)
		}
	}
	if len(mine) == 0 {
		return items, nil
	}
	visible, err := access.FilterReadableKBs(ctx, mine)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(visible))
	for _, kb := range visible {
		allowed[kb.ID] = struct{}{}
	}
	filtered := make([]*types.OrganizationSharedKnowledgeBaseItem, 0, len(items))
	for _, item := range items {
		if item != nil && item.IsMine && item.KnowledgeBase != nil {
			if _, ok := allowed[item.KnowledgeBase.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// readableAgentSet 返回可读 agent ID 集合；输入为空时返回 nil，
// 表示调用方无需过滤。
func readableAgentSet(
	ctx context.Context, agents []*types.CustomAgent,
) (map[string]struct{}, error) {
	if len(agents) == 0 {
		return nil, nil
	}
	visible, err := access.FilterReadableAgents(ctx, agents)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(visible))
	for _, agent := range visible {
		allowed[agent.ID] = struct{}{}
	}
	return allowed, nil
}

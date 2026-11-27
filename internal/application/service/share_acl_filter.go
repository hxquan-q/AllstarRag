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
// 列表项由服务层自己组装（IsMine 项必带 Agent），空集由 ACL 函数直接返回。
func filterMineOrganizationAgents(
	ctx context.Context, items []*types.OrganizationSharedAgentItem,
) ([]*types.OrganizationSharedAgentItem, error) {
	mine := make([]*types.CustomAgent, 0, len(items))
	for _, item := range items {
		if item.IsMine {
			mine = append(mine, item.Agent)
		}
	}
	visible, err := access.FilterReadableAgents(ctx, mine)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(visible))
	for _, agent := range visible {
		allowed[agent.ID] = struct{}{}
	}
	filtered := make([]*types.OrganizationSharedAgentItem, 0, len(items))
	for _, item := range items {
		if item.IsMine {
			if _, ok := allowed[item.Agent.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// filterMineOrganizationKnowledgeBases 只保留 caller 有权读取的本租户知识库。
// 列表项由服务层自己组装（IsMine 项必带 KnowledgeBase），空集由 ACL 函数直接返回。
func filterMineOrganizationKnowledgeBases(
	ctx context.Context, items []*types.OrganizationSharedKnowledgeBaseItem,
) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	mine := make([]*types.KnowledgeBase, 0, len(items))
	for _, item := range items {
		if item.IsMine {
			mine = append(mine, item.KnowledgeBase)
		}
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
		if item.IsMine {
			if _, ok := allowed[item.KnowledgeBase.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

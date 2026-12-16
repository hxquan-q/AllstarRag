package handler

// 组织面读出口的 ACL 过滤（F2）。
// IsMine（来源租户 = 当前租户）的共享项必须和普通列表一样走有效集合 ACL；
// 跨租户共享已由 share 自身授权，不在本文件处理。
// 单独成文件，避免 organization.go 继续变长。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
)

// filterOrgMineKBShares 只剔除 caller 无权读取的本租户 KB 共享。
// 管理员 AllowAll 时全部保留；解析器缺失或报错整批失败（fail-closed）。
func filterOrgMineKBShares(
	ctx context.Context, tenantID uint64, shares []*types.KnowledgeBaseShare,
) ([]*types.KnowledgeBaseShare, error) {
	mine := make([]*types.KnowledgeBase, 0, len(shares))
	for _, share := range shares {
		if share != nil && share.SourceTenantID == tenantID && share.KnowledgeBase != nil {
			mine = append(mine, share.KnowledgeBase)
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
	filtered := make([]*types.KnowledgeBaseShare, 0, len(shares))
	for _, share := range shares {
		if share == nil {
			continue
		}
		if share.SourceTenantID == tenantID && share.KnowledgeBase != nil {
			if _, ok := allowed[share.KnowledgeBase.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, share)
	}
	return filtered, nil
}

// filterOrgMineAgentShares 只剔除 caller 无权读取的本租户 agent 共享。
func filterOrgMineAgentShares(
	ctx context.Context, tenantID uint64, shares []*types.AgentShare,
) ([]*types.AgentShare, error) {
	mine := make([]*types.CustomAgent, 0, len(shares))
	for _, share := range shares {
		if share != nil && share.SourceTenantID == tenantID && share.Agent != nil {
			mine = append(mine, share.Agent)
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
	filtered := make([]*types.AgentShare, 0, len(shares))
	for _, share := range shares {
		if share == nil {
			continue
		}
		if share.SourceTenantID == tenantID && share.Agent != nil {
			if _, ok := allowed[share.Agent.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, share)
	}
	return filtered, nil
}

// filterOrgMineAgentItems 只剔除 caller 无权读取的本租户 agent 列表项。
// 跨租户项原样保留。
func filterOrgMineAgentItems(
	ctx context.Context, items []*types.OrganizationSharedAgentItem,
) ([]*types.OrganizationSharedAgentItem, error) {
	mine := make([]*types.CustomAgent, 0, len(items))
	for _, item := range items {
		if item != nil && item.IsMine && item.Agent != nil {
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
		if item == nil {
			continue
		}
		if item.IsMine && item.Agent != nil {
			if _, ok := allowed[item.Agent.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// filterOrgMineCarriedKBItems 只过滤「本租户 agent 携带」的 KB 列表项
// （ShareID 为空表示不是直接共享）。直接共享项已由 service 层过滤，
// 这里不重复处理。解析器缺失/故障返回错误，由调用方按 500 拒绝。
func filterOrgMineCarriedKBItems(
	ctx context.Context,
	items []*types.OrganizationSharedKnowledgeBaseItem,
) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	mine := make([]*types.KnowledgeBase, 0, len(items))
	for _, item := range items {
		if isMineCarriedKB(item) {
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
		if isMineCarriedKB(item) {
			if _, ok := allowed[item.KnowledgeBase.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// isMineCarriedKB 判定是否为 agent 携带的 KB 列表项（非直接共享）。
func isMineCarriedKB(item *types.OrganizationSharedKnowledgeBaseItem) bool {
	return item != nil && item.IsMine && item.ShareID == "" &&
		item.KnowledgeBase != nil
}

// carriedKBIDs 返回 agent 携带的 KB 中当前主体可读的 ID。
// 跨租户 agent 的 KB 由共享授权表达，不走本租户 ACL，原样返回；
// 本租户 agent 且确实携带 KB 时才过 ACL（R2-M1）。
func (h *OrganizationHandler) carriedKBIDs(
	ctx context.Context, tenantID uint64, agent *types.CustomAgent, kbIDs []string,
) ([]string, error) {
	if agent.TenantID != tenantID || len(kbIDs) == 0 {
		return kbIDs, nil
	}
	return filterOrgOwnKBIDs(ctx, tenantID, kbIDs)
}

// filterOrgOwnKBIDs 对批量共享 KB ID 做 ACL 过滤。
//
// 批量接口只回传 ID、不带来源租户，这里按「本租户知识库」处理：
// 未授权的本租户 KB 会被剔除。跨租户共享 KB 不在此批量口径内，
// 因此侧栏计数只统计本租户可读项（与 F2 的 IsMine 口径一致）。
func filterOrgOwnKBIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	kbs := make([]*types.KnowledgeBase, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		kbs = append(kbs, &types.KnowledgeBase{ID: id, TenantID: tenantID})
	}
	visible, err := access.FilterReadableKBs(ctx, kbs)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(visible))
	for _, kb := range visible {
		allowed[kb.ID] = struct{}{}
	}
	filtered := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := allowed[id]; ok {
			filtered = append(filtered, id)
		}
	}
	return filtered, nil
}

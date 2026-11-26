package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// permissionCreatedResourceLister 实现 interfaces.PermissionCreatedResourceLister：
// 按创建者列出同租户内的知识库与自定义 agent，供 D13「创建者可见」使用。
// 查询必须带 tenantID，避免跨租户串读；任一仓储缺失时由调用方 fail-closed。
type permissionCreatedResourceLister struct {
	kbs    interfaces.KnowledgeBaseRepository
	agents interfaces.CustomAgentRepository
}

// NewPermissionCreatedResourceLister 构造创建者资源查询器。
// 传给 PermissionGroupService 的实例必须非 nil，否则 EffectiveAccess 会拒绝。
func NewPermissionCreatedResourceLister(
	kbs interfaces.KnowledgeBaseRepository,
	agents interfaces.CustomAgentRepository,
) interfaces.PermissionCreatedResourceLister {
	return &permissionCreatedResourceLister{kbs: kbs, agents: agents}
}

// ListKnowledgeBaseIDsByCreator 返回某用户在指定租户创建的知识库 ID。
func (l *permissionCreatedResourceLister) ListKnowledgeBaseIDsByCreator(
	ctx context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	if creatorID == "" {
		return nil, nil
	}
	return l.kbs.ListKnowledgeBaseIDsByCreator(ctx, tenantID, creatorID)
}

// ListAgentIDsByCreator 返回某用户在指定租户创建的自定义 agent ID。
func (l *permissionCreatedResourceLister) ListAgentIDsByCreator(
	ctx context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	if creatorID == "" {
		return nil, nil
	}
	return l.agents.ListAgentIDsByCreator(ctx, tenantID, creatorID)
}

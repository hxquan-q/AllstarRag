package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// kbCreatorLister / agentCreatorLister 是可选窄接口：生产仓储实现了
// 按创建者直查；测试 fake 未实现时退回按租户取全量再过滤，保持兼容。
type kbCreatorLister interface {
	ListKnowledgeBaseIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

type agentCreatorLister interface {
	ListAgentIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

// permissionCreatedResourceLister 实现 interfaces.PermissionCreatedResourceLister：
// 按创建者列出同租户内的知识库与自定义 agent，供 D13「创建者可见」使用。
// 查询始终带 tenantID，避免跨租户串读；creatorID 为空时返回空集。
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
	if direct, ok := l.kbs.(kbCreatorLister); ok {
		return direct.ListKnowledgeBaseIDsByCreator(ctx, tenantID, creatorID)
	}
	kbs, err := l.kbs.ListKnowledgeBasesByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for _, kb := range kbs {
		if kb != nil && kb.TenantID == tenantID && kb.CreatorID == creatorID {
			ids = append(ids, kb.ID)
		}
	}
	return ids, nil
}

// ListAgentIDsByCreator 返回某用户在指定租户创建的自定义 agent ID。
func (l *permissionCreatedResourceLister) ListAgentIDsByCreator(
	ctx context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	if creatorID == "" {
		return nil, nil
	}
	if direct, ok := l.agents.(agentCreatorLister); ok {
		return direct.ListAgentIDsByCreator(ctx, tenantID, creatorID)
	}
	agents, err := l.agents.ListAgentsByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for _, agent := range agents {
		if agent != nil && agent.TenantID == tenantID && agent.CreatedBy == creatorID {
			ids = append(ids, agent.ID)
		}
	}
	return ids, nil
}

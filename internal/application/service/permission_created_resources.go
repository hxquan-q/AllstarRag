package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// kbCreatorLister / agentCreatorLister 是创建者直查的窄接口。生产仓储必须
// 实现它们，构造函数里一次性断言，缺失时启动期报错（fail-fast），
// 不再保留「按租户取全量再过滤」的测试兼容兜底。
type kbCreatorLister interface {
	ListKnowledgeBaseIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

type agentCreatorLister interface {
	ListAgentIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

// permissionCreatedResourceLister 实现 interfaces.PermissionCreatedResourceLister：
// 按创建者列出同租户内的知识库与自定义 agent，供 D13「创建者可见」使用。
// 查询始终带 tenantID，避免跨租户串读；creatorID 为空时由调用方提前返回。
type permissionCreatedResourceLister struct {
	kbs    kbCreatorLister
	agents agentCreatorLister
}

// NewPermissionCreatedResourceLister 构造创建者资源查询器。
// 仓储未实现创建者直查时返回错误，由容器在启动期暴露，绝不静默降级。
func NewPermissionCreatedResourceLister(
	kbs interfaces.KnowledgeBaseRepository,
	agents interfaces.CustomAgentRepository,
) (interfaces.PermissionCreatedResourceLister, error) {
	kbLister, ok := kbs.(kbCreatorLister)
	if !ok {
		return nil, errors.New(
			"permission created-resource: knowledge base repository lacks ListKnowledgeBaseIDsByCreator",
		)
	}
	agentLister, ok := agents.(agentCreatorLister)
	if !ok {
		return nil, errors.New(
			"permission created-resource: custom agent repository lacks ListAgentIDsByCreator",
		)
	}
	return &permissionCreatedResourceLister{kbs: kbLister, agents: agentLister}, nil
}

// ListKnowledgeBaseIDsByCreator 返回某用户在指定租户创建的知识库 ID。
func (l *permissionCreatedResourceLister) ListKnowledgeBaseIDsByCreator(
	ctx context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	return l.kbs.ListKnowledgeBaseIDsByCreator(ctx, tenantID, creatorID)
}

// ListAgentIDsByCreator 返回某用户在指定租户创建的自定义 agent ID。
func (l *permissionCreatedResourceLister) ListAgentIDsByCreator(
	ctx context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	return l.agents.ListAgentIDsByCreator(ctx, tenantID, creatorID)
}

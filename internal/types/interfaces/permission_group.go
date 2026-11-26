package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// PermissionGroupRepository persists permission groups, explicit members,
// resource bindings and per-user allow grants. Every lookup is tenant scoped.
type PermissionGroupRepository interface {
	EnsureDepartmentGroup(ctx context.Context, tenantID uint64, departmentKey, name string) (
		*types.PermissionGroup, error)
	EnsureAllMembersGroup(ctx context.Context, tenantID uint64, name string) (*types.PermissionGroup, error)
	GetGroupByID(ctx context.Context, groupID string) (*types.PermissionGroup, error)
	ListGroupsByMember(ctx context.Context, tenantID uint64, userID string) ([]*types.PermissionGroup, error)
	ListAllMembersGroups(ctx context.Context, tenantID uint64) ([]*types.PermissionGroup, error)
	AddMember(ctx context.Context, tenantID uint64, groupID, userID string) error
	RemoveMember(ctx context.Context, tenantID uint64, groupID, userID string) error
	BindKnowledgeBase(ctx context.Context, tenantID uint64, groupID, kbID string) error
	UnbindKnowledgeBase(ctx context.Context, tenantID uint64, groupID, kbID string) error
	BindAgent(ctx context.Context, tenantID uint64, groupID, agentID string) error
	UnbindAgent(ctx context.Context, tenantID uint64, groupID, agentID string) error
	AddUserGrant(ctx context.Context, tenantID uint64, userID, resourceType, resourceID string) error
	RemoveUserGrant(ctx context.Context, tenantID uint64, userID, resourceType, resourceID string) error
	ListKnowledgeBaseIDsByGroups(ctx context.Context, tenantID uint64, groupIDs []string) ([]string, error)
	ListAgentIDsByGroups(ctx context.Context, tenantID uint64, groupIDs []string) ([]string, error)
	ListUserGrantIDs(ctx context.Context, tenantID uint64, userID, resourceType string) ([]string, error)
}

// PermissionCreatedResourceLister lists resources created by one user.
// 创建者可见（D13）的窄接口；由 T03/T04 接线时的实现提供。
type PermissionCreatedResourceLister interface {
	ListKnowledgeBaseIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
	ListAgentIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

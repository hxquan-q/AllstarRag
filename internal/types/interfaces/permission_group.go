package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// PermissionGroupRepository 持久化权限组、显式成员、资源绑定与个人例外。
// 除 GetGroupByID 外，所有查询都带租户过滤；GetGroupByID 只按主键查，
// 调用方必须自行校验组的 tenant_id，禁止直接跨租户使用。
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

// PermissionGroupAdminRepository 是管理端专用仓储，嵌入基础接口以复用
// 有效集合计算所需的读方法。之所以独立成接口而不是并进基础接口：
// 基础接口被有效集合服务及其测试 fake 使用，扩接口会连带扩大 fake 的实现面。
// 生产实现由同一个 permissionGroupRepository 提供（第二个构造器），
// 因此不产生两套存储逻辑。
type PermissionGroupAdminRepository interface {
	PermissionGroupRepository
	// ListGroups 列出租户内全部组（含全员组），按创建时间排序。
	ListGroups(ctx context.Context, tenantID uint64) ([]*types.PermissionGroup, error)
	// CreateDepartmentGroup 新建部门组；同租户同 department_key 已存在时
	// 返回 ErrPermissionGroupAlreadyExists。
	CreateDepartmentGroup(
		ctx context.Context, tenantID uint64, name, departmentKey string,
	) (*types.PermissionGroup, error)
	// CreateAllMembersGroup 新建全员组；同租户已存在时返回
	// ErrPermissionGroupAlreadyExists。
	CreateAllMembersGroup(
		ctx context.Context, tenantID uint64, name string,
	) (*types.PermissionGroup, error)
	// RenameGroup 改组名。id+tenant 不匹配返回 ErrPermissionGroupNotFound。
	RenameGroup(ctx context.Context, tenantID uint64, groupID, name string) error
	// DeleteGroup 删除组及其成员/agent/KB 绑定行；个人例外是用户级，不删除。
	DeleteGroup(ctx context.Context, tenantID uint64, groupID string) error
	// ListMemberIDs 列出组内显式成员（全员组为空，成员动态展开）。
	ListMemberIDs(ctx context.Context, tenantID uint64, groupID string) ([]string, error)
	// ReplaceMembers 用 userIDs 幂等覆盖组内显式成员。
	ReplaceMembers(ctx context.Context, tenantID uint64, groupID string, userIDs []string) error
	// ReplaceAgents 用 agentIDs 幂等覆盖组绑定的 agent。
	ReplaceAgents(ctx context.Context, tenantID uint64, groupID string, agentIDs []string) error
	// ReplaceKnowledgeBases 用 kbIDs 幂等覆盖组绑定的知识库。
	ReplaceKnowledgeBases(ctx context.Context, tenantID uint64, groupID string, kbIDs []string) error
	// ListUserGrants 列出某用户在本租户的个人例外。
	ListUserGrants(ctx context.Context, tenantID uint64, userID string) ([]types.PermissionGrantRef, error)
	// ReplaceUserGrants 用 grants 幂等覆盖某用户的个人例外（只有 allow）。
	ReplaceUserGrants(
		ctx context.Context, tenantID uint64, userID string, grants []types.PermissionGrantRef,
	) error
	// ListExistingUserIDs 返回 ids 中确实属于当前租户的用户 ID。
	ListExistingUserIDs(ctx context.Context, tenantID uint64, ids []string) ([]string, error)
	// ListExistingAgentIDs 返回 ids 中确实属于当前租户的自定义 agent ID。
	ListExistingAgentIDs(ctx context.Context, tenantID uint64, ids []string) ([]string, error)
	// ListExistingKnowledgeBaseIDs 返回 ids 中确实属于当前租户的知识库 ID。
	ListExistingKnowledgeBaseIDs(ctx context.Context, tenantID uint64, ids []string) ([]string, error)
}

// PermissionCreatedResourceLister 按创建者列出资源（D13 创建者可见的窄接口）：
// 由知识库与智能体的仓储实现提供，权限组服务计算有效集合时使用。
type PermissionCreatedResourceLister interface {
	ListKnowledgeBaseIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
	ListAgentIDsByCreator(ctx context.Context, tenantID uint64, creatorID string) ([]string, error)
}

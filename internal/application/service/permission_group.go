package service

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// ErrPermissionResolverUnavailable 表示权限组仓储或创建者解析器缺失。
// 此时一律返回空集与错误，绝不回退为放行（fail-closed）。
var ErrPermissionResolverUnavailable = errors.New("permission resolver unavailable")

// ErrInvalidPermissionResourceType 表示个人例外的资源类型非法（只允许 kb / agent）。
var ErrInvalidPermissionResourceType = errors.New("invalid permission resource type")

// defaultTenantProvider 是只读主空间 ID 的窄接口。ACL 收窄只需要知道
// default_tenant_id，不读取外壳是否开启（D41：默认空间恒按 ACL）。
type defaultTenantProvider interface {
	DefaultTenantID() uint64
}

// PermissionGroupService 负责建组、成员/绑定/个人例外写入与有效集合计算。
// 它不读取外壳开关：ACL 收窄只看 default_tenant_id（A3）。
type PermissionGroupService struct {
	repo          interfaces.PermissionGroupRepository
	created       interfaces.PermissionCreatedResourceLister
	defaultTenant defaultTenantProvider
}

// NewPermissionGroupService 创建权限组服务。
func NewPermissionGroupService(
	repo interfaces.PermissionGroupRepository,
	created interfaces.PermissionCreatedResourceLister,
) *PermissionGroupService {
	return &PermissionGroupService{repo: repo, created: created}
}

// WithSingleTenantService 注入主空间 ID 来源（A3）。这里只取
// DefaultTenantID，不看 IsEnabled：外壳关闭时默认空间仍按 ACL。
// 未接线时保持既有行为（所有租户都按有效集合）。
func (s *PermissionGroupService) WithSingleTenantService(svc interfaces.SingleTenantService) {
	s.defaultTenant = svc
}

// defaultTenantID 返回主空间 ID；未接线时返回 0，调用方保持原有 ACL 行为。
func (s *PermissionGroupService) defaultTenantID() uint64 {
	if s.defaultTenant == nil {
		return 0
	}
	return s.defaultTenant.DefaultTenantID()
}

// EnsureDepartmentGroup 幂等创建部门组。
func (s *PermissionGroupService) EnsureDepartmentGroup(
	ctx context.Context, tenantID uint64, departmentKey, name string,
) (*types.PermissionGroup, error) {
	return s.repo.EnsureDepartmentGroup(ctx, tenantID, departmentKey, name)
}

// EnsureAllMembersGroup 幂等创建每租户唯一的全员组。
func (s *PermissionGroupService) EnsureAllMembersGroup(
	ctx context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	return s.repo.EnsureAllMembersGroup(ctx, tenantID, name)
}

// AddMember 追加显式组成员，幂等。
func (s *PermissionGroupService) AddMember(
	ctx context.Context, tenantID uint64, groupID, userID string,
) error {
	return s.repo.AddMember(ctx, tenantID, groupID, userID)
}

// BindKnowledgeBase 给组绑定知识库，幂等。
func (s *PermissionGroupService) BindKnowledgeBase(
	ctx context.Context, tenantID uint64, groupID, kbID string,
) error {
	return s.repo.BindKnowledgeBase(ctx, tenantID, groupID, kbID)
}

// BindAgent 给组绑定 agent，幂等。
func (s *PermissionGroupService) BindAgent(
	ctx context.Context, tenantID uint64, groupID, agentID string,
) error {
	return s.repo.BindAgent(ctx, tenantID, groupID, agentID)
}

// AddUserGrant 写入个人例外。只有 allow；非法资源类型返回
// ErrInvalidPermissionResourceType。
func (s *PermissionGroupService) AddUserGrant(
	ctx context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	if !types.IsValidPermissionResourceType(resourceType) {
		return ErrInvalidPermissionResourceType
	}
	return s.repo.AddUserGrant(ctx, tenantID, userID, resourceType, resourceID)
}

// EffectiveAccess 计算主体在租户内的有效资源集合。
// 判定顺序（fail-closed）：依赖缺失 → 系统管理员 → admin/owner →
// 机器主体（只取全员组）→ 普通 viewer（组并集 + 个人例外 + 创建者资源）。
// 任何一步出错都返回空集与错误。
func (s *PermissionGroupService) EffectiveAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	if s.repo == nil || s.created == nil {
		return types.EffectiveAccess{}, ErrPermissionResolverUnavailable
	}
	// A3/D41：ACL 只对 single_tenant.default_tenant_id 生效。其他租户恢复
	// P2 前的读行为（allow-all），不因缺全员组而返回空列表；默认空间无论
	// 外壳开关如何都继续按有效集合判定。access 包不读外壳开关，这里只
	// 用注入的主空间 ID，HTTP/IM/agent/后台路径共用同一口径。
	if defaultTenantID := s.defaultTenantID(); defaultTenantID != 0 && caller.TenantID != defaultTenantID {
		return types.EffectiveAccess{AllowAll: true}, nil
	}
	if types.IsSystemAdminFromContext(ctx) || caller.Role.HasPermission(types.TenantRoleAdmin) {
		return types.EffectiveAccess{AllowAll: true}, nil
	}
	if principal, ok := types.PrincipalFromContext(ctx); ok && principal.Type != types.PrincipalWebUser {
		return s.machineAccess(ctx, caller)
	}
	return s.viewerAccess(ctx, caller)
}

// machineAccess 让机器主体按全员 viewer 处理：只取全员组资源，
// 不取部门组、个人例外或创建者资源。
func (s *PermissionGroupService) machineAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	allGroups, err := s.repo.ListAllMembersGroups(ctx, caller.TenantID)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	groupIDs := make([]string, 0, len(allGroups))
	for _, group := range allGroups {
		groupIDs = append(groupIDs, group.ID)
	}
	return s.accessFromGroups(ctx, caller.TenantID, groupIDs)
}

// viewerAccess 计算普通 viewer 的有效集合：显式组 ∪ 全员组的绑定，
// 再加个人例外与自己创建的资源。
func (s *PermissionGroupService) viewerAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	groupIDs, err := s.viewerGroupIDs(ctx, caller)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	access, err := s.accessFromGroups(ctx, caller.TenantID, groupIDs)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	if err := s.addUserGrants(ctx, caller, &access); err != nil {
		return types.EffectiveAccess{}, err
	}
	if err := s.addCreatedResources(ctx, caller, &access); err != nil {
		return types.EffectiveAccess{}, err
	}
	return access, nil
}

// viewerGroupIDs 返回 viewer 所属的显式组与全员组 ID（去重）。
func (s *PermissionGroupService) viewerGroupIDs(
	ctx context.Context, caller types.Caller,
) ([]string, error) {
	memberGroups, err := s.repo.ListGroupsByMember(ctx, caller.TenantID, caller.UserID)
	if err != nil {
		return nil, err
	}
	allGroups, err := s.repo.ListAllMembersGroups(ctx, caller.TenantID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(memberGroups)+len(allGroups))
	ids := make([]string, 0, len(memberGroups)+len(allGroups))
	for _, groups := range [][]*types.PermissionGroup{memberGroups, allGroups} {
		for _, group := range groups {
			if _, ok := seen[group.ID]; ok {
				continue
			}
			seen[group.ID] = struct{}{}
			ids = append(ids, group.ID)
		}
	}
	return ids, nil
}

// accessFromGroups 汇总给定组的 KB / agent 绑定。
func (s *PermissionGroupService) accessFromGroups(
	ctx context.Context, tenantID uint64, groupIDs []string,
) (types.EffectiveAccess, error) {
	kbIDs, err := s.repo.ListKnowledgeBaseIDsByGroups(ctx, tenantID, groupIDs)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	agentIDs, err := s.repo.ListAgentIDsByGroups(ctx, tenantID, groupIDs)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	return newEffectiveAccess(kbIDs, agentIDs), nil
}

// addUserGrants 合并个人例外（仅 allow）。
func (s *PermissionGroupService) addUserGrants(
	ctx context.Context, caller types.Caller, access *types.EffectiveAccess,
) error {
	grantKBs, err := s.repo.ListUserGrantIDs(ctx, caller.TenantID, caller.UserID, types.PermissionResourceKB)
	if err != nil {
		return err
	}
	grantAgents, err := s.repo.ListUserGrantIDs(
		ctx, caller.TenantID, caller.UserID, types.PermissionResourceAgent)
	if err != nil {
		return err
	}
	addToSet(access.KBIDs, grantKBs)
	addToSet(access.AgentIDs, grantAgents)
	return nil
}

// addCreatedResources 合并用户自己创建的资源（D13 创建者可见）。
// 没有用户身份时不查询，避免误把匿名占位当成创建者。
func (s *PermissionGroupService) addCreatedResources(
	ctx context.Context, caller types.Caller, access *types.EffectiveAccess,
) error {
	if strings.TrimSpace(caller.UserID) == "" {
		return nil
	}
	createdKBs, err := s.created.ListKnowledgeBaseIDsByCreator(ctx, caller.TenantID, caller.UserID)
	if err != nil {
		return err
	}
	createdAgents, err := s.created.ListAgentIDsByCreator(ctx, caller.TenantID, caller.UserID)
	if err != nil {
		return err
	}
	addToSet(access.KBIDs, createdKBs)
	addToSet(access.AgentIDs, createdAgents)
	return nil
}

func newEffectiveAccess(kbIDs, agentIDs []string) types.EffectiveAccess {
	access := types.EffectiveAccess{
		KBIDs:    make(map[string]struct{}, len(kbIDs)),
		AgentIDs: make(map[string]struct{}, len(agentIDs)),
	}
	addToSet(access.KBIDs, kbIDs)
	addToSet(access.AgentIDs, agentIDs)
	return access
}

func addToSet(set map[string]struct{}, ids []string) {
	for _, id := range ids {
		set[id] = struct{}{}
	}
}

package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrDepartmentKeyRequired 表示建部门组时 department_key 为空。
// 空部门员工只属于全员组，不产生部门组行。
var ErrDepartmentKeyRequired = errors.New("department key required")

// ErrPermissionGroupNotFound 表示按 ID 查不到权限组。
var ErrPermissionGroupNotFound = errors.New("permission group not found")

type permissionGroupRepository struct {
	db *gorm.DB
}

// NewPermissionGroupRepository 创建权限组仓储。
func NewPermissionGroupRepository(db *gorm.DB) interfaces.PermissionGroupRepository {
	return &permissionGroupRepository{db: db}
}

// EnsureDepartmentGroup 按 (tenant_id, department_key) 幂等建组。
// 插入撞唯一索引时重读已有行，保证并发下只产生一行。
func (r *permissionGroupRepository) EnsureDepartmentGroup(
	ctx context.Context, tenantID uint64, departmentKey, name string,
) (*types.PermissionGroup, error) {
	departmentKey = strings.TrimSpace(departmentKey)
	if departmentKey == "" {
		return nil, ErrDepartmentKeyRequired
	}
	if existing, err := r.findDepartmentGroup(ctx, tenantID, departmentKey); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	group := &types.PermissionGroup{
		ID:            uuid.NewString(),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
	}
	if err := r.db.WithContext(ctx).Create(group).Error; err != nil {
		return r.reloadDepartmentGroup(ctx, tenantID, departmentKey, err)
	}
	return group, nil
}

func (r *permissionGroupRepository) findDepartmentGroup(
	ctx context.Context, tenantID uint64, departmentKey string,
) (*types.PermissionGroup, error) {
	var group types.PermissionGroup
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND department_key = ? AND is_all_members = ?", tenantID, departmentKey, false).
		First(&group).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find department permission group: %w", err)
	}
	return &group, nil
}

// reloadDepartmentGroup 处理插入冲突：若已有行则返回它，否则保留原始错误。
func (r *permissionGroupRepository) reloadDepartmentGroup(
	ctx context.Context, tenantID uint64, departmentKey string, createErr error,
) (*types.PermissionGroup, error) {
	existing, err := r.findDepartmentGroup(ctx, tenantID, departmentKey)
	if err == nil && existing != nil {
		return existing, nil
	}
	return nil, fmt.Errorf("create department permission group: %w", createErr)
}

// EnsureAllMembersGroup 按 (tenant_id, is_all_members=true) 幂等建全员组。
// 全员组成员动态展开，不写成员行。
func (r *permissionGroupRepository) EnsureAllMembersGroup(
	ctx context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	if existing, err := r.findFirstAllMembersGroup(ctx, tenantID); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	group := &types.PermissionGroup{
		ID:           uuid.NewString(),
		TenantID:     tenantID,
		Name:         name,
		IsAllMembers: true,
	}
	if createErr := r.db.WithContext(ctx).Create(group).Error; createErr != nil {
		existing, err := r.findFirstAllMembersGroup(ctx, tenantID)
		if err == nil && existing != nil {
			return existing, nil
		}
		return nil, fmt.Errorf("create all-members permission group: %w", createErr)
	}
	return group, nil
}

func (r *permissionGroupRepository) findFirstAllMembersGroup(
	ctx context.Context, tenantID uint64,
) (*types.PermissionGroup, error) {
	var group types.PermissionGroup
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND is_all_members = ?", tenantID, true).
		Order("created_at ASC").
		First(&group).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find all-members permission group: %w", err)
	}
	return &group, nil
}

// GetGroupByID 按 ID 查组；不存在时返回 ErrPermissionGroupNotFound。
func (r *permissionGroupRepository) GetGroupByID(
	ctx context.Context, groupID string,
) (*types.PermissionGroup, error) {
	var group types.PermissionGroup
	err := r.db.WithContext(ctx).Where("id = ?", groupID).First(&group).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrPermissionGroupNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get permission group: %w", err)
	}
	return &group, nil
}

// ListGroupsByMember 列出某用户被显式加入的组（跨组去重由服务层负责）。
func (r *permissionGroupRepository) ListGroupsByMember(
	ctx context.Context, tenantID uint64, userID string,
) ([]*types.PermissionGroup, error) {
	var groups []*types.PermissionGroup
	err := r.db.WithContext(ctx).
		Model(&types.PermissionGroup{}).
		Joins("JOIN permission_group_members ON permission_group_members.group_id = permission_groups.id").
		Where("permission_group_members.user_id = ? AND permission_group_members.tenant_id = ? "+
			"AND permission_groups.tenant_id = ?", userID, tenantID, tenantID).
		Order("permission_groups.created_at ASC").
		Find(&groups).Error
	if err != nil {
		return nil, fmt.Errorf("list permission groups by member: %w", err)
	}
	return groups, nil
}

// ListAllMembersGroups 列出租户的全员组（正常最多一个）。
func (r *permissionGroupRepository) ListAllMembersGroups(
	ctx context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	var groups []*types.PermissionGroup
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND is_all_members = ?", tenantID, true).
		Order("created_at ASC").
		Find(&groups).Error
	if err != nil {
		return nil, fmt.Errorf("list all-members permission groups: %w", err)
	}
	return groups, nil
}

// AddMember 追加显式成员，重复调用幂等。
func (r *permissionGroupRepository) AddMember(
	ctx context.Context, tenantID uint64, groupID, userID string,
) error {
	member := &types.PermissionGroupMember{GroupID: groupID, UserID: userID, TenantID: tenantID}
	if err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(member).Error; err != nil {
		return fmt.Errorf("add permission group member: %w", err)
	}
	return nil
}

// RemoveMember 移除显式成员；不存在时视为成功。
func (r *permissionGroupRepository) RemoveMember(
	ctx context.Context, tenantID uint64, groupID, userID string,
) error {
	err := r.db.WithContext(ctx).
		Where("group_id = ? AND user_id = ? AND tenant_id = ?", groupID, userID, tenantID).
		Delete(&types.PermissionGroupMember{}).Error
	if err != nil {
		return fmt.Errorf("remove permission group member: %w", err)
	}
	return nil
}

// BindKnowledgeBase 绑定 KB，重复调用幂等。
func (r *permissionGroupRepository) BindKnowledgeBase(
	ctx context.Context, tenantID uint64, groupID, kbID string,
) error {
	binding := &types.PermissionGroupKnowledgeBase{GroupID: groupID, KBID: kbID, TenantID: tenantID}
	if err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(binding).Error; err != nil {
		return fmt.Errorf("bind knowledge base to permission group: %w", err)
	}
	return nil
}

// UnbindKnowledgeBase 解绑 KB；不存在时视为成功。
func (r *permissionGroupRepository) UnbindKnowledgeBase(
	ctx context.Context, tenantID uint64, groupID, kbID string,
) error {
	err := r.db.WithContext(ctx).
		Where("group_id = ? AND kb_id = ? AND tenant_id = ?", groupID, kbID, tenantID).
		Delete(&types.PermissionGroupKnowledgeBase{}).Error
	if err != nil {
		return fmt.Errorf("unbind knowledge base from permission group: %w", err)
	}
	return nil
}

// BindAgent 绑定 agent，重复调用幂等。
func (r *permissionGroupRepository) BindAgent(
	ctx context.Context, tenantID uint64, groupID, agentID string,
) error {
	binding := &types.PermissionGroupAgent{GroupID: groupID, AgentID: agentID, TenantID: tenantID}
	if err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(binding).Error; err != nil {
		return fmt.Errorf("bind agent to permission group: %w", err)
	}
	return nil
}

// UnbindAgent 解绑 agent；不存在时视为成功。
func (r *permissionGroupRepository) UnbindAgent(
	ctx context.Context, tenantID uint64, groupID, agentID string,
) error {
	err := r.db.WithContext(ctx).
		Where("group_id = ? AND agent_id = ? AND tenant_id = ?", groupID, agentID, tenantID).
		Delete(&types.PermissionGroupAgent{}).Error
	if err != nil {
		return fmt.Errorf("unbind agent from permission group: %w", err)
	}
	return nil
}

// AddUserGrant 写入个人例外（仅 allow）。非法资源类型直接拒绝。
func (r *permissionGroupRepository) AddUserGrant(
	ctx context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	if !types.IsValidPermissionResourceType(resourceType) {
		return fmt.Errorf("invalid permission resource type %q", resourceType)
	}
	grant := &types.PermissionUserGrant{
		UserID:       userID,
		TenantID:     tenantID,
		ResourceType: resourceType,
		ResourceID:   resourceID,
	}
	if err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(grant).Error; err != nil {
		return fmt.Errorf("add permission user grant: %w", err)
	}
	return nil
}

// RemoveUserGrant 移除个人例外；不存在时视为成功。
func (r *permissionGroupRepository) RemoveUserGrant(
	ctx context.Context, tenantID uint64, userID, resourceType, resourceID string,
) error {
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND tenant_id = ? AND resource_type = ? AND resource_id = ?",
			userID, tenantID, resourceType, resourceID).
		Delete(&types.PermissionUserGrant{}).Error
	if err != nil {
		return fmt.Errorf("remove permission user grant: %w", err)
	}
	return nil
}

// ListKnowledgeBaseIDsByGroups 返回这些组绑定的 KB ID（带租户过滤）。
func (r *permissionGroupRepository) ListKnowledgeBaseIDsByGroups(
	ctx context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&types.PermissionGroupKnowledgeBase{}).
		Where("tenant_id = ? AND group_id IN ?", tenantID, groupIDs).
		Order("kb_id ASC").
		Pluck("kb_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list permission group knowledge base ids: %w", err)
	}
	return ids, nil
}

// ListAgentIDsByGroups 返回这些组绑定的 agent ID（带租户过滤）。
func (r *permissionGroupRepository) ListAgentIDsByGroups(
	ctx context.Context, tenantID uint64, groupIDs []string,
) ([]string, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&types.PermissionGroupAgent{}).
		Where("tenant_id = ? AND group_id IN ?", tenantID, groupIDs).
		Order("agent_id ASC").
		Pluck("agent_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list permission group agent ids: %w", err)
	}
	return ids, nil
}

// ListUserGrantIDs 返回用户在某资源类型上的个人例外 ID（带租户过滤）。
func (r *permissionGroupRepository) ListUserGrantIDs(
	ctx context.Context, tenantID uint64, userID, resourceType string,
) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&types.PermissionUserGrant{}).
		Where("tenant_id = ? AND user_id = ? AND resource_type = ?", tenantID, userID, resourceType).
		Order("resource_id ASC").
		Pluck("resource_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list permission user grant ids: %w", err)
	}
	return ids, nil
}

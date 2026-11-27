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
)

// ErrPermissionGroupAlreadyExists 表示同租户已存在同名约束的权限组：
// 部门组按 department_key 唯一，全员组每租户唯一。
var ErrPermissionGroupAlreadyExists = errors.New("permission group already exists")

// NewPermissionGroupAdminRepository 是管理端仓储构造器。
// 返回同一 permissionGroupRepository 实现的宽接口，基础接口的构造器保持不变，
// 因此 T02 的 fake 与服务层测试无需改动。
func NewPermissionGroupAdminRepository(db *gorm.DB) interfaces.PermissionGroupAdminRepository {
	return &permissionGroupRepository{db: db}
}

// ListGroups 列出租户内全部组（含全员组），按创建时间排序。
func (r *permissionGroupRepository) ListGroups(
	ctx context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	var groups []*types.PermissionGroup
	err := r.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("created_at ASC, id ASC").
		Find(&groups).Error
	if err != nil {
		return nil, fmt.Errorf("list permission groups: %w", err)
	}
	return groups, nil
}

// CreateDepartmentGroup 新建部门组。department_key 非空，同租户唯一。
func (r *permissionGroupRepository) CreateDepartmentGroup(
	ctx context.Context, tenantID uint64, name, departmentKey string,
) (*types.PermissionGroup, error) {
	departmentKey = strings.TrimSpace(departmentKey)
	if departmentKey == "" {
		return nil, ErrDepartmentKeyRequired
	}
	existing, err := r.findDepartmentGroup(ctx, tenantID, departmentKey)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrPermissionGroupAlreadyExists
	}
	group := &types.PermissionGroup{
		ID:            uuid.NewString(),
		TenantID:      tenantID,
		Name:          name,
		DepartmentKey: departmentKey,
	}
	if err := r.db.WithContext(ctx).Create(group).Error; err != nil {
		// 并发插入撞唯一索引时，重查确认后返回业务错误而不是 500。
		if existing, checkErr := r.findDepartmentGroup(
			ctx, tenantID, departmentKey,
		); checkErr == nil && existing != nil {
			return nil, ErrPermissionGroupAlreadyExists
		}
		return nil, fmt.Errorf("create department permission group: %w", err)
	}
	return group, nil
}

// CreateAllMembersGroup 新建全员组。每租户最多一个，成员动态展开。
func (r *permissionGroupRepository) CreateAllMembersGroup(
	ctx context.Context, tenantID uint64, name string,
) (*types.PermissionGroup, error) {
	existing, err := r.findFirstAllMembersGroup(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrPermissionGroupAlreadyExists
	}
	group := &types.PermissionGroup{
		ID:           uuid.NewString(),
		TenantID:     tenantID,
		Name:         name,
		IsAllMembers: true,
	}
	if err := r.db.WithContext(ctx).Create(group).Error; err != nil {
		if existing, checkErr := r.findFirstAllMembersGroup(ctx, tenantID); checkErr == nil && existing != nil {
			return nil, ErrPermissionGroupAlreadyExists
		}
		return nil, fmt.Errorf("create all-members permission group: %w", err)
	}
	return group, nil
}

// RenameGroup 改组名。只允许改名，不动 department_key / is_all_members。
func (r *permissionGroupRepository) RenameGroup(
	ctx context.Context, tenantID uint64, groupID, name string,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureGroupOwnedByTenant(tx, tenantID, groupID); err != nil {
			return err
		}
		err := tx.Model(&types.PermissionGroup{}).
			Where("id = ? AND tenant_id = ?", groupID, tenantID).
			Update("name", name).Error
		if err != nil {
			return fmt.Errorf("rename permission group: %w", err)
		}
		return nil
	})
}

// DeleteGroup 删除组与成员/agent/KB 绑定行。个人例外是用户级数据，不删除。
func (r *permissionGroupRepository) DeleteGroup(
	ctx context.Context, tenantID uint64, groupID string,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureGroupOwnedByTenant(tx, tenantID, groupID); err != nil {
			return err
		}
		children := []any{
			&types.PermissionGroupMember{},
			&types.PermissionGroupAgent{},
			&types.PermissionGroupKnowledgeBase{},
		}
		for _, child := range children {
			err := tx.Where("group_id = ? AND tenant_id = ?", groupID, tenantID).Delete(child).Error
			if err != nil {
				return fmt.Errorf("delete permission group children: %w", err)
			}
		}
		err := tx.Where("id = ? AND tenant_id = ?", groupID, tenantID).
			Delete(&types.PermissionGroup{}).Error
		if err != nil {
			return fmt.Errorf("delete permission group: %w", err)
		}
		return nil
	})
}

// ListMemberIDs 列出组内显式成员。全员组不写成员行，因此返回空集。
func (r *permissionGroupRepository) ListMemberIDs(
	ctx context.Context, tenantID uint64, groupID string,
) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&types.PermissionGroupMember{}).
		Where("group_id = ? AND tenant_id = ?", groupID, tenantID).
		Order("user_id ASC").
		Pluck("user_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list permission group members: %w", err)
	}
	return ids, nil
}

// ReplaceMembers 幂等覆盖显式成员：先清后设，空列表即清空。
func (r *permissionGroupRepository) ReplaceMembers(
	ctx context.Context, tenantID uint64, groupID string, userIDs []string,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureGroupOwnedByTenant(tx, tenantID, groupID); err != nil {
			return err
		}
		err := tx.Where("group_id = ? AND tenant_id = ?", groupID, tenantID).
			Delete(&types.PermissionGroupMember{}).Error
		if err != nil {
			return fmt.Errorf("clear permission group members: %w", err)
		}
		if len(userIDs) == 0 {
			return nil
		}
		rows := make([]types.PermissionGroupMember, 0, len(userIDs))
		for _, userID := range userIDs {
			rows = append(rows, types.PermissionGroupMember{
				GroupID: groupID, UserID: userID, TenantID: tenantID,
			})
		}
		return tx.Create(&rows).Error
	})
}

// ReplaceAgents 幂等覆盖组绑定的 agent。
func (r *permissionGroupRepository) ReplaceAgents(
	ctx context.Context, tenantID uint64, groupID string, agentIDs []string,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureGroupOwnedByTenant(tx, tenantID, groupID); err != nil {
			return err
		}
		err := tx.Where("group_id = ? AND tenant_id = ?", groupID, tenantID).
			Delete(&types.PermissionGroupAgent{}).Error
		if err != nil {
			return fmt.Errorf("clear permission group agents: %w", err)
		}
		if len(agentIDs) == 0 {
			return nil
		}
		rows := make([]types.PermissionGroupAgent, 0, len(agentIDs))
		for _, agentID := range agentIDs {
			rows = append(rows, types.PermissionGroupAgent{
				GroupID: groupID, AgentID: agentID, TenantID: tenantID,
			})
		}
		return tx.Create(&rows).Error
	})
}

// ReplaceKnowledgeBases 幂等覆盖组绑定的知识库。
func (r *permissionGroupRepository) ReplaceKnowledgeBases(
	ctx context.Context, tenantID uint64, groupID string, kbIDs []string,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureGroupOwnedByTenant(tx, tenantID, groupID); err != nil {
			return err
		}
		err := tx.Where("group_id = ? AND tenant_id = ?", groupID, tenantID).
			Delete(&types.PermissionGroupKnowledgeBase{}).Error
		if err != nil {
			return fmt.Errorf("clear permission group knowledge bases: %w", err)
		}
		if len(kbIDs) == 0 {
			return nil
		}
		rows := make([]types.PermissionGroupKnowledgeBase, 0, len(kbIDs))
		for _, kbID := range kbIDs {
			rows = append(rows, types.PermissionGroupKnowledgeBase{
				GroupID: groupID, KBID: kbID, TenantID: tenantID,
			})
		}
		return tx.Create(&rows).Error
	})
}

// ListUserGrants 列出某用户在本租户的个人例外。
func (r *permissionGroupRepository) ListUserGrants(
	ctx context.Context, tenantID uint64, userID string,
) ([]types.PermissionGrantRef, error) {
	var rows []types.PermissionUserGrant
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID).
		Order("resource_type ASC, resource_id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list permission user grants: %w", err)
	}
	grants := make([]types.PermissionGrantRef, 0, len(rows))
	for _, row := range rows {
		grants = append(grants, types.PermissionGrantRef{
			ResourceType: row.ResourceType,
			ResourceID:   row.ResourceID,
		})
	}
	return grants, nil
}

// ReplaceUserGrants 幂等覆盖某用户的个人例外。只有 allow，没有 deny。
func (r *permissionGroupRepository) ReplaceUserGrants(
	ctx context.Context, tenantID uint64, userID string, grants []types.PermissionGrantRef,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("tenant_id = ? AND user_id = ?", tenantID, userID).
			Delete(&types.PermissionUserGrant{}).Error
		if err != nil {
			return fmt.Errorf("clear permission user grants: %w", err)
		}
		if len(grants) == 0 {
			return nil
		}
		rows := make([]types.PermissionUserGrant, 0, len(grants))
		for _, grant := range grants {
			rows = append(rows, types.PermissionUserGrant{
				UserID:       userID,
				TenantID:     tenantID,
				ResourceType: grant.ResourceType,
				ResourceID:   grant.ResourceID,
			})
		}
		return tx.Create(&rows).Error
	})
}

// ensureGroupOwnedByTenant 在事务内确认组存在且属于当前租户。
// 组 ID 来自外部输入，不能只信 handler 的预检查。
func ensureGroupOwnedByTenant(tx *gorm.DB, tenantID uint64, groupID string) error {
	var count int64
	err := tx.Model(&types.PermissionGroup{}).
		Where("id = ? AND tenant_id = ?", groupID, tenantID).
		Count(&count).Error
	if err != nil {
		return fmt.Errorf("check permission group ownership: %w", err)
	}
	if count == 0 {
		return ErrPermissionGroupNotFound
	}
	return nil
}

// ListExistingUserIDs 返回 ids 中当前租户的有效成员用户 ID；一次 IN 查询。
// 以 tenant_members 的活动成员为准（users.tenant_id 只是用户主空间，
// 不能代表用户是否属于当前租户）。
func (r *permissionGroupRepository) ListExistingUserIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var existing []string
	err := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where("tenant_id = ? AND status = ? AND user_id IN ?",
			tenantID, types.TenantMemberStatusActive, ids).
		Pluck("user_id", &existing).Error
	if err != nil {
		return nil, fmt.Errorf("list existing tenant member ids: %w", err)
	}
	return existing, nil
}

// ListExistingAgentIDs 返回 ids 中属于当前租户的自定义 agent ID。
func (r *permissionGroupRepository) ListExistingAgentIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	return r.listExistingIDs(ctx, tenantID, &types.CustomAgent{}, ids)
}

// ListExistingKnowledgeBaseIDs 返回 ids 中属于当前租户的正式知识库 ID。
// 聊天记录临时库（is_temporary=true）不得作为组绑定或个人例外（F6）。
func (r *permissionGroupRepository) ListExistingKnowledgeBaseIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var existing []string
	err := r.db.WithContext(ctx).
		Model(&types.KnowledgeBase{}).
		Where("tenant_id = ? AND is_temporary = ? AND id IN ?", tenantID, false, ids).
		Pluck("id", &existing).Error
	if err != nil {
		return nil, fmt.Errorf("list existing permission resource ids: %w", err)
	}
	return existing, nil
}

// listExistingIDs 按 id + tenant_id 批量确认存在性。空输入不查库。
func (r *permissionGroupRepository) listExistingIDs(
	ctx context.Context, tenantID uint64, model any, ids []string,
) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var existing []string
	err := r.db.WithContext(ctx).
		Model(model).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Pluck("id", &existing).Error
	if err != nil {
		return nil, fmt.Errorf("list existing permission resource ids: %w", err)
	}
	return existing, nil
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// 管理端权限组服务的业务错误。handler 只按这些哨兵值映射 HTTP 状态码；
// 仓储层错误不会被原样透出给调用方。
var (
	// ErrAdminPermissionGroupNotFound 组不存在，或存在但不属于当前租户。
	// 两种情况对外都返回 404，避免泄露其他租户的组是否存在。
	ErrAdminPermissionGroupNotFound = errors.New("permission group not found")
	// ErrAdminPermissionGroupExists 同部门键或全员组已存在。
	ErrAdminPermissionGroupExists = errors.New("permission group already exists")
	// ErrAdminPermissionGroupInvalid 请求字段不合法（空名、类型混用、非法资源类型等）。
	ErrAdminPermissionGroupInvalid = errors.New("invalid permission group input")
	// ErrAdminAllMembersImmutable 全员组成员动态展开，禁止写显式成员或删除。
	ErrAdminAllMembersImmutable = errors.New("all-members permission group is immutable")
)

// PermissionGroupDetail 是管理端读写统一返回的组详情。
// 成员/agent/KB 是生效后的完整集合，前端据此覆盖渲染，不需要再做差集。
type PermissionGroupDetail struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	DepartmentKey    string    `json:"department_key"`
	IsAllMembers     bool      `json:"is_all_members"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	MemberIDs        []string  `json:"member_ids"`
	AgentIDs         []string  `json:"agent_ids"`
	KnowledgeBaseIDs []string  `json:"knowledge_base_ids"`
	MemberCount      int       `json:"member_count"`
}

// CreatePermissionGroupInput 是建组请求的服务层入参。
type CreatePermissionGroupInput struct {
	Name          string
	DepartmentKey string
	IsAllMembers  bool
}

// PermissionGroupAdminService 负责管理端权限组的 CRUD、批量覆盖与审计。
// 所有方法都要求调用方已确认系统管理员身份（路由守卫 + handler 二次校验）；
// 本层仍对每个外部 ID 做租户归属校验。
type PermissionGroupAdminService struct {
	repo  interfaces.PermissionGroupAdminRepository
	audit interfaces.AuditLogService
}

// NewPermissionGroupAdminService 创建管理端权限组服务。
func NewPermissionGroupAdminService(
	repo interfaces.PermissionGroupAdminRepository,
	audit interfaces.AuditLogService,
) *PermissionGroupAdminService {
	return &PermissionGroupAdminService{repo: repo, audit: audit}
}

// ListGroups 返回租户内全部组的详情。
func (s *PermissionGroupAdminService) ListGroups(
	ctx context.Context, tenantID uint64,
) ([]*PermissionGroupDetail, error) {
	groups, err := s.repo.ListGroups(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	details := make([]*PermissionGroupDetail, 0, len(groups))
	for _, group := range groups {
		detail, buildErr := s.buildDetail(ctx, tenantID, group)
		if buildErr != nil {
			return nil, buildErr
		}
		details = append(details, detail)
	}
	return details, nil
}

// GetGroup 返回单个组详情；跨租户 ID 一律按不存在处理。
func (s *PermissionGroupAdminService) GetGroup(
	ctx context.Context, tenantID uint64, groupID string,
) (*PermissionGroupDetail, error) {
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return nil, err
	}
	return s.buildDetail(ctx, tenantID, group)
}

// CreateGroup 新建部门组或全员组，返回生效后的组详情。
func (s *PermissionGroupAdminService) CreateGroup(
	ctx context.Context, tenantID uint64, input CreatePermissionGroupInput,
) (*PermissionGroupDetail, error) {
	name, err := validateGroupName(input.Name)
	if err != nil {
		return nil, err
	}
	departmentKey := strings.TrimSpace(input.DepartmentKey)
	if input.IsAllMembers && departmentKey != "" {
		return nil, ErrAdminPermissionGroupInvalid
	}
	if !input.IsAllMembers {
		if departmentKey == "" || utf8.RuneCountInString(departmentKey) > 500 {
			return nil, ErrAdminPermissionGroupInvalid
		}
	}
	var group *types.PermissionGroup
	if input.IsAllMembers {
		group, err = s.repo.CreateAllMembersGroup(ctx, tenantID, name)
	} else {
		group, err = s.repo.CreateDepartmentGroup(ctx, tenantID, name, departmentKey)
	}
	if err != nil {
		return nil, mapRepositoryGroupError(err)
	}
	detail, err := s.buildDetail(ctx, tenantID, group)
	if err != nil {
		return nil, err
	}
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupCreated, "permission_group",
		group.ID, map[string]any{
			"group_id":       group.ID,
			"name":           group.Name,
			"department_key": group.DepartmentKey,
			"is_all_members": group.IsAllMembers,
		})
	return detail, nil
}

// RenameGroup 只改组名；department_key 与 is_all_members 不可变。
func (s *PermissionGroupAdminService) RenameGroup(
	ctx context.Context, tenantID uint64, groupID, name string,
) (*PermissionGroupDetail, error) {
	cleanName, err := validateGroupName(name)
	if err != nil {
		return nil, err
	}
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return nil, err
	}
	oldName := group.Name
	if err := s.repo.RenameGroup(ctx, tenantID, group.ID, cleanName); err != nil {
		return nil, mapRepositoryGroupError(err)
	}
	// 重新读取以取到数据库刷新后的 updated_at。
	group, err = s.getOwnedGroup(ctx, tenantID, group.ID)
	if err != nil {
		return nil, err
	}
	detail, err := s.buildDetail(ctx, tenantID, group)
	if err != nil {
		return nil, err
	}
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupRenamed, "permission_group",
		group.ID, map[string]any{
			"group_id": group.ID,
			"old_name": oldName,
			"new_name": cleanName,
		})
	return detail, nil
}

// DeleteGroup 删除部门组。全员组不允许删除，避免租户失去兜底成员集合。
func (s *PermissionGroupAdminService) DeleteGroup(
	ctx context.Context, tenantID uint64, groupID string,
) error {
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return err
	}
	if group.IsAllMembers {
		return ErrAdminAllMembersImmutable
	}
	if err := s.repo.DeleteGroup(ctx, tenantID, group.ID); err != nil {
		return mapRepositoryGroupError(err)
	}
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupDeleted, "permission_group",
		group.ID, map[string]any{
			"group_id":       group.ID,
			"name":           group.Name,
			"department_key": group.DepartmentKey,
			"is_all_members": group.IsAllMembers,
		})
	return nil
}

// ReplaceMembers 幂等覆盖显式成员，返回生效后的组详情。
func (s *PermissionGroupAdminService) ReplaceMembers(
	ctx context.Context, tenantID uint64, groupID string, userIDs []string,
) (*PermissionGroupDetail, error) {
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return nil, err
	}
	if group.IsAllMembers {
		return nil, ErrAdminAllMembersImmutable
	}
	cleanIDs, err := normalizePermissionIDs(userIDs)
	if err != nil {
		return nil, err
	}
	oldIDs, err := s.repo.ListMemberIDs(ctx, tenantID, group.ID)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ReplaceMembers(ctx, tenantID, group.ID, cleanIDs); err != nil {
		return nil, mapRepositoryGroupError(err)
	}
	detail, err := s.buildDetail(ctx, tenantID, group)
	if err != nil {
		return nil, err
	}
	added, removed := diffIDList(oldIDs, cleanIDs)
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupMembersReplaced, "permission_group",
		group.ID, map[string]any{
			"group_id": group.ID,
			"added":    added,
			"removed":  removed,
			"total":    len(cleanIDs),
		})
	return detail, nil
}

// ReplaceAgents 幂等覆盖组绑定的 agent，返回生效后的组详情。
func (s *PermissionGroupAdminService) ReplaceAgents(
	ctx context.Context, tenantID uint64, groupID string, agentIDs []string,
) (*PermissionGroupDetail, error) {
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return nil, err
	}
	cleanIDs, err := normalizePermissionIDs(agentIDs)
	if err != nil {
		return nil, err
	}
	oldIDs, err := s.repo.ListAgentIDsByGroups(ctx, tenantID, []string{group.ID})
	if err != nil {
		return nil, err
	}
	if err := s.repo.ReplaceAgents(ctx, tenantID, group.ID, cleanIDs); err != nil {
		return nil, mapRepositoryGroupError(err)
	}
	detail, err := s.buildDetail(ctx, tenantID, group)
	if err != nil {
		return nil, err
	}
	added, removed := diffIDList(oldIDs, cleanIDs)
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupAgentsReplaced, "permission_group",
		group.ID, map[string]any{
			"group_id": group.ID,
			"added":    added,
			"removed":  removed,
			"total":    len(cleanIDs),
		})
	return detail, nil
}

// ReplaceKnowledgeBases 幂等覆盖组绑定的知识库，返回生效后的组详情。
func (s *PermissionGroupAdminService) ReplaceKnowledgeBases(
	ctx context.Context, tenantID uint64, groupID string, kbIDs []string,
) (*PermissionGroupDetail, error) {
	group, err := s.getOwnedGroup(ctx, tenantID, groupID)
	if err != nil {
		return nil, err
	}
	cleanIDs, err := normalizePermissionIDs(kbIDs)
	if err != nil {
		return nil, err
	}
	oldIDs, err := s.repo.ListKnowledgeBaseIDsByGroups(ctx, tenantID, []string{group.ID})
	if err != nil {
		return nil, err
	}
	if err := s.repo.ReplaceKnowledgeBases(ctx, tenantID, group.ID, cleanIDs); err != nil {
		return nil, mapRepositoryGroupError(err)
	}
	detail, err := s.buildDetail(ctx, tenantID, group)
	if err != nil {
		return nil, err
	}
	added, removed := diffIDList(oldIDs, cleanIDs)
	s.logAudit(ctx, tenantID, types.AuditActionPermissionGroupKBsReplaced, "permission_group",
		group.ID, map[string]any{
			"group_id": group.ID,
			"added":    added,
			"removed":  removed,
			"total":    len(cleanIDs),
		})
	return detail, nil
}

// GetUserGrants 返回某用户在当前租户的个人例外（只有 allow）。
func (s *PermissionGroupAdminService) GetUserGrants(
	ctx context.Context, tenantID uint64, userID string,
) ([]types.PermissionGrantRef, error) {
	cleanUserID, err := validateSingleID(userID)
	if err != nil {
		return nil, err
	}
	return s.repo.ListUserGrants(ctx, tenantID, cleanUserID)
}

// ReplaceUserGrants 幂等覆盖某用户的个人例外，返回生效后的集合。
func (s *PermissionGroupAdminService) ReplaceUserGrants(
	ctx context.Context, tenantID uint64, userID string, grants []types.PermissionGrantRef,
) ([]types.PermissionGrantRef, error) {
	cleanUserID, err := validateSingleID(userID)
	if err != nil {
		return nil, err
	}
	cleanGrants, err := normalizeGrants(grants)
	if err != nil {
		return nil, err
	}
	oldGrants, err := s.repo.ListUserGrants(ctx, tenantID, cleanUserID)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ReplaceUserGrants(ctx, tenantID, cleanUserID, cleanGrants); err != nil {
		return nil, err
	}
	added, removed := diffGrantList(oldGrants, cleanGrants)
	s.logAudit(ctx, tenantID, types.AuditActionPermissionUserGrantsReplaced, "user",
		cleanUserID, map[string]any{
			"user_id": cleanUserID,
			"added":   added,
			"removed": removed,
			"total":   len(cleanGrants),
		})
	return cleanGrants, nil
}

// getOwnedGroup 取组并校验租户归属；不匹配按不存在处理。
func (s *PermissionGroupAdminService) getOwnedGroup(
	ctx context.Context, tenantID uint64, groupID string,
) (*types.PermissionGroup, error) {
	cleanID, err := validateSingleID(groupID)
	if err != nil {
		return nil, ErrAdminPermissionGroupNotFound
	}
	group, err := s.repo.GetGroupByID(ctx, cleanID)
	if err != nil {
		if errors.Is(err, repository.ErrPermissionGroupNotFound) {
			return nil, ErrAdminPermissionGroupNotFound
		}
		return nil, err
	}
	if group == nil || group.TenantID != tenantID {
		return nil, ErrAdminPermissionGroupNotFound
	}
	return group, nil
}

// buildDetail 补齐成员/agent/KB 三个集合，按 ID 排序保证响应稳定。
func (s *PermissionGroupAdminService) buildDetail(
	ctx context.Context, tenantID uint64, group *types.PermissionGroup,
) (*PermissionGroupDetail, error) {
	memberIDs, err := s.repo.ListMemberIDs(ctx, tenantID, group.ID)
	if err != nil {
		return nil, err
	}
	agentIDs, err := s.repo.ListAgentIDsByGroups(ctx, tenantID, []string{group.ID})
	if err != nil {
		return nil, err
	}
	kbIDs, err := s.repo.ListKnowledgeBaseIDsByGroups(ctx, tenantID, []string{group.ID})
	if err != nil {
		return nil, err
	}
	sort.Strings(memberIDs)
	sort.Strings(agentIDs)
	sort.Strings(kbIDs)
	if memberIDs == nil {
		memberIDs = []string{}
	}
	if agentIDs == nil {
		agentIDs = []string{}
	}
	if kbIDs == nil {
		kbIDs = []string{}
	}
	return &PermissionGroupDetail{
		ID:               group.ID,
		Name:             group.Name,
		DepartmentKey:    group.DepartmentKey,
		IsAllMembers:     group.IsAllMembers,
		CreatedAt:        group.CreatedAt,
		UpdatedAt:        group.UpdatedAt,
		MemberIDs:        memberIDs,
		AgentIDs:         agentIDs,
		KnowledgeBaseIDs: kbIDs,
		MemberCount:      len(memberIDs),
	}, nil
}

// logAudit 写权限组变更审计。审计失败不影响业务结果（与现有审计调用一致）。
func (s *PermissionGroupAdminService) logAudit(
	ctx context.Context,
	tenantID uint64,
	action types.AuditAction,
	scopeType, scopeID string,
	details map[string]any,
) {
	if s.audit == nil {
		return
	}
	payload, err := json.Marshal(details)
	if err != nil {
		return
	}
	actorID, _ := types.UserIDFromContext(ctx)
	_ = s.audit.Log(ctx, &types.AuditLog{
		TenantID:    tenantID,
		ActorUserID: actorID,
		ActorRole:   "system_admin",
		Action:      action,
		ScopeType:   scopeType,
		ScopeID:     scopeID,
		TargetType:  scopeType,
		TargetID:    scopeID,
		Outcome:     types.AuditOutcomeSuccess,
		Details:     types.JSON(payload),
	})
}

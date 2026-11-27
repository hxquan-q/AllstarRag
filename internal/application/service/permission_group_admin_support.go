package service

// 权限组管理端的输入校验、集合归一化与错误映射。
// 单独成文件，避免主服务文件超过 500 行红线。

import (
	"context"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// 管理端 ID 长度上限：本项目主键是 36 位 UUID；与审计表
// scope_id / target_id 的 varchar(64) 对齐，避免授权成功但审计写不进去。
const adminPermissionIDMaxLen = 64

func validateGroupName(name string) (string, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || utf8.RuneCountInString(cleanName) > 255 {
		return "", ErrAdminPermissionGroupInvalid
	}
	return cleanName, nil
}

func validateSingleID(id string) (string, error) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" || len(cleanID) > adminPermissionIDMaxLen {
		return "", ErrAdminPermissionGroupInvalid
	}
	return cleanID, nil
}

// normalizePermissionIDs 去空白、去重并排序；空值或超长值直接拒绝。
func normalizePermissionIDs(ids []string) ([]string, error) {
	seen := make(map[string]struct{}, len(ids))
	cleanIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" || len(cleanID) > adminPermissionIDMaxLen {
			return nil, ErrAdminPermissionGroupInvalid
		}
		if _, ok := seen[cleanID]; ok {
			continue
		}
		seen[cleanID] = struct{}{}
		cleanIDs = append(cleanIDs, cleanID)
	}
	sort.Strings(cleanIDs)
	return cleanIDs, nil
}

// normalizeGrants 校验资源类型与非空 ID，去重后按类型+ID 排序。
func normalizeGrants(grants []types.PermissionGrantRef) ([]types.PermissionGrantRef, error) {
	seen := make(map[string]struct{}, len(grants))
	cleanGrants := make([]types.PermissionGrantRef, 0, len(grants))
	for _, grant := range grants {
		resourceType := strings.TrimSpace(grant.ResourceType)
		resourceID := strings.TrimSpace(grant.ResourceID)
		if !types.IsValidPermissionResourceType(resourceType) ||
			resourceID == "" || len(resourceID) > adminPermissionIDMaxLen {
			return nil, ErrAdminPermissionGroupInvalid
		}
		key := grantKey(resourceType, resourceID)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		cleanGrants = append(cleanGrants, types.PermissionGrantRef{
			ResourceType: resourceType,
			ResourceID:   resourceID,
		})
	}
	sort.Slice(cleanGrants, func(i, j int) bool {
		return grantKey(cleanGrants[i].ResourceType, cleanGrants[i].ResourceID) <
			grantKey(cleanGrants[j].ResourceType, cleanGrants[j].ResourceID)
	})
	return cleanGrants, nil
}

func grantKey(resourceType, resourceID string) string {
	return resourceType + ":" + resourceID
}

// diffIDList 返回 added（新集合独有）与 removed（旧集合独有），均排序。
func diffIDList(oldIDs, newIDs []string) ([]string, []string) {
	oldSet := make(map[string]struct{}, len(oldIDs))
	newSet := make(map[string]struct{}, len(newIDs))
	for _, id := range oldIDs {
		oldSet[id] = struct{}{}
	}
	for _, id := range newIDs {
		newSet[id] = struct{}{}
	}
	added := make([]string, 0)
	removed := make([]string, 0)
	for _, id := range newIDs {
		if _, ok := oldSet[id]; !ok {
			added = append(added, id)
		}
	}
	for _, id := range oldIDs {
		if _, ok := newSet[id]; !ok {
			removed = append(removed, id)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func diffGrantList(
	oldGrants, newGrants []types.PermissionGrantRef,
) ([]string, []string) {
	oldSet := make(map[string]struct{}, len(oldGrants))
	newSet := make(map[string]struct{}, len(newGrants))
	for _, grant := range oldGrants {
		oldSet[grantKey(grant.ResourceType, grant.ResourceID)] = struct{}{}
	}
	for _, grant := range newGrants {
		newSet[grantKey(grant.ResourceType, grant.ResourceID)] = struct{}{}
	}
	added := make([]string, 0)
	removed := make([]string, 0)
	for _, grant := range newGrants {
		key := grantKey(grant.ResourceType, grant.ResourceID)
		if _, ok := oldSet[key]; !ok {
			added = append(added, key)
		}
	}
	for _, grant := range oldGrants {
		key := grantKey(grant.ResourceType, grant.ResourceID)
		if _, ok := newSet[key]; !ok {
			removed = append(removed, key)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// addedGrantRefs 返回新集合中相对旧集合新增的例外项（保持新集合顺序）。
// 只用于存在性校验：移除或保留历史残留项都不需要再查资源。
func addedGrantRefs(
	oldGrants, newGrants []types.PermissionGrantRef,
) []types.PermissionGrantRef {
	oldSet := make(map[string]struct{}, len(oldGrants))
	for _, grant := range oldGrants {
		oldSet[grantKey(grant.ResourceType, grant.ResourceID)] = struct{}{}
	}
	added := make([]types.PermissionGrantRef, 0, len(newGrants))
	for _, grant := range newGrants {
		if _, ok := oldSet[grantKey(grant.ResourceType, grant.ResourceID)]; ok {
			continue
		}
		added = append(added, grant)
	}
	return added
}

// ensureUsersExist 校验用户 ID 都属于当前租户；一次 IN 查询。
// 不存在或跨租户的 ID 按请求不合法返回 400，避免响应声称已授权却不生效。
func (s *PermissionGroupAdminService) ensureUsersExist(
	ctx context.Context, tenantID uint64, userIDs []string,
) error {
	if len(userIDs) == 0 {
		return nil
	}
	existing, err := s.repo.ListExistingUserIDs(ctx, tenantID, userIDs)
	if err != nil {
		return err
	}
	if len(existing) != len(userIDs) {
		return ErrAdminPermissionGroupInvalid
	}
	return nil
}

// ensureAgentsExist 校验自定义 agent ID 属于当前租户。内置 agent 不在库中，
// 但按 ACL 口径恒可见，因此跳过存在性查询直接视为合法。
func (s *PermissionGroupAdminService) ensureAgentsExist(
	ctx context.Context, tenantID uint64, agentIDs []string,
) error {
	customIDs := make([]string, 0, len(agentIDs))
	for _, agentID := range agentIDs {
		if !types.IsBuiltinAgentID(agentID) {
			customIDs = append(customIDs, agentID)
		}
	}
	if len(customIDs) == 0 {
		return nil
	}
	existing, err := s.repo.ListExistingAgentIDs(ctx, tenantID, customIDs)
	if err != nil {
		return err
	}
	if len(existing) != len(customIDs) {
		return ErrAdminPermissionGroupInvalid
	}
	return nil
}

// ensureKnowledgeBasesExist 校验知识库 ID 属于当前租户；一次 IN 查询。
func (s *PermissionGroupAdminService) ensureKnowledgeBasesExist(
	ctx context.Context, tenantID uint64, kbIDs []string,
) error {
	if len(kbIDs) == 0 {
		return nil
	}
	existing, err := s.repo.ListExistingKnowledgeBaseIDs(ctx, tenantID, kbIDs)
	if err != nil {
		return err
	}
	if len(existing) != len(kbIDs) {
		return ErrAdminPermissionGroupInvalid
	}
	return nil
}

// ensureGrantResourcesExist 按资源类型分别做一次存在性查询。
func (s *PermissionGroupAdminService) ensureGrantResourcesExist(
	ctx context.Context, tenantID uint64, grants []types.PermissionGrantRef,
) error {
	kbIDs := make([]string, 0, len(grants))
	agentIDs := make([]string, 0, len(grants))
	for _, grant := range grants {
		switch grant.ResourceType {
		case types.PermissionResourceKB:
			kbIDs = append(kbIDs, grant.ResourceID)
		case types.PermissionResourceAgent:
			agentIDs = append(agentIDs, grant.ResourceID)
		}
	}
	if err := s.ensureKnowledgeBasesExist(ctx, tenantID, kbIDs); err != nil {
		return err
	}
	return s.ensureAgentsExist(ctx, tenantID, agentIDs)
}

// mapRepositoryGroupError 把仓储哨兵错误翻译为服务层错误。
func mapRepositoryGroupError(err error) error {
	switch {
	case errors.Is(err, repository.ErrPermissionGroupNotFound):
		return ErrAdminPermissionGroupNotFound
	case errors.Is(err, repository.ErrPermissionGroupAlreadyExists):
		return ErrAdminPermissionGroupExists
	case errors.Is(err, repository.ErrDepartmentKeyRequired):
		return ErrAdminPermissionGroupInvalid
	default:
		return err
	}
}

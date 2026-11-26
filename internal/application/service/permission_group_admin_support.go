package service

// 权限组管理端的输入校验、集合归一化与错误映射。
// 单独成文件，避免主服务文件超过 500 行红线。

import (
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// 管理端列表项的 ID 长度上限：本项目的组/用户/agent/KB 主键都是 36 位 UUID，
// 放宽到 128 仍能拦住明显异常的超长输入。
const adminPermissionIDMaxLen = 128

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

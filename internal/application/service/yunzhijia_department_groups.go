package service

// 云之家部门 → 权限组同步（T10）。
//
// 用户 2026-12-08 定稿口径 A：部门组以同步完全覆盖，个人例外保留。
//   - 在职：确保同名部门组存在后，把用户从其它非全员组移除，最后加入
//     目标部门组；手工加入的部门组会被下一轮移除，手工移除的会被加回。
//   - 空部门：不建组，只从现有非全员组移除，异常由 buildPlan 记录。
//   - 全员组动态展开，绝不写 permission_group_members 行。
//   - permission_user_grants 是用户级个人例外，本文件不读不写。
//
// 组写入与单租户外壳开关无关（D41：默认空间 ACL 恒生效）；外壳只决定
// 员工的目标租户映射。未注入权限组仓储时整体跳过，保持旧同步行为。

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// departmentGroupNameMaxRunes 对齐 permission_groups.name varchar(255)。
// department_key 列宽 500，完整路径仍原样保存为键。
const departmentGroupNameMaxRunes = 255

// WithPermissionGroups 注入权限组仓储。未注入时同步不写任何组数据。
func (l *YunzhijiaLifecycle) WithPermissionGroups(
	repo interfaces.PermissionGroupRepository,
) *YunzhijiaLifecycle {
	l.permissionGroups = repo
	return l
}

// departmentGroupDisplayName 从部门路径派生自动建组用的显示名。
//
// 用户裁决 OQ1(b)：完整 trim 路径在 rune 长度 ≤255 时原样保留（信息不丢，
// 同名末段可凭完整路径区分）；超过 255 时才按 `\` 或 `/` 取最后一段，
// 末段为空（或无分隔符）则用整串，再按 rune 截断到 permission_groups.name
// 的 255 上限。部门键始终由调用方传完整 trim 后的路径，不受这里影响。
func departmentGroupDisplayName(department string) string {
	trimmed := strings.TrimSpace(department)
	name := trimmed
	if utf8.RuneCountInString(name) > departmentGroupNameMaxRunes {
		if index := strings.LastIndexAny(trimmed, `\/`); index >= 0 {
			if segment := strings.TrimSpace(trimmed[index+1:]); segment != "" {
				name = segment
			}
		}
	}
	if utf8.RuneCountInString(name) <= departmentGroupNameMaxRunes {
		return name
	}
	runes := []rune(name)
	return string(runes[:departmentGroupNameMaxRunes])
}

// syncDepartmentGroups 把用户在本租户的部门组成员关系收敛到 department。
// 必须先建组再读现有组：建组失败时不继续写；读现有组失败时不继续写
// （fail-closed，避免残留手工成员）。任何仓储错误都向上返回。
func (l *YunzhijiaLifecycle) syncDepartmentGroups(
	ctx context.Context, tenantID uint64, userID, department string,
) error {
	if l.permissionGroups == nil {
		return nil
	}
	trimmed := strings.TrimSpace(department)
	var target *types.PermissionGroup
	if trimmed != "" {
		group, err := l.permissionGroups.EnsureDepartmentGroup(
			ctx, tenantID, trimmed, departmentGroupDisplayName(trimmed),
		)
		if err != nil {
			return err
		}
		target = group
	}
	groups, err := l.permissionGroups.ListGroupsByMember(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if group.IsAllMembers {
			continue
		}
		if target != nil && group.ID == target.ID {
			continue
		}
		if err := l.permissionGroups.RemoveMember(ctx, tenantID, group.ID, userID); err != nil {
			return err
		}
	}
	if target == nil {
		return nil
	}
	return l.permissionGroups.AddMember(ctx, tenantID, target.ID, userID)
}

// removeAllDepartmentGroups 从本租户所有非全员组移除用户。离职收权沿与
// 移除空间成员相同的方向执行；全员组动态展开，不写显式成员行。
func (l *YunzhijiaLifecycle) removeAllDepartmentGroups(
	ctx context.Context, tenantID uint64, userID string,
) error {
	if l.permissionGroups == nil {
		return nil
	}
	groups, err := l.permissionGroups.ListGroupsByMember(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if group.IsAllMembers {
			continue
		}
		if err := l.permissionGroups.RemoveMember(ctx, tenantID, group.ID, userID); err != nil {
			return err
		}
	}
	return nil
}

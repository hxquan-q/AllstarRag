package handler

// 单租户外壳的邀请注册落点（T08）。
//
// enabled 时邀请租户 == 默认空间 → 保留邀请角色；否则强制加入默认空间
// 并降为 viewer（用户 2026-11-30 裁决，避免旧空间的 owner/admin 角色
// 被带进默认空间）。邀请的簿记（accepted_count / 关闭 pending 邀请）
// 只在沿用原 AcceptByToken 路径时发生；强制改投默认空间时不写旧租户的
// 成员关系，旧邀请链接随 P4 删除旧空间一并作废。

import (
	"github.com/Tencent/WeKnora/internal/types"
)

// singleTenantInviteTarget 计算邀请注册实际落地的空间/角色。
// forcedDefault 表示邀请指向非默认空间、被强制改投默认空间。
func (h *AuthHandler) singleTenantInviteTarget(
	inv *types.TenantInvitation,
) (tenantID uint64, role types.TenantRole, forcedDefault bool) {
	if inv == nil || !h.tenantShellEnabled() {
		if inv == nil {
			return 0, "", false
		}
		return inv.TenantID, inv.Role, false
	}
	defaultTenantID := h.singleTenant.DefaultTenantID()
	if inv.TenantID == defaultTenantID {
		return inv.TenantID, inv.Role, false
	}
	// 只认 viewer；配置被绕过校验时按最小权限兜底（D52）。
	role = types.TenantRoleViewer
	if r := types.TenantRole(h.singleTenant.DefaultRole()); r == types.TenantRoleViewer {
		role = r
	}
	return defaultTenantID, role, true
}

package handler

// P2 CP3 R2（A11/A5）：单租户收件箱与 pending 角标的范围收窄。
//
// 外壳开启时 /me/invitations 与 pending-count 只覆盖默认空间，避免
// 「列表为空但角标 N」的幽灵待办；enabled=false 恢复全量。开关只经注入
// 的 interfaces.SingleTenantService 读取（T07-5：handler 不直接读 config）。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// singleTenantEnabled 返回外壳是否开启（只读注入服务，不直接读配置）。
func (h *TenantInvitationHandler) singleTenantEnabled() bool {
	return h.singleTenant != nil && h.singleTenant.IsEnabled()
}

// scopedInvitationRows 在单租户开启时只保留默认空间邀请；关闭时原样返回。
func (h *TenantInvitationHandler) scopedInvitationRows(
	rows []*types.TenantInvitation,
) []*types.TenantInvitation {
	if !h.singleTenantEnabled() {
		return rows
	}
	defaultTenantID := h.singleTenant.DefaultTenantID()
	scoped := make([]*types.TenantInvitation, 0, len(rows))
	for _, inv := range rows {
		if inv != nil && inv.TenantID == defaultTenantID {
			scoped = append(scoped, inv)
		}
	}
	return scoped
}

// pendingInvitationCount 返回 pending 邀请数。单租户开启时与列表同口径：
// 只统计默认空间，避免角标与收件箱不一致（A5）。
func (h *TenantInvitationHandler) pendingInvitationCount(
	ctx context.Context,
	caller string,
) (int64, error) {
	if !h.singleTenantEnabled() {
		return h.invitationService.CountPendingByInvitee(ctx, caller)
	}
	rows, err := h.invitationService.ListByInvitee(ctx, caller, false)
	if err != nil {
		return 0, err
	}
	return int64(len(h.scopedInvitationRows(rows))), nil
}

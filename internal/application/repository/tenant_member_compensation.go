package repository

// P2 R8b（D1）：邀请接受补偿用的成员行状态回写。
//
// 只在「成员已写入、邀请状态更新失败」的补偿路径使用，避免为一条恢复
// 操作扩大 TenantMemberRepository 主接口（PITFALLS D-7：主接口一变，所有
// 逐方法测试替身都要跟着改）。接受路径的其余读写仍走主接口。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// RestoreInvitationMembership 把成员行恢复为接受邀请前的快照：角色、状态、
// joined_at 与 invited_by 一律回写，其余列不动。行已不存在时 Updates 影响
// 0 行也不报错，符合补偿「尽力而为」的语义。
func (r *tenantMemberRepository) RestoreInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
) error {
	return r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where("user_id = ? AND tenant_id = ?", previous.UserID, previous.TenantID).
		Updates(map[string]any{
			"role":       previous.Role,
			"status":     previous.Status,
			"joined_at":  previous.JoinedAt,
			"invited_by": previous.InvitedBy,
		}).Error
}

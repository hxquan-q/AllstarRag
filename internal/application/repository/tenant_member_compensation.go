package repository

// P2 R8b（D1）/ R8c（E1）：邀请接受补偿用的成员行状态回写。
//
// 只在「成员已写入、邀请状态更新失败」的补偿路径使用，避免为一条恢复
// 操作扩大 TenantMemberRepository 主接口（PITFALLS D-7：主接口一变，所有
// 逐方法测试替身都要跟着改）。接受路径的其余读写仍走主接口。
//
// R8c 补充三种能力（均为窄接口，不扩主接口）：
//   - PurgeInvitationMembership：物理清理本次新建行。SQLite 的成员唯一索引
//     是普通索引（migrations/sqlite/000000_init.up.sql:357），软删行仍占键，
//     重试会永久撞键；
//   - ReviveInvitationMembership：复活接受前的软删行，保留旧行 ID；
//   - RestoreInvitationMembership：按快照回写，包括 deleted_at，供「复活后
//     邀请状态更新失败」时退回软删状态。

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// RestoreInvitationMembership 把成员行恢复为接受邀请前的快照：角色、状态、
// joined_at、invited_by 与 deleted_at 一律回写，其余列不动。行已不存在时
// Updates 影响 0 行也不报错，符合补偿「尽力而为」的语义。
//
// 用 Unscoped 才能写回已软删的行；按行 ID 定位（快照缺失 ID 时才退回
// (user_id, tenant_id)），避免 PG partial 唯一索引下误改同 pair 的另一条
// 旧软删行、把它解除删除后造成第二条存活行。
func (r *tenantMemberRepository) RestoreInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
) error {
	query := r.db.WithContext(ctx).Unscoped().Model(&types.TenantMember{})
	if previous.ID != 0 {
		query = query.Where("id = ?", previous.ID)
	} else {
		query = query.Where("user_id = ? AND tenant_id = ?", previous.UserID, previous.TenantID)
	}
	var deletedAt any
	if previous.DeletedAt.Valid {
		deletedAt = previous.DeletedAt.Time
	}
	return query.Updates(map[string]any{
		"role":       previous.Role,
		"status":     previous.Status,
		"joined_at":  previous.JoinedAt,
		"invited_by": previous.InvitedBy,
		"deleted_at": deletedAt,
	}).Error
}

// PurgeInvitationMembership 物理删除 (userID, tenantID) 的成员行，用于
// 「本次新建成员行、mark 失败」的补偿。调用方只在接受前快照为 nil（该 pair
// 没有任何行，含软删行）时使用，所以只会清理本次写入的行。
func (r *tenantMemberRepository) PurgeInvitationMembership(
	ctx context.Context,
	userID string,
	tenantID uint64,
) error {
	return r.db.WithContext(ctx).Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Delete(&types.TenantMember{}).Error
}

// ReviveInvitationMembership 复活接受前的软删行：清空 deleted_at，写入本次
// 邀请的 active 状态/角色/joined_at/invited_by。按快照行 ID 定位，只动目标
// 行；行已不是软删状态时返回 gorm.ErrRecordNotFound，由调用方按错误处理。
func (r *tenantMemberRepository) ReviveInvitationMembership(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	now := time.Now()
	res := r.db.WithContext(ctx).Unscoped().
		Model(&types.TenantMember{}).
		Where("id = ? AND deleted_at IS NOT NULL", previous.ID).
		Updates(map[string]any{
			"deleted_at": nil,
			"status":     types.TenantMemberStatusActive,
			"role":       role,
			"joined_at":  now,
			"invited_by": invitedBy,
			"updated_at": now,
		})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var member types.TenantMember
	if err := r.db.WithContext(ctx).
		Where("user_id = ? AND tenant_id = ?", previous.UserID, previous.TenantID).
		First(&member).Error; err != nil {
		return nil, err
	}
	return &member, nil
}

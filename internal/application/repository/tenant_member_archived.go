package repository

// P2 CP3（A4/A11）：默认空间成员行的「任意状态」读取与邀请激活。
//
// 普通 Get 走 GORM 默认 scope，看不到被软删的行；登录自动加入如果只看
// Get，已移除的账号会被重新建一条 active 行（A4）。接受邀请如果只看
// active 行，invited 行不会被激活（A11）。这两个方法补足仓储能力，不改变
// 既有 Get 的语义。

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// GetIncludingDeleted 返回 (userID, tenantID) 的成员行，包括已软删的行。
// 不存在时返回 (nil, nil)。
//
// 该 pair 可能同时存在旧软删行与新 active 行（PostgreSQL 的成员唯一索引
// 是 partial，只约束 deleted_at IS NULL）。此时必须优先返回存活行，否则
// 登录会把「移出后重新加入」的账号误判成受限会话（A4）。
func (r *tenantMemberRepository) GetIncludingDeleted(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	var member types.TenantMember
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		First(&member).Error
	if err == nil {
		return &member, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	err = r.db.WithContext(ctx).
		Unscoped().
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		First(&member).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &member, nil
}

// ActivateInvited 把 invited 行激活为 active，角色取本次邀请角色。
// 只更新 status=invited 的行；行不存在或已不是 invited 时返回
// gorm.ErrRecordNotFound，由调用方映射为既有成员语义。
func (r *tenantMemberRepository) ActivateInvited(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	now := time.Now()
	res := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where("user_id = ? AND tenant_id = ? AND status = ?",
			userID, tenantID, types.TenantMemberStatusInvited).
		Updates(map[string]any{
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
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		First(&member).Error; err != nil {
		return nil, err
	}
	return &member, nil
}

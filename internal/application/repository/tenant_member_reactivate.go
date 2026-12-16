package repository

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// ReactivateSuspended 保留旧签名：条件 UPDATE 与结果判断在
// ReactivateSuspendedWithResult；0 行仍映射为 gorm.ErrRecordNotFound。
func (r *tenantMemberRepository) ReactivateSuspended(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (*types.TenantMember, error) {
	result, err := r.ReactivateSuspendedWithResult(ctx, 0, userID, tenantID, role, invitedBy)
	if err != nil {
		return nil, err
	}
	if !result.Changed {
		return nil, gorm.ErrRecordNotFound
	}
	return result.Readback, nil
}

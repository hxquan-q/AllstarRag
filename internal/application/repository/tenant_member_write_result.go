package repository

// P2 fix_round 11（A1）：按操作分别条件 UPDATE，返回「本请求是否真的写了库」。
//
// 邀请接受的补偿只允许撤销本请求确认发生的写入。旧路径用「调用成功 = 已写入」
// 推断，遇到「角色已经等于目标」「并发已激活/复活」时会误判并把别人的写入
// 回退掉。这里让每条写入语句在 WHERE 里表达自己的操作条件，用 RowsAffected
// 得到 Changed；0 行即并发已达成/被改动，调用方不得补偿。
//
// 条件表（设计 v4 §2.2）：
//   - 改角色：id + 写前角色 + role<>新角色 + status=active + deleted_at IS NULL；
//   - 激活 invited：id + status=invited + deleted_at IS NULL（角色不变，不能加 role<>）；
//   - 恢复 suspended：id + status=suspended + deleted_at IS NULL；
//   - 复活软删：id + deleted_at IS NOT NULL。
//
// updated_at 继续用应用侧 time.Now() 写入，不承担版本职责（ABA 为已知残余）。

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// UpdateRoleWithResult 只在行仍是 expectedRole、目标角色不同、且行为 active
// 未软删时改角色。返回 Changed 表示本次是否真的写了库。
func (r *tenantMemberRepository) UpdateRoleWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (types.MembershipWriteResult, error) {
	result := types.MembershipWriteResult{}
	if expectedRole == newRole {
		return result, nil
	}
	query := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where(
			"user_id = ? AND tenant_id = ? AND role = ? AND role <> ? AND status = ? AND deleted_at IS NULL",
			userID, tenantID, expectedRole, newRole, types.TenantMemberStatusActive,
		)
	if memberID != 0 {
		query = query.Where("id = ?", memberID)
	}
	res := query.Updates(map[string]any{
		"role":       newRole,
		"updated_at": time.Now(),
	})
	if res.Error != nil {
		return result, res.Error
	}
	result.Changed = res.RowsAffected > 0
	return result, nil
}

// UpdateRoleByExpectedRole 按写前角色 + 目标不同 + 未软删做条件更新，但
// 不限制 status：通用改角色入口必须能改 suspended/invited 行（旧语义，
// R1）。返回 Changed=false 表示 0 行（并发改角色/已删除），由服务层映射为
// ErrMembershipChanged，不再静默成功。
func (r *tenantMemberRepository) UpdateRoleByExpectedRole(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	expectedRole, newRole types.TenantRole,
) (bool, error) {
	if expectedRole == newRole {
		return false, nil
	}
	query := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where(
			"user_id = ? AND tenant_id = ? AND role = ? AND deleted_at IS NULL",
			userID, tenantID, expectedRole,
		)
	if memberID != 0 {
		query = query.Where("id = ?", memberID)
	}
	res := query.Updates(map[string]any{
		"role":       newRole,
		"updated_at": time.Now(),
	})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ActivateInvitedWithResult 把 invited 行激活为 active；0 行表示已被并发激活/
// 移除，Changed=false。Before 是写入时刻被替换的原行（H4）：补偿必须用它，
// 不能用接受流程更早读取的快照，否则会冲掉激活前管理员的独立角色编辑。
// 回读失败时仍返回 Changed=true、Before 与本请求写入的终态，让调用方按写后
// 镜像补偿。
func (r *tenantMemberRepository) ActivateInvitedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	query := r.db.WithContext(ctx).
		Where(
			"user_id = ? AND tenant_id = ? AND status = ? AND deleted_at IS NULL",
			userID, tenantID, types.TenantMemberStatusInvited,
		)
	if memberID != 0 {
		query = query.Where("id = ?", memberID)
	}
	var before types.TenantMember
	if err := query.First(&before).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return types.MembershipWriteResult{}, nil
		}
		return types.MembershipWriteResult{}, err
	}
	now := time.Now()
	// 写入条件再带上写前角色：SELECT 与 UPDATE 之间角色被并发改动的行不再
	// 匹配，Changed=false 交给调用方按并发已达成处理；Before 因此始终表示
	// 本次 UPDATE 真正替换掉的那一行。
	res := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where(
			"id = ? AND status = ? AND role = ? AND deleted_at IS NULL",
			before.ID, types.TenantMemberStatusInvited, before.Role,
		).
		Updates(map[string]any{
			"status":     types.TenantMemberStatusActive,
			"role":       role,
			"joined_at":  now,
			"invited_by": invitedBy,
			"updated_at": now,
		})
	if res.Error != nil {
		return types.MembershipWriteResult{}, res.Error
	}
	if res.RowsAffected == 0 {
		return types.MembershipWriteResult{}, nil
	}
	beforeCopy := before
	result := types.MembershipWriteResult{
		Changed: true,
		Before:  &beforeCopy,
		After:   intendedActiveMembership(before.ID, userID, tenantID, role, invitedBy, now),
	}
	member, err := r.readMembershipAfterWrite(ctx, userID, tenantID)
	if err != nil {
		return result, err
	}
	result.Readback = member
	return result, nil
}

// ReactivateSuspendedWithResult 把 suspended 行恢复为 active；0 行表示并发已
// 恢复/移除，Changed=false。Before 是写入时刻的被替换原行（R3）：补偿必须
// 用它，而不是接受流程更早读取的快照。
func (r *tenantMemberRepository) ReactivateSuspendedWithResult(
	ctx context.Context,
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	query := r.db.WithContext(ctx).
		Where(
			"user_id = ? AND tenant_id = ? AND status = ? AND deleted_at IS NULL",
			userID, tenantID, types.TenantMemberStatusSuspended,
		)
	if memberID != 0 {
		query = query.Where("id = ?", memberID)
	}
	var before types.TenantMember
	if err := query.First(&before).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return types.MembershipWriteResult{}, nil
		}
		return types.MembershipWriteResult{}, err
	}
	now := time.Now()
	// 写入条件再带上写前角色：SELECT 与 UPDATE 之间角色被并发改动的行不再
	// 匹配，Changed=false 交给调用方按并发已达成处理。
	res := r.db.WithContext(ctx).
		Model(&types.TenantMember{}).
		Where("id = ? AND status = ? AND role = ? AND deleted_at IS NULL",
			before.ID, types.TenantMemberStatusSuspended, before.Role).
		Updates(map[string]any{
			"status":     types.TenantMemberStatusActive,
			"role":       role,
			"joined_at":  now,
			"invited_by": invitedBy,
			"updated_at": now,
		})
	if res.Error != nil {
		return types.MembershipWriteResult{}, res.Error
	}
	if res.RowsAffected == 0 {
		return types.MembershipWriteResult{}, nil
	}
	beforeCopy := before
	result := types.MembershipWriteResult{
		Changed: true,
		Before:  &beforeCopy,
		After:   intendedActiveMembership(before.ID, userID, tenantID, role, invitedBy, now),
	}
	member, err := r.readMembershipAfterWrite(ctx, userID, tenantID)
	if err != nil {
		return result, err
	}
	result.Readback = member
	return result, nil
}

// ReviveInvitationMembershipWithResult 复活接受前的软删行；0 行表示已被并发
// 复活，Changed=false。回读失败时仍返回 Changed=true 与写入终态。
func (r *tenantMemberRepository) ReviveInvitationMembershipWithResult(
	ctx context.Context,
	previous *types.TenantMember,
	role types.TenantRole,
	invitedBy *string,
) (types.MembershipWriteResult, error) {
	result := types.MembershipWriteResult{Before: previous}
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
		return result, res.Error
	}
	if res.RowsAffected == 0 {
		return result, nil
	}
	result.Changed = true
	written := intendedActiveMembership(
		previous.ID, previous.UserID, previous.TenantID, role, invitedBy, now)
	result.After = written
	member, err := r.readMembershipAfterWrite(ctx, previous.UserID, previous.TenantID)
	if err != nil {
		return result, err
	}
	result.Readback = member
	return result, nil
}

// readMembershipAfterWrite 回读存活成员行；失败时调用方用写入终态兜底。
func (r *tenantMemberRepository) readMembershipAfterWrite(
	ctx context.Context,
	userID string,
	tenantID uint64,
) (*types.TenantMember, error) {
	var member types.TenantMember
	if err := r.db.WithContext(ctx).
		Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		First(&member).Error; err != nil {
		return nil, err
	}
	return &member, nil
}

// intendedActiveMembership 构造本请求写入后的终态镜像，供回读失败时补偿使用。
func intendedActiveMembership(
	memberID uint64,
	userID string,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
	joinedAt time.Time,
) *types.TenantMember {
	return &types.TenantMember{
		ID:        memberID,
		UserID:    userID,
		TenantID:  tenantID,
		Role:      role,
		Status:    types.TenantMemberStatusActive,
		InvitedBy: invitedBy,
		JoinedAt:  joinedAt,
	}
}

// 编译期确认真实仓储实现结果化写入的窄接口。
var (
	_ interface {
		UpdateRoleWithResult(
			context.Context, uint64, string, uint64, types.TenantRole, types.TenantRole,
		) (types.MembershipWriteResult, error)
	} = (*tenantMemberRepository)(nil)
	_ interface {
		ReviveInvitationMembershipWithResult(
			context.Context, *types.TenantMember, types.TenantRole, *string,
		) (types.MembershipWriteResult, error)
	} = (*tenantMemberRepository)(nil)
)

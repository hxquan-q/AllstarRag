package service

// P2 fix_round 11（RED3 H3 / medium）：条件改角色影响 0 行时的重读确认。
// 独立成文件，避免把 tenant_member_write_result.go 推过 500 行约束。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// confirmRoleUpgradeApplied 在条件改角色影响 0 行时重读确认：只有当前行仍是
// active 且角色不低于目标，才视为并发写入已达成；其它情况返回
// ErrMembershipChanged，由调用方保持邀请 pending（H3 / medium）。
func (s *tenantMemberService) confirmRoleUpgradeApplied(
	ctx context.Context,
	userID string,
	tenantID uint64,
	newRole types.TenantRole,
	result types.MembershipWriteResult,
) (types.MembershipWriteResult, error) {
	current, err := s.repo.Get(ctx, userID, tenantID)
	if err != nil {
		return result, err
	}
	if current == nil {
		// 并发移除（软删）后默认作用域读不到行：按冲突处理，让邀请保持
		// pending 并由客户端刷新重试，不把裸 not-found 漏成 500（RED4-3b）。
		return result, ErrMembershipChanged
	}
	if current.Status != types.TenantMemberStatusActive ||
		current.Role.Level() < newRole.Level() {
		return result, ErrMembershipChanged
	}
	return result, nil
}

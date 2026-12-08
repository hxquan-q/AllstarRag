package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// archivedMembershipRepository 是仓储的窄可选接口：读取含软删行的成员行。
// 不扩展 interfaces.TenantMemberRepository，避免影响既有替身实现。
type archivedMembershipRepository interface {
	GetIncludingDeleted(ctx context.Context, userID string, tenantID uint64) (*types.TenantMember, error)
}

// getMembershipIncludingDeleted 满足 archivedMembershipServiceReader：邀请
// 接受补偿与 R7-5 的自助恢复判定都需要看到软删行。仓储不支持时回落到
// 普通读取（保持既有行为，不伪造行）。
func (s *tenantMemberService) getMembershipIncludingDeleted(
	ctx context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	if reader, ok := s.repo.(archivedMembershipRepository); ok {
		return reader.GetIncludingDeleted(ctx, userID, tenantID)
	}
	return s.repo.Get(ctx, userID, tenantID)
}

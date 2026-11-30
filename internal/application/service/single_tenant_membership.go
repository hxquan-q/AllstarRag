package service

// 单租户外壳：登录自动加入默认空间（T08）。
//
// 与 AddMember 的区别只有一处：这里故意**不执行** T04 一号一空间守卫。
// 用户 2026-11-30 裁决：enabled 时登录发现用户不在默认空间就自动加入
// viewer，且不删除其旧空间成员关系；旧空间与旧成员关系由 P4 迁移删除
// 统一处理（D15/D23）。除此之外（按用户加锁、幂等、审计、home 回填）
// 与 addMemberLocked 保持一致。

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// JoinDefaultSpace 在默认空间补一条 active 成员关系。已有任意状态的行
// 直接返回，不复活 suspended 行（避免登录绕过管理员的移除操作）。
func (s *tenantMemberService) JoinDefaultSpace(
	ctx context.Context,
	userID string,
	tenantID uint64,
	role types.TenantRole,
) (*types.TenantMember, error) {
	if strings.TrimSpace(userID) == "" || tenantID == 0 {
		return nil, errors.New("user id and workspace id are required")
	}
	if !role.IsValid() {
		return nil, ErrInvalidTenantRole
	}
	release, err := s.lockUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer release()

	// 含软删行：被管理员移除的账号不能因登录重新获得默认空间访问权
	// （A4）。已有任意状态（active/suspended/invited/deleted）的行一律
	// 原样返回，由登录侧决定是否签发默认空间身份。
	existing, err := s.getMembershipIncludingDeleted(ctx, userID, tenantID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	member := &types.TenantMember{
		UserID:   userID,
		TenantID: tenantID,
		Role:     role,
		Status:   types.TenantMemberStatusActive,
		JoinedAt: time.Now(),
	}
	if err := s.repo.Create(ctx, member); err != nil {
		if isDuplicateMembership(err) {
			return s.repo.Get(ctx, userID, tenantID)
		}
		return nil, err
	}
	s.emitAudit(ctx, &types.AuditLog{
		TenantID:     tenantID,
		ActorUserID:  auditActor(ctx),
		ActorRole:    auditActorRole(ctx),
		Action:       types.AuditActionMemberAdded,
		TargetType:   "tenant_member",
		TargetUserID: userID,
		Outcome:      types.AuditOutcomeSuccess,
	})
	s.adoptHomeTenantIfEmpty(ctx, userID, tenantID)
	return member, nil
}

package service

// 单租户外壳：登录自动加入默认空间（T08）。
//
// 与 AddMember 的主要区别：
//   - 故意**不执行** T04 一号一空间守卫（用户 2026-11-30 裁决：保留旧空间
//     成员关系，由 P4 迁移统一删除，D15/D23）；
//   - 读取包含软删行：已有任意状态（active/suspended/invited/deleted）的
//     行一律原样返回，不复活 suspended/软删行（避免登录绕过管理员移除）；
//   - 幂等时不返回 ErrMembershipAlreadyExists，直接返回已有行。
// 除以上几点外（按用户加锁、审计、home 回填）与 addMemberLocked 保持一致。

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
			// duplicate 可能是 (user,tenant) 重复，也可能是 owner 全局唯一
			// 索引冲突。只有本用户已有行才能当幂等返回；查无行说明是
			// owner 索引领冲突（如 suspended owner 占位），必须把错误
			// 交回上层按 admin 重试，不能吞成 (nil, nil) 让登录静默失败。
			conflictRow, getErr := s.repo.Get(ctx, userID, tenantID)
			if getErr != nil {
				return nil, getErr
			}
			if conflictRow != nil {
				return conflictRow, nil
			}
			return nil, err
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

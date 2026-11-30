package service

// 单租户外壳的注册/登录落地逻辑（T08）。
//
// 外壳开关只由注入的 interfaces.SingleTenantService 读取；ACL 不在这里，
// 也不读这个开关（D41）。未接线（nil）时保持上游多空间语义，生产容器
// 一定会注入（provideUserService 内断言，漏接即启动失败）。

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// defaultSpaceJoiner 是会员服务「不删旧空间、直接补一条默认空间成员」的
// 可选能力，仅单租户外壳登录自动加入默认空间时使用。
//
// 为什么不走 AddMember：AddMember 带 T04 一号一空间守卫，会让仍属于其他
// 空间的账号无法加入 10024。用户 2026-11-30 裁决要求保留旧成员关系，
// 由 P4 删除旧空间时统一处理（D15/D23）。
type defaultSpaceJoiner interface {
	JoinDefaultSpace(
		ctx context.Context,
		userID string,
		tenantID uint64,
		role types.TenantRole,
	) (*types.TenantMember, error)
}

// singleTenantEnabled 表示外壳行为是否生效。未接线时按未开启处理，保持
// 上游多空间行为；能力投影的 D47 默认 true 只在 handler 的只读包装里用。
func (s *userService) singleTenantEnabled() bool {
	return s.singleTenant != nil && s.singleTenant.IsEnabled()
}

// singleTenantDefault 返回默认空间与注册/自动加入角色。
func (s *userService) singleTenantDefault() (uint64, types.TenantRole, error) {
	if s.singleTenant == nil {
		return 0, "", errors.New("single tenant shell is not wired")
	}
	tenantID := s.singleTenant.DefaultTenantID()
	if tenantID == 0 {
		return 0, "", errors.New("single tenant default workspace is not configured")
	}
	// D52 只允许 viewer；配置被绕过校验时也按最小权限兜底。
	role := types.TenantRoleViewer
	if r := types.TenantRole(strings.TrimSpace(s.singleTenant.DefaultRole())); r == types.TenantRoleViewer {
		role = r
	}
	return tenantID, role, nil
}

// singleTenantSession 把登录落到默认空间：补成员关系 → 用默认空间签发
// token → 返回默认空间与过滤后的成员列表。
func (s *userService) singleTenantSession(
	ctx context.Context,
	user *types.User,
) (*types.Tenant, []types.Membership, string, string, error) {
	tenantID, role, err := s.singleTenantDefault()
	if err != nil {
		return nil, nil, "", "", err
	}
	if err := s.ensureDefaultSpaceMembership(ctx, user, tenantID, role); err != nil {
		return nil, nil, "", "", err
	}
	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, tenantID)
	if err != nil {
		return nil, nil, "", "", err
	}
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		return nil, nil, "", "", err
	}
	return tenant, s.buildMembershipsForUser(ctx, user, tenant), accessToken, refreshToken, nil
}

// ensureDefaultSpaceMembership 在登录时保证默认空间成员关系。
//
// 已有成员行（active/suspended）一律不复活：被移除的账号不能因登录而
// 重新获得默认空间访问权。只有完全没有该行时才补一条 viewer 成员关系。
func (s *userService) ensureDefaultSpaceMembership(
	ctx context.Context,
	user *types.User,
	tenantID uint64,
	role types.TenantRole,
) error {
	if user == nil {
		return errors.New("user is required")
	}
	if s.memberService == nil {
		return errors.New("membership service unavailable")
	}
	member, err := s.memberService.GetMembership(ctx, user.ID, tenantID)
	if err != nil {
		return err
	}
	if member != nil {
		if member.Status != types.TenantMemberStatusActive {
			logger.Warnf(ctx,
				"single-tenant login: user %s has %s membership in workspace %d; not auto-joining",
				user.ID, member.Status, tenantID)
		}
		return nil
	}
	joiner, ok := s.memberService.(defaultSpaceJoiner)
	if !ok {
		return errors.New("membership service cannot join the default workspace")
	}
	_, err = joiner.JoinDefaultSpace(ctx, user.ID, tenantID, role)
	return err
}

// joinDefaultSpaceForRegistration 在注册时加入默认空间。注册路径已持有
// 用户级锁（锁内写入）或由 AddMember 自己加锁；新账号没有任何其他空间，
// 因此不需要绕过一号一空间守卫。
func (s *userService) joinDefaultSpaceForRegistration(
	ctx context.Context,
	user *types.User,
	writer singleSpaceMemberWriter,
	locked bool,
) error {
	tenantID, role, err := s.singleTenantDefault()
	if err != nil {
		return err
	}
	if s.memberService == nil {
		return errors.New("membership service unavailable")
	}
	if locked && writer != nil {
		_, err = writer.addMemberLocked(ctx, user.ID, tenantID, role, nil)
	} else {
		_, err = s.memberService.AddMember(ctx, user.ID, tenantID, role, nil)
	}
	if err != nil {
		return err
	}
	user.TenantID = tenantID
	return nil
}

// singleTenantOnlyMemberships 只保留默认空间的成员关系（AC-4）。
func (s *userService) singleTenantOnlyMemberships(
	memberships []types.Membership,
	tenantID uint64,
) []types.Membership {
	out := make([]types.Membership, 0, len(memberships))
	for _, m := range memberships {
		if m.TenantID == tenantID {
			out = append(out, m)
		}
	}
	return out
}

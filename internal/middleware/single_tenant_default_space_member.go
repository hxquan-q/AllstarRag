package middleware

// 单租户默认空间的成员校验（A20 / P2R5-HOME）。
//
// 单租户外壳开启时默认空间是唯一运行空间。旧实现里 IsTenantAccessible
// 对 user.TenantID == target 直接放行，resolveTenantRole 在成员行不可见
// （无行/软删）时落到 EnableRBAC=false 的 fail-open 分支，于是被移出默认
// 空间但 home 仍指向默认空间的用户，可用旧 JWT 或伪造 X-Tenant-ID 头拿到
// 默认空间 Admin。
//
// 本文件只收紧这一个窄面：enabled + 目标等于注入的默认空间 + 非系统管理员
// + 非跨租户超管（属性与配置开关同时为真）时，必须存在可见 active 成员行。
// enabled=false、其它空间目标与平台级身份保持原有语义。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// crossTenantSuperuserByConfig 判断平台级跨租户超管：用户属性与集群开关
// 必须同时为真，口径与 access.IsCrossTenantSuperuser 一致。
func crossTenantSuperuserByConfig(cfg *config.Config, user *types.User) bool {
	if user == nil || !user.CanAccessAllTenants {
		return false
	}
	return cfg != nil && cfg.Tenant != nil && cfg.Tenant.EnableCrossTenantAccess
}

// singleTenantDefaultSpaceMemberRequired 判断当前请求是否落入「默认空间
// 必须校验可见 active 成员行」的窄面。
func singleTenantDefaultSpaceMemberRequired(
	cfg *config.Config, user *types.User, targetTenantID uint64,
) bool {
	if user == nil || targetTenantID == 0 {
		return false
	}
	defaultTenantID := singleTenantDefaultTenantID(cfg)
	if defaultTenantID == 0 || targetTenantID != defaultTenantID {
		return false
	}
	if user.IsSystemAdmin || crossTenantSuperuserByConfig(cfg, user) {
		return false
	}
	return true
}

// hasVisibleActiveMembership 查询可见（未软删）且 active 的成员行。
// 查询失败按「无成员」处理，保持拒绝方向。
func hasVisibleActiveMembership(
	ctx context.Context,
	memberService interfaces.TenantMemberService,
	userID string,
	tenantID uint64,
) bool {
	if memberService == nil || userID == "" || tenantID == 0 {
		return false
	}
	member, err := memberService.GetMembership(ctx, userID, tenantID)
	if err != nil {
		logger.Warnf(ctx,
			"[auth] default workspace membership lookup failed: user=%s tenant=%d err=%v",
			userID, tenantID, err)
		return false
	}
	return member != nil && member.Status == types.TenantMemberStatusActive
}

package middleware

// 单租户外壳的默认空间解析（A17）。
//
// 受限会话（登录时默认空间只有 pending 邀请/非 active 行）拿到显式
// tenant_id=0 的 JWT；接受邀请后同一枚 token 不会重签。中间件必须能在
// 这种情况下把请求解析到默认空间，而不是回落 users.tenant_id（旧 home）。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// singleTenantDefaultTenantID 返回单租户外壳的默认空间 ID。
//
// 只有外壳开启且配置了 single_tenant 段时才返回非零值；未接线或未配置
// 默认空间时返回 0，调用方走上游多空间回退，避免把测试夹具/局部装配
// 误当成单租户部署。
func singleTenantDefaultTenantID(cfg *config.Config) uint64 {
	if cfg == nil || cfg.SingleTenant == nil || !cfg.SingleTenant.IsEnabled() {
		return 0
	}
	return cfg.SingleTenant.DefaultTenantID
}

// resolveDefaultSpaceTarget 解析受限会话（JWT tenant_id=0）的目标空间。
//
// A17：单租户外壳开启时只认默认空间的 active 成员行——有则返回默认空间，
// 无 / 非 active（invited、suspended）/ 查询失败 / 空间不存在一律返回 0，
// 由调用方保持 tenantless。这里不会回退 users.tenant_id 或首个成员空间，
// 否则接受邀请后的同一枚 token 会继续落在旧 home 空间。
func resolveDefaultSpaceTarget(
	ctx context.Context,
	tenantService interfaces.TenantService,
	memberService interfaces.TenantMemberService,
	user *types.User,
	defaultTenantID uint64,
) (uint64, *types.Tenant) {
	if user == nil || memberService == nil || tenantService == nil || defaultTenantID == 0 {
		return 0, nil
	}
	member, err := memberService.GetMembership(ctx, user.ID, defaultTenantID)
	if err != nil {
		logger.Warnf(ctx,
			"[auth] default workspace membership lookup failed: user=%s tenant=%d err=%v",
			user.ID, defaultTenantID, err)
		return 0, nil
	}
	if member == nil || member.Status != types.TenantMemberStatusActive {
		return 0, nil
	}
	tenant, err := tenantService.GetTenantByID(ctx, defaultTenantID)
	if err != nil || tenant == nil {
		logger.Warnf(ctx,
			"[auth] default workspace lookup failed: tenant=%d user=%s err=%v",
			defaultTenantID, user.ID, err)
		return 0, nil
	}
	return defaultTenantID, tenant
}

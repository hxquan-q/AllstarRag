package service

// 单租户受限会话的 JWT tenant claim 投影（A17）。
//
// tenantIDFromClaims 会把显式 tenant_id=0 当成缺省并回落 home；单租户
// 受限会话正是用 0 表示「暂无可用空间」，鉴权链必须保留这个区别。

import "github.com/golang-jwt/jwt/v5"

// activeTenantIDFromClaims 是 ValidateToken 对 JWT tenant_id claim 的投影。
//
// 与 tenantIDFromClaims 的唯一区别：claim 存在且非负时原样返回，因此单租户
// 受限会话签发的显式 tenant_id=0 保持为 0，不会折叠成用户 home 空间。
// 鉴权中间件依赖这个区别解析默认空间（A17）；claim 缺失或类型无法识别时
// 仍按旧的 home 空间兜底。
func activeTenantIDFromClaims(claims jwt.MapClaims, fallback uint64) uint64 {
	raw, ok := claims["tenant_id"]
	if !ok {
		return fallback
	}
	switch v := raw.(type) {
	case float64:
		if v >= 0 {
			return uint64(v)
		}
	case int64:
		if v >= 0 {
			return uint64(v)
		}
	case uint64:
		return v
	}
	return fallback
}

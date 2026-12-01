// 单租户主空间默认 ID，与后端 single_tenant.default_tenant_id 的默认值一致。
// 仅作为受限会话（没有有效租户）时收件箱本地收窄的最后回落；正常路径下
// 后端 /me/invitations 已按默认空间返回，前端不做业务过滤。
export const SINGLE_TENANT_DEFAULT_TENANT_ID = 10024

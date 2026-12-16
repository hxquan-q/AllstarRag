import i18n from '@/i18n'

/**
 * 把权限组接口错误映射为中文提示。
 *
 * 只按 HTTP 状态映射，不直出后端英文/内部错误；403 统一提示只有
 * 系统管理员可以管理权限组（C4：真正放行仍由后端守卫）。
 */
const STATUS_ERROR_KEYS: Record<number, string> = {
  400: 'userManagement.permissionGroups.errors.invalidRequest',
  401: 'userManagement.permissionGroups.errors.forbidden',
  403: 'userManagement.permissionGroups.errors.forbidden',
  404: 'userManagement.permissionGroups.errors.notFound',
  409: 'userManagement.permissionGroups.errors.exists',
  422: 'userManagement.permissionGroups.errors.invalidRequest',
}

export function resolvePermissionGroupError(error: unknown): string {
  const status = (error as { status?: number } | null)?.status
  const key = status != null ? STATUS_ERROR_KEYS[status] : undefined
  return i18n.global.t(key ?? 'userManagement.permissionGroups.errors.unknown')
}

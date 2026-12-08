import { get } from '@/utils/request'

/**
 * 权限组管理端只读接口（T11 同步面板概览）。
 *
 * 权限由后端 SystemAdmin 守卫保证（C4）；本模块不做角色判断。
 * 组名、成员数来自 PermissionGroupDetail；部门组用 department_key 标识，
 * 全员组 member_ids 为空、以 is_all_members 判断。
 */

const BASE = '/api/v1/system/admin/permission-groups'

export interface PermissionGroupSummary {
  id: string
  name: string
  department_key: string
  is_all_members: boolean
  member_count: number
}

/**
 * GET /system/admin/permission-groups：当前租户的权限组概览。
 * 显式带 X-Tenant-ID，与权限组 handler 的 permissionGroupTenantID 对齐。
 */
export async function listPermissionGroups(
  tenantId: number,
): Promise<PermissionGroupSummary[]> {
  return (await get(BASE, {
    headers: { 'X-Tenant-ID': String(tenantId) },
  })) as unknown as PermissionGroupSummary[]
}

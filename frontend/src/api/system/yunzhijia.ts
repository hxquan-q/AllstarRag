import { get, post } from '@/utils/request'

export { listPermissionGroups } from './permissionGroups'
export type { PermissionGroupSummary } from './permissionGroups'

/**
 * 云之家同步管理端接口（T08 后端，T10 前端消费）。
 *
 * 权限由后端逐接口校验（C4）；本模块不做角色判断。
 * 预检与手动同步要跑完整轮，超时放宽到 120 秒，避免浏览器先断而
 * 后台仍在同步。响应均不含手机号、ticket、token。
 */

const BASE = '/api/v1/system/admin/yunzhijia'

/** 预检/手动同步的前端等待上限；与后端单轮耗时对齐。 */
export const YUNZHIJIA_SYNC_TIMEOUT_MS = 120_000

export interface YunzhijiaSyncAnomaly {
  kind: string
  open_id?: string
  name?: string
  user_id?: string
  detail?: string
}

/** 最近一次真实同步运行的摘要（后端 latest）。 */
export interface YunzhijiaRunSummary {
  id: number
  trigger: string
  status: string
  started_at: string
  finished_at?: string
  duration_ms: number
  active_count: number
  inactive_count: number
  created_count: number
  /** 本轮核对过的已有在职账号（含无变化），界面文案为「已核对」。 */
  updated_count: number
  disabled_count: number
  migrated_count: number
  anomaly_count: number
  anomalies: YunzhijiaSyncAnomaly[]
  error_summary?: string
}

export interface YunzhijiaBlockedEmployee {
  open_id: string
  name: string
  department: string
  blocked_at?: string
  blocked_by?: string
}

export interface YunzhijiaAdminStatus {
  enabled: boolean
  latest?: YunzhijiaRunSummary
  blocked: YunzhijiaBlockedEmployee[]
}

export interface YunzhijiaPreviewResult {
  active_count: number
  inactive_count: number
  tenant_default_count: number
  tenant_hr_count: number
  /** 本次同步预计新建的部门组数（只读计算，不落库）。 */
  new_group_count: number
  /** 已有本地账号且部门发生变化的人数（只读计算，不落库）。 */
  transferred_count: number
  anomalies?: YunzhijiaSyncAnomaly[] | null
}

/** 手动同步接口直接返回运行记录（不含 duration_ms，展示以随后刷新为准）。 */
export interface YunzhijiaSyncRun {
  id: number
  trigger: string
  status: string
  started_at: string
  finished_at?: string
  active_count: number
  inactive_count: number
  created_count: number
  updated_count: number
  disabled_count: number
  migrated_count: number
  /** 本次同步新建的部门组数；只在手动同步响应里有值，不落库。 */
  created_group_count: number
  /** 本次同步的调岗人数；只在手动同步响应里有值，不落库。 */
  transferred_count: number
  anomaly_count: number
  error_summary?: string
}

export interface YunzhijiaUnblockResponse {
  success: boolean
  message?: string
}

/** 云之家员工明细列表项（T01 接口）；不含手机号等敏感字段。 */
export interface YunzhijiaEmployeeItem {
  open_id: string
  name: string
  department: string
  status: 'active' | 'inactive'
  has_local_account: boolean
  email: string
  username: string
  blocked: boolean
  last_synced_at: string
}

/** 员工明细分页响应：顶层裸分页对象，不套 { success, data }。 */
export interface YunzhijiaEmployeePage {
  items: YunzhijiaEmployeeItem[]
  total: number
  page: number
  page_size: number
}

export interface YunzhijiaEmployeeQuery {
  q?: string
  status?: 'active' | 'inactive'
  page?: number
  page_size?: number
}

/** GET /system/admin/yunzhijia/sync：enabled、最近运行与 blocked 清单。 */
export async function getYunzhijiaSyncStatus(): Promise<YunzhijiaAdminStatus> {
  return (await get(`${BASE}/sync`)) as unknown as YunzhijiaAdminStatus
}

/** POST /system/admin/yunzhijia/sync/preview：只读预检，不写账号。 */
export async function previewYunzhijiaSync(): Promise<YunzhijiaPreviewResult> {
  return (await post(`${BASE}/sync/preview`, {}, {
    timeout: YUNZHIJIA_SYNC_TIMEOUT_MS,
  })) as unknown as YunzhijiaPreviewResult
}

/** POST /system/admin/yunzhijia/sync：手动同步；运行中后端返回 409。 */
export async function runYunzhijiaSync(): Promise<YunzhijiaSyncRun> {
  return (await post(`${BASE}/sync`, {}, {
    timeout: YUNZHIJIA_SYNC_TIMEOUT_MS,
  })) as unknown as YunzhijiaSyncRun
}

/** GET /system/admin/yunzhijia/employees：按姓名/部门与状态分页查员工明细。 */
export async function listYunzhijiaEmployees(
  params: YunzhijiaEmployeeQuery = {},
): Promise<YunzhijiaEmployeePage> {
  const query = new URLSearchParams()
  const q = params.q?.trim()
  if (q) query.set('q', q)
  if (params.status) query.set('status', params.status)
  if (params.page != null && params.page > 0) query.set('page', String(params.page))
  if (params.page_size != null && params.page_size > 0) {
    query.set('page_size', String(params.page_size))
  }
  const qs = query.toString()
  return (await get(
    `${BASE}/employees${qs ? `?${qs}` : ''}`,
  )) as unknown as YunzhijiaEmployeePage
}

/** POST /system/admin/yunzhijia/employees/:open_id/unblock：解除禁止重建。 */
export async function unblockYunzhijiaEmployee(
  openId: string,
): Promise<YunzhijiaUnblockResponse> {
  return (await post(
    `${BASE}/employees/${encodeURIComponent(openId)}/unblock`,
    {},
  )) as unknown as YunzhijiaUnblockResponse
}

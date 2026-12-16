import { del, get, patch, post, put } from '@/utils/request'

/**
 * 权限组管理端接口（T05 后端，T11 只读概览，T12 完整管理）。
 *
 * 权限由后端 SystemAdmin 守卫保证（C4）；本模块不做角色判断。
 * 组名、成员数来自 PermissionGroupDetail；部门组用 department_key 标识，
 * 全员组 member_ids 恒为空、以 is_all_members 判断。
 */

const BASE = '/api/v1/system/admin/permission-groups'

/** 显式带 X-Tenant-ID，与权限组 handler 的 permissionGroupTenantID 对齐。 */
function tenantConfig(tenantId?: number | null) {
  return tenantId == null ? undefined : { headers: { 'X-Tenant-ID': String(tenantId) } }
}

export interface PermissionGroupSummary {
  id: string
  name: string
  department_key: string
  is_all_members: boolean
  member_count: number
}

/** 详情比概览多出三组 ID 集合与时间戳；全员组 member_ids 恒为空。 */
export interface PermissionGroupDetail extends PermissionGroupSummary {
  member_ids: string[]
  agent_ids: string[]
  knowledge_base_ids: string[]
  created_at?: string
  updated_at?: string
}

/** 个人例外只支持 allow；resource_type 只能是 agent 或 kb。 */
export interface PermissionGrantRef {
  resource_type: 'agent' | 'kb'
  resource_id: string
}

export interface UserGrantsResponse {
  user_id: string
  grants: PermissionGrantRef[]
}

export interface CreatePermissionGroupBody {
  name: string
  department_key?: string
  is_all_members?: boolean
}

/**
 * GET /system/admin/permission-groups：当前租户的权限组详情。
 * 后端直接返回数组，不套 { success, data }。
 */
export async function listPermissionGroups(
  tenantId?: number | null,
): Promise<PermissionGroupDetail[]> {
  return (await get(BASE, tenantConfig(tenantId))) as unknown as PermissionGroupDetail[]
}

export async function createPermissionGroup(
  tenantId: number | null,
  body: CreatePermissionGroupBody,
): Promise<PermissionGroupDetail> {
  return (await post(BASE, body, tenantConfig(tenantId))) as unknown as PermissionGroupDetail
}

export async function renamePermissionGroup(
  tenantId: number | null,
  groupId: string,
  name: string,
): Promise<PermissionGroupDetail> {
  return (await patch(
    `${BASE}/${encodeURIComponent(groupId)}`,
    { name },
    tenantConfig(tenantId),
  )) as unknown as PermissionGroupDetail
}

export async function deletePermissionGroup(
  tenantId: number | null,
  groupId: string,
): Promise<void> {
  // del() 不支持自定义 config；租户头由共享 request 拦截器按当前选中空间附带。
  // 保留 tenantId 参数是为了与其他权限组接口签名一致，不在本函数内使用。
  await del(`${BASE}/${encodeURIComponent(groupId)}`, undefined)
}

/** 批量覆盖成员；显式 [] 表示清空，键必须存在。 */
export async function replacePermissionGroupMembers(
  tenantId: number | null,
  groupId: string,
  memberIds: string[],
): Promise<PermissionGroupDetail> {
  return (await put(
    `${BASE}/${encodeURIComponent(groupId)}/members`,
    { member_ids: memberIds },
    tenantConfig(tenantId),
  )) as unknown as PermissionGroupDetail
}

/** 批量覆盖绑定的 agent；显式 [] 表示清空。 */
export async function replacePermissionGroupAgents(
  tenantId: number | null,
  groupId: string,
  agentIds: string[],
): Promise<PermissionGroupDetail> {
  return (await put(
    `${BASE}/${encodeURIComponent(groupId)}/agents`,
    { agent_ids: agentIds },
    tenantConfig(tenantId),
  )) as unknown as PermissionGroupDetail
}

/** 批量覆盖绑定的知识库；显式 [] 表示清空。 */
export async function replacePermissionGroupKnowledgeBases(
  tenantId: number | null,
  groupId: string,
  knowledgeBaseIds: string[],
): Promise<PermissionGroupDetail> {
  return (await put(
    `${BASE}/${encodeURIComponent(groupId)}/knowledge-bases`,
    { knowledge_base_ids: knowledgeBaseIds },
    tenantConfig(tenantId),
  )) as unknown as PermissionGroupDetail
}

export async function getUserGrants(
  tenantId: number | null,
  userId: string,
): Promise<UserGrantsResponse> {
  return (await get(
    `${BASE}/user-grants?user_id=${encodeURIComponent(userId)}`,
    tenantConfig(tenantId),
  )) as unknown as UserGrantsResponse
}

/** 全量覆盖用户个人例外；grants 为生效后的完整集合。 */
export async function replaceUserGrants(
  tenantId: number | null,
  userId: string,
  grants: PermissionGrantRef[],
): Promise<UserGrantsResponse> {
  return (await put(
    `${BASE}/user-grants`,
    { user_id: userId, grants },
    tenantConfig(tenantId),
  )) as unknown as UserGrantsResponse
}

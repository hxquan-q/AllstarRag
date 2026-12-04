import { userInfoFromApi, type LoginResponse } from '@/api/auth'
import type { useAuthStore } from '@/stores/auth'

type AuthStore = ReturnType<typeof useAuthStore>

// 密码登录与云之家 ticket 启动登录共用同一份会话写入逻辑（T09），
// 避免两套字段白名单漂移。放在独立文件，由 stores/auth.ts 统一导出，
// 登录页与启动流程都从 store 模块引用。
export function persistLoginResponseToStore(authStore: AuthStore, response: LoginResponse) {
  const activeTenant = response.active_tenant || response.tenant
  if (!response.user || !response.token) return

  // user.tenant_id 必须是用户的 HOME 空间（不可变）；当前生效空间
  // 通过 setSelectedTenant 单独表达。
  const homeTenantIdRaw = response.user.tenant_id ?? activeTenant?.id ?? ''
  authStore.setUser(userInfoFromApi(response.user, homeTenantIdRaw))
  authStore.setToken(response.token)
  if (response.refresh_token) {
    authStore.setRefreshToken(response.refresh_token)
  }
  if (activeTenant) {
    authStore.setTenant({
      // 保留登录响应里的原始数值 id：归一只在 selected 上用数字，不能把
      // 服务端快照的 id 形态改写成字符串（M9-5）。
      id: activeTenant.id as unknown as string,
      name: activeTenant.name || '',
      owner_id: response.user.id || '',
      created_at: activeTenant.created_at || new Date().toISOString(),
      updated_at: activeTenant.updated_at || new Date().toISOString(),
    })
  } else {
    authStore.setTenant(null)
  }
  // 单租户能力必须先写入 store：下面的成员关系归一要据此判断是否收敛到
  // 默认空间，不能等归一之后才补能力（/auth/me 失败时修复不了）。
  const capabilities = response.capabilities
  if (typeof capabilities?.single_tenant === 'boolean') {
    authStore.setSingleTenant(capabilities.single_tenant)
  }
  if (Array.isArray(response.memberships)) {
    // E4：active_tenant 是本次登录服务端确认的默认空间，归一优先选它。
    authStore.setMemberships(response.memberships, activeTenant?.id)
  }
  // 登录响应携带能力投影，引导页在 /auth/me 返回前就能隐藏创建/邀请入口。
  if (typeof capabilities?.can_create_tenant === 'boolean') {
    authStore.setCanCreateTenant(capabilities.can_create_tenant)
  }
  if (typeof capabilities?.access_revoked === 'boolean') {
    authStore.setAccessRevoked(capabilities.access_revoked)
  }
  // 后端若按上次活跃空间登录，设置覆盖；否则清掉上一个账号残留。
  const activeIdNum = Number(activeTenant?.id)
  const homeIdNum = Number(homeTenantIdRaw)
  if (Number.isFinite(activeIdNum) && Number.isFinite(homeIdNum) && activeIdNum !== homeIdNum) {
    authStore.setSelectedTenant(activeIdNum, activeTenant?.name || null)
  } else {
    authStore.setSelectedTenant(null, null)
  }
}

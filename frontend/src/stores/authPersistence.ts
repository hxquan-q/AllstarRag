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
      // F-M6：TenantInfo.id 声明为 string。关闭外壳时保持原有 string 持久化格式；
      // 单租户开启时沿用登录响应的数值形态（E4-1 锁定），两种口径不做跨写入方漂移。
      id: authStore.singleTenant
        ? (activeTenant.id as unknown as string)
        : String(activeTenant.id ?? ''),
      name: activeTenant.name || '',
      owner_id: response.user.id || '',
      created_at: activeTenant.created_at || new Date().toISOString(),
      updated_at: activeTenant.updated_at || new Date().toISOString(),
    })
  } else {
    authStore.setTenant(null)
  }
  // 单租户外壳必须先写入 store：下面的成员关系归一与 active/home 对账都要
  // 据此判断。真实登录响应当前不投影单租户（LoginCapabilities 无该字段），
  // 因此先读登录响应的兼容字段，再让顶层 single_tenant（与 /auth/me 同源）
  // 覆盖；两者都缺失时沿用 store 现有权威投影（App.vue 从 /auth/capabilities
  // 镜像），不清空、不造默认。
  const capabilities = response.capabilities
  if (typeof capabilities?.single_tenant === 'boolean') {
    authStore.markSingleTenantProjected()
    authStore.setSingleTenant(capabilities.single_tenant)
  }
  if (typeof response.single_tenant === 'boolean') {
    authStore.markSingleTenantProjected()
    authStore.setSingleTenant(response.single_tenant)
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
  // F-M1-b：单租户下 JWT 已指向确认的默认空间，不再持久化冗余的
  // X-Tenant-ID 覆盖；否则用户被移出默认空间后请求会先 403，到不了受限会话。
  // 关闭外壳时保留原多空间对账。
  const activeIdNum = Number(activeTenant?.id)
  const homeIdNum = Number(homeTenantIdRaw)
  if (!authStore.singleTenant
    && Number.isFinite(activeIdNum) && Number.isFinite(homeIdNum) && activeIdNum !== homeIdNum) {
    authStore.setSelectedTenant(activeIdNum, activeTenant?.name || null)
  } else {
    authStore.setSelectedTenant(null, null)
  }
}

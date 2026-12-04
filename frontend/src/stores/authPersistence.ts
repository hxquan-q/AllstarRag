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
  // 登录响应不投影单租户（LoginCapabilities 无该字段）：这里不猜、不按
  // 登录响应造默认。store 里的 singleTenant 由 /auth/me 或 /auth/capabilities
  // 的权威投影写入，`markSingleTenantProjected` 记录「已被确认」。
  const capabilities = response.capabilities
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
  // F-M1：只有 singleTenant 已被权威投影确认（markSingleTenantProjected）时
  // 才判定/写 selected 覆盖。未确认时（真实登录响应不带该字段）不写覆盖：
  // 单租户下 JWT 已指向默认空间，写冗余 X-Tenant-ID 会在成员被移出后先 403；
  // 多空间口径等后续 /auth/me 确认后再由对应路径处理。
  const activeIdNum = Number(activeTenant?.id)
  const homeIdNum = Number(homeTenantIdRaw)
  if (authStore.singleTenantProjected && !authStore.singleTenant
    && Number.isFinite(activeIdNum) && Number.isFinite(homeIdNum) && activeIdNum !== homeIdNum) {
    authStore.setSelectedTenant(activeIdNum, activeTenant?.name || null)
  } else {
    authStore.setSelectedTenant(null, null)
  }
}

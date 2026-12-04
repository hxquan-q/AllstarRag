import type { Router } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useCapabilitiesStore } from '@/stores/capabilities'
import { defaultLandingPath } from '@/config/customerAccess'

/**
 * 单租户外壳开启时的路由兜底（AC-2）。
 *
 * 入口已在组件层隐藏；这里只处理书签/深链：直接访问共享空间、空间设置、
 * 空间成员等路由一律回首页，避免空白页或死链。外壳关闭时仍会先确认一次
 * 能力投影再原样放行（结果不重定向）。
 */
const HIDDEN_PATHS = new Set(['/platform/organizations', '/join', '/platform/tenant'])
const HIDDEN_SETTINGS_SECTIONS = new Set(['tenant', 'members'])

/**
 * 规范化 path：Vue Router 默认 strict:false、sensitive:false，尾斜杠、
 * 重复斜杠和大小写变体会命中同一路由。守卫必须按同一口径比较，否则
 * 深链变体会放行成死链（A8）。
 */
export function normalizeSingleTenantPath(path: string | undefined): string {
  if (!path) return ''
  const lowered = path.trim().toLowerCase().replace(/\/{2,}/g, '/')
  const trimmed = lowered.length > 1 ? lowered.replace(/\/+$/, '') : lowered
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`
}

export function normalizeSingleTenantSection(value: unknown): string {
  return typeof value === 'string' ? value.trim().toLowerCase() : ''
}

/** 单租户守卫会拦截的路径（纯函数，供守卫与链接过滤共用，不做权限判定）。 */
export function isHiddenSingleTenantPath(path: string | undefined, section?: unknown): boolean {
  const normalized = normalizeSingleTenantPath(path)
  if (HIDDEN_PATHS.has(normalized)) return true
  return normalized === '/platform/settings'
    && HIDDEN_SETTINGS_SECTIONS.has(normalizeSingleTenantSection(section))
}

export function installSingleTenantRouteGuard(router: Router): void {
  router.beforeEach(async (to, _from, next) => {
    // C10-1：/platform/tenant 兼容重定向会落到 /platform/settings。只有
    // 落地页仍是设置页时才按「隐藏候选」继续回首页；如果重定向最终落在
    // 正常页面（如知识库列表），必须放行终止一次跳转，避免循环重定向。
    const redirectedFromTenant =
      normalizeSingleTenantPath(to.redirectedFrom?.path) === '/platform/tenant' &&
      normalizeSingleTenantPath(to.path) === '/platform/settings'
    const hiddenCandidate =
      isHiddenSingleTenantPath(to.path, to.query.section) ||
      redirectedFromTenant
    if (!hiddenCandidate) {
      next()
      return
    }
    // C9-3 / M9：未水合（isLoggedIn 仍为 undefined）或未登录的深链一律交给
    // 正常鉴权守卫（送 /login），不在这里先刷新能力再重定向。
    const authStore = useAuthStore()
    if (!authStore.isLoggedIn) {
      next()
      return
    }
    // 深链可能发生在首屏能力投影返回之前：先确认开关，再决定是否放行。
    const capabilitiesStore = useCapabilitiesStore()
    await capabilitiesStore.refresh()
    // D5：能力请求失败/尚未返回时沿用 /auth/me 已确认的单租户状态，
    // 不能因为 capabilities store 瞬时 false 放行隐藏深链。
    if (capabilitiesStore.singleTenant === true || authStore.singleTenant === true) {
      next(defaultLandingPath(authStore, '/platform/knowledge-bases'))
      return
    }
    next()
  })
}

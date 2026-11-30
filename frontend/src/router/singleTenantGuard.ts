import type { Router } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useCapabilitiesStore } from '@/stores/capabilities'
import { defaultLandingPath } from '@/config/customerAccess'

/**
 * 单租户外壳开启时的路由兜底（AC-2）。
 *
 * 入口已在组件层隐藏；这里只处理书签/深链：直接访问共享空间、空间设置、
 * 空间成员等路由一律回首页，避免空白页或死链。外壳关闭时这段 guard
 * 不产生任何行为变化。
 */
const HIDDEN_PATHS = new Set(['/platform/organizations', '/join'])
const HIDDEN_SETTINGS_SECTIONS = new Set(['tenant', 'members'])

/**
 * 规范化 path：Vue Router 默认 strict:false、sensitive:false，尾斜杠、
 * 重复斜杠和大小写变体会命中同一路由。守卫必须按同一口径比较，否则
 * 深链变体会放行成死链（A8）。
 */
function normalizePath(path: string | undefined): string {
  if (!path) return ''
  const lowered = path.trim().toLowerCase().replace(/\/{2,}/g, '/')
  const trimmed = lowered.length > 1 ? lowered.replace(/\/+$/, '') : lowered
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`
}

function normalizeSection(value: unknown): string {
  return typeof value === 'string' ? value.trim().toLowerCase() : ''
}

export function installSingleTenantRouteGuard(router: Router): void {
  router.beforeEach(async (to, _from, next) => {
    const section = normalizeSection(to.query.section)
    const hiddenCandidate =
      HIDDEN_PATHS.has(normalizePath(to.path)) ||
      (to.name === 'settings' && HIDDEN_SETTINGS_SECTIONS.has(section)) ||
      // /platform/tenant 是 redirect 到 settings 的兼容路径，看重定向来源。
      normalizePath(to.redirectedFrom?.path) === '/platform/tenant'
    if (!hiddenCandidate) {
      next()
      return
    }
    // 深链可能发生在首屏能力投影返回之前：先确认开关，再决定是否放行。
    const capabilitiesStore = useCapabilitiesStore()
    await capabilitiesStore.refresh()
    if (capabilitiesStore.singleTenant === true) {
      next(defaultLandingPath(useAuthStore(), '/platform/knowledge-bases'))
      return
    }
    next()
  })
}

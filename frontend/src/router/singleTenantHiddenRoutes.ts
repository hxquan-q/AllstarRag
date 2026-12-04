/**
 * 单租户隐藏路径判定（零依赖纯函数）。
 *
 * 路由守卫与助手链接过滤共用这一份口径，避免两边各写一份后漂移（L-F3）。
 * 本文件不得 import 任何模块：守卫测试会用源码注入（vm + require 白名单）
 * 加载调用方，额外依赖会破坏白名单。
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

/** 查询串取 section 值；非 URLSearchParams，保证零依赖且可在 vm 上下文运行。
 *  F-M3：与 Vue Router 解析同口径——先剥离 fragment（`members#details` 的
 *  fragment 不参与值），并按 URL 解码后的 key 比较（`%73ection` 也是 section）。 */
function sectionFromQuery(query: string): string {
  const hashIndex = query.indexOf('#')
  const search = hashIndex >= 0 ? query.slice(0, hashIndex) : query
  for (const pair of search.split('&')) {
    const separator = pair.indexOf('=')
    if (separator < 0) continue
    const rawKey = pair.slice(0, separator)
    let key = rawKey
    try {
      key = decodeURIComponent(rawKey)
    } catch {
      key = rawKey
    }
    if (key !== 'section') continue
    const raw = pair.slice(separator + 1).replace(/\+/g, ' ')
    try {
      return decodeURIComponent(raw)
    } catch {
      return raw
    }
  }
  return ''
}

/**
 * 单租户守卫会拦截的路径（纯函数，供守卫与链接过滤共用，不做权限判定）。
 *
 * @param path 路由 path，可带查询串（助手链接是完整字符串）。
 * @param section 已解析的 settings.section；缺省时从 path 的查询串读取。
 */
export function isHiddenSingleTenantPath(path: string | undefined, section?: unknown): boolean {
  const [rawPath, rawQuery = ''] = (path ?? '').split('?')
  const normalized = normalizeSingleTenantPath(rawPath)
  if (HIDDEN_PATHS.has(normalized)) return true
  if (normalized !== '/platform/settings') return false
  const resolved = section === undefined
    ? normalizeSingleTenantSection(sectionFromQuery(rawQuery))
    : normalizeSingleTenantSection(section)
  return HIDDEN_SETTINGS_SECTIONS.has(resolved)
}

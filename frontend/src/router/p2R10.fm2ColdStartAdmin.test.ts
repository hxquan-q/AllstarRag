/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M2）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（router/index.ts:394）。
 *
 * 冷启动时本地已有缓存 user/token（isLoggedIn=true），启动 `/auth/me` 失败 →
 * `singleTenant` 停在默认 false；无空间成员的系统管理员去
 * `/platform/settings?section=system-global` 时被 D3 豁免的前置条件挡掉，
 * 先被送回 onboarding，等不到后续能力投影。
 *
 * 期望：对这一条窄路径，未知的外壳状态要先解析（沿用能力投影；与
 * singleTenantGuard 的 D5 回落同一口径），确认开启则放行；已确认关闭
 * （capabilities.loaded=true 且 singleTenant=false）仍回 onboarding。
 *
 * 预期红（当前 HEAD）：未知状态直接按 false 处理，管理员被挡。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'

const SOURCE = readFileSync(new URL('./index.ts', import.meta.url), 'utf8')
  .replace('import.meta.env.BASE_URL', JSON.stringify('/'))
  .replace(/import\.meta\.env\.DEV/g, 'false')

interface GuardOptions {
  auth?: Record<string, unknown>
  /** 能力投影：loaded 表示是否已确认；refresh 成功后 singleTenant 变为 true。 */
  capability?: { loaded: boolean; singleTenant: boolean; refreshResolvesTo?: boolean }
}

function authStore(overrides: Record<string, unknown> = {}) {
  return {
    isLoggedIn: true,
    hasValidTenant: false,
    isSystemAdmin: false,
    canAccessAllTenants: false,
    memberships: [],
    singleTenant: false,
    currentTenantRole: '',
    isLiteMode: false,
    token: 'token',
    refreshFromAuthMe: async () => true,
    ...overrides,
  }
}

function loadIndexGuard(options: GuardOptions = {}) {
  const auth = options.auth ?? authStore()
  const capabilityState = {
    loaded: options.capability?.loaded ?? false,
    singleTenant: options.capability?.singleTenant ?? false,
    refreshCalls: 0,
  }
  const capabilitiesStore = {
    get loaded() { return capabilityState.loaded },
    get singleTenant() { return capabilityState.singleTenant },
    async refresh() {
      capabilityState.refreshCalls += 1
      if (options.capability?.refreshResolvesTo !== undefined) {
        capabilityState.singleTenant = options.capability.refreshResolvesTo
        capabilityState.loaded = true
      }
    },
  }
  const beforeEach: Array<(to: any, from: any, next: (arg?: unknown) => void) => unknown> = []
  const router = {
    beforeEach(fn: (to: any, from: any, next: (arg?: unknown) => void) => unknown) { beforeEach.push(fn) },
    afterEach() {},
    getRoutes: () => [],
  }
  const exports: any = {}
  const compiled = ts.transpileModule(SOURCE, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  runInNewContext(compiled, {
    exports,
    console,
    localStorage: {
      getItem: (key: string) => (key === 'weknora_token' ? null : null),
      setItem() {},
      removeItem() {},
    },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    require(name: string) {
      switch (name) {
        case 'vue-router':
          return { createRouter: () => router, createWebHistory: () => ({}) }
        case 'vue':
          return { defineComponent: (opts: unknown) => opts }
        case '@/stores/auth':
          return { useAuthStore: () => auth }
        case '@/stores/capabilities':
          return { useCapabilitiesStore: () => capabilitiesStore }
        case '@/stores/deploymentCapabilities':
          return {
            useDeploymentCapabilitiesStore: () => ({
              ensureLoaded: async () => {},
              isSupported: () => true,
            }),
          }
        case '@/api/auth':
          return { autoSetup: async () => ({ success: false }), userInfoFromApi: () => null }
        case 'tdesign-vue-next':
          return { MessagePlugin: { warning() {}, success() {}, error() {} } }
        case '@/i18n':
          return { default: { global: { t: (key: string) => key } } }
        case '@/config/settingsRoute':
          return { normalizeSettingsSection: (section: string) => section }
        case '@/config/toolbox':
          return { isToolboxSection: () => false, toolboxLocation: () => ({}) }
        case '@/brand':
          return { applyDocumentBrand() {} }
        case '@/config/customerAccess':
          return {
            CUSTOMER_LANDING_PATH: '/chat',
            defaultLandingPath: () => '/landing',
            isCustomerAllowedRoute: () => true,
            isCustomerSettingsSection: () => true,
            isCustomerViewer: () => false,
            normalizeSettingsSection: (_auth: unknown, section: string) => section,
          }
        case './singleTenantGuard':
          return { installSingleTenantRouteGuard() {} }
        default:
          throw new Error(`Unexpected dependency: ${name}`)
      }
    },
  })

  assert.equal(beforeEach.length, 1, 'router/index.ts 应只注册一个主守卫')
  const handler = beforeEach[0]
  async function navigate(to: Record<string, unknown>) {
    let nextArg: unknown = '__not-called__'
    await handler(
      { query: {}, meta: { requiresAuth: true, requiresInit: true, requiresTenant: true }, ...to },
      { path: '/previous' },
      (arg?: unknown) => { nextArg = arg },
    )
    return nextArg
  }
  return { navigate, capabilityState }
}

const SYSTEM_SETTINGS = {
  path: '/platform/settings',
  name: 'settings',
  query: { section: 'system-global' },
}

// F-M2-1（预期红）：未知外壳状态 + 能力投影确认单租户 → 放行系统设置。
test('F-M2-1 冷启动 /auth/me 失败时，能力投影确认单租户后放行无空间超管', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: true, canAccessAllTenants: true, singleTenant: false }),
    capability: { loaded: false, singleTenant: false, refreshResolvesTo: true },
  })
  const nextArg = await navigate(SYSTEM_SETTINGS)
  assert.equal(nextArg, undefined,
    `未知外壳状态不得直接挡回 onboarding；能力确认开启后应放行系统设置，实际 next=${JSON.stringify(nextArg)}`)
})

// F-M2-2（守卫，预期绿）：已确认关闭（capabilities.loaded=true 且 false）仍回 onboarding。
test('F-M2-2 已确认关闭单租户时仍挡回 onboarding', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: true, canAccessAllTenants: true, singleTenant: false }),
    capability: { loaded: true, singleTenant: false },
  })
  const nextArg = await navigate(SYSTEM_SETTINGS)
  assert.equal(nextArg, '/onboarding/workspace',
    '已确认关闭外壳时必须维持旧行为（送回 onboarding）')
})

// 守卫（预期绿）：外壳已由 /auth/me 确认开启 → 放行。
test('F-M2 守卫：/auth/me 已确认单租户时放行系统设置', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: true, canAccessAllTenants: true, singleTenant: true }),
    capability: { loaded: true, singleTenant: true },
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), undefined)
})

// 守卫（预期绿）：普通受限用户不享受该豁免。
test('F-M2 守卫：普通受限用户仍被送往 onboarding', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: false, canAccessAllTenants: false, singleTenant: false }),
    capability: { loaded: true, singleTenant: false },
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), '/onboarding/workspace')
})

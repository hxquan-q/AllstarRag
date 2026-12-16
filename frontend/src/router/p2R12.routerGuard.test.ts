/**
 * P2 fix_round 12 前端红阶段（R12-A，F1 / F2）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F1（router/index.ts:399-407）：`/auth/me` 已明确投影 single_tenant=false 时，
 *   `allowAdminSystemSettings` 仍继续读旧能力缓存 true，把没有空间成员的
 *   多空间管理员放进 409 设置页。期望：先尊重权威投影，未知（未投影）才用
 *   能力接口。
 *
 * F2（router/index.ts:444）：用户已有有效空间（hasValidTenant=true）时，守卫
 *   仍 await `allowAdminSystemSettings` 的能力请求（未加载时最长白等 30s）。
 *   期望：有有效空间时跳过/缩短能力等待，导航不得被一次能力请求拖住。
 *
 * 预期红（当前 HEAD=d613d26f5）：F1 放行、F2 导航被挂起；守卫例预期绿。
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
  capability?: {
    loaded: boolean
    singleTenant: boolean
    refreshResolvesTo?: boolean
    /** 能力请求多久才返回（毫秒）；用于验证“有有效空间时不得被它拖住”。 */
    refreshDelayMs?: number
  }
}

function authStore(overrides: Record<string, unknown> = {}) {
  return {
    isLoggedIn: true,
    hasValidTenant: false,
    isSystemAdmin: false,
    canAccessAllTenants: false,
    memberships: [],
    singleTenant: false,
    singleTenantProjected: false,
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
      const delay = options.capability?.refreshDelayMs
      if (delay && delay > 0) {
        await new Promise<void>(resolve => setTimeout(resolve, delay))
      }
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
      getItem: () => null,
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

// F1-1（预期红）：/auth/me 已明确投影多空间（false），能力缓存仍是旧 true
// 时，不得放无空间成员的管理员进入 409 设置页。
test('F1-1 权威投影明确 false 时不再采信旧能力缓存 true', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: false,
      singleTenant: false,
      singleTenantProjected: true,
    }),
    capability: { loaded: false, singleTenant: false, refreshResolvesTo: true },
  })
  const nextArg = await navigate(SYSTEM_SETTINGS)
  assert.equal(nextArg, '/onboarding/workspace',
    `权威投影已明确多空间时能力接口不得反向放行（否则进入 Settings 后 403），实际 next=${JSON.stringify(nextArg)}`)
})

// F1-2（守卫，预期绿）：未投影（模式未知）时仍沿用能力投影（冷启动兜底）。
test('F1 守卫：模式未知时能力投影确认单租户可放行', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: false,
      singleTenant: false,
      singleTenantProjected: false,
    }),
    capability: { loaded: false, singleTenant: false, refreshResolvesTo: true },
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), undefined,
    '模式未知时能力投影确认开启应继续放行（保留 F-M2 冷启动兜底）')
})

// F1-3（守卫，预期绿）：权威投影 true 直接放行，不依赖能力接口。
test('F1 守卫：权威投影 true 直接放行', async () => {
  const { navigate, capabilityState } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: false,
      singleTenant: true,
      singleTenantProjected: true,
    }),
    capability: { loaded: false, singleTenant: false },
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), undefined)
  assert.equal(capabilityState.refreshCalls, 0, '已确认单租户时不应再请求能力接口')
})

// F2-1（预期红）：已有有效空间时，导航不得被未加载的能力请求拖住。
test('F2-1 有有效空间时跳过/缩短能力等待', async () => {
  const { navigate, capabilityState } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: true,
      singleTenant: false,
      singleTenantProjected: false,
    }),
    // 能力请求 600ms 才返回，模拟冷启动下的慢请求；有空间时守卫不应等它。
    capability: { loaded: false, singleTenant: false, refreshDelayMs: 600 },
  })
  const nav = navigate(SYSTEM_SETTINGS)
  const raced = await Promise.race([
    nav.then(value => ({ settled: true as const, value })),
    new Promise<{ settled: false }>(resolve => setTimeout(() => resolve({ settled: false }), 250)),
  ])
  assert.equal(raced.settled, true,
    `已有有效空间时导航仍被能力请求挂起（可能白等 30s）；refreshCalls=${capabilityState.refreshCalls}`)
})

// F2-2（守卫，预期绿）：没有有效空间时仍走能力兜底（有界等待后可放行）。
test('F2 守卫：无有效空间时能力投影确认单租户仍可放行', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: false,
      singleTenant: false,
      singleTenantProjected: false,
    }),
    capability: { loaded: false, singleTenant: false, refreshResolvesTo: true },
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), undefined,
    '无有效空间且模式未知时必须保留能力投影兜底')
})

// L1 / R12-R3（预期红）：isAdminSystemSettingsPath 必须只认系统管理员；
// 仅 canAccessAllTenants 的非系统管理员不得走无成员豁免。
test('L1-1 仅 canAccessAllTenants 的非系统管理员不得走系统设置豁免', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: false,
      canAccessAllTenants: true,
      hasValidTenant: false,
      singleTenant: true,
      singleTenantProjected: true,
    }),
  })
  const nextArg = await navigate(SYSTEM_SETTINGS)
  assert.equal(nextArg, '/onboarding/workspace',
    `仅 canAccessAllTenants 不能走豁免（后端 E3 只认系统管理员）；实际 next=${JSON.stringify(nextArg)}`)
})

// L1 守卫（预期绿）：真正的系统管理员仍可通过豁免到达系统设置。
test('L1 守卫：系统管理员仍可走系统设置豁免', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: false,
      hasValidTenant: false,
      singleTenant: true,
      singleTenantProjected: true,
    }),
  })
  assert.equal(await navigate(SYSTEM_SETTINGS), undefined,
    '系统管理员无成员时仍应被放行到系统设置')
})

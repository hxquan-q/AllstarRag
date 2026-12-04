/**
 * P2 外部合并修复轮红阶段（fix_round 9，M1-FE / L-F1）：
 *
 * M1-FE-1：单租户下「系统管理员 + 无默认空间成员」被送到引导页后，
 *   引导页会立刻自动 replace 到设置页；设置页关闭固定 push 知识库，主守卫
 *   又因无有效空间送回引导页 → 无限循环，退出登录与查看邀请都点不到。
 *   期望：有待接受邀请时不得自动跳转；同一会话内自动跳转最多一次。
 *
 * M1-FE-2：`router/index.ts` 的 D3 豁免（无成员系统管理员可直达
 *   `settings?section=system-global`）必须加 `singleTenant` 条件。外壳关闭时
 *   应维持旧多空间行为（送回 onboarding），否则后端 E3 窄放行会 409。
 *
 * 预期红（当前 HEAD）：引导页无条件自动跳；D3 豁免不看 singleTenant。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import * as vue from 'vue'
import ts from 'typescript'
import { fixture, flush } from '../test-utils/vueFixture.ts'

const ONBOARDING = new URL('../views/auth/WorkspaceOnboarding.vue', import.meta.url)

/** localStorage + sessionStorage 共用的内存存储：模拟同一标签页跨挂载。 */
function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function onboardingAuth(overrides: Record<string, unknown> = {}) {
  const base = {
    singleTenant: true,
    canCreateTenant: false,
    accessRevoked: false,
    pendingInvitationCount: 0,
    hasValidTenant: false,
    isSystemAdmin: false,
    canAccessAllTenants: false,
    memberships: [],
    refreshFromAuthMe: async () => true,
    fetchPendingInvitationCount: async () => {},
    logout() {},
  }
  const merged: Record<string, unknown> = { ...base, ...overrides }
  merged.user = {
    id: 'p2-ext-m1f',
    is_system_admin: merged.isSystemAdmin === true,
    can_access_all_tenants: merged.canAccessAllTenants === true,
  }
  return vue.reactive(merged)
}

function onboardingDeps(auth: unknown, replaces: string[], logoutCalls: { count: number }) {
  return {
    'vue-router': {
      useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }),
    },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/auth': { logout: async () => { logoutCalls.count += 1 } },
  }
}

function settingsRedirects(replaces: string[]): string[] {
  return replaces.filter(path => path.startsWith('/platform/settings'))
}

// M1F-1（预期红）：有待接受邀请的系统管理员必须留在引导页，才能点「查看邀请」。
test('M1F-1 有待接受邀请的无空间系统管理员不得自动跳设置页', async t => {
  const storage = makeStorage()
  const f = fixture(t, storage)
  const replaces: string[] = []
  const logoutCalls = { count: 0 }
  const auth = onboardingAuth({
    isSystemAdmin: true,
    canAccessAllTenants: true,
    pendingInvitationCount: 2,
  })
  f.component(ONBOARDING, onboardingDeps(auth, replaces, logoutCalls))
  await flush()
  await flush()
  await flush()

  assert.deepEqual(settingsRedirects(replaces), [],
    `有待接受邀请时必须留在引导页（退出登录/查看邀请可点），实际 replaces=${JSON.stringify(replaces)}`)
})

// M1F-2（预期红）：模拟「引导页→设置页→关闭→知识库→守卫→引导页」回环，
// 第二次到达引导页不得再次自动跳设置（同一会话最多一次）。
test('M1F-2 同一会话内自动跳设置最多一次，不形成回环', async t => {
  const storage = makeStorage()
  const f = fixture(t, storage)
  const replaces: string[] = []
  const logoutCalls = { count: 0 }
  const auth = onboardingAuth({ isSystemAdmin: true, canAccessAllTenants: true })

  // 第一次到达：允许一次自动跳转（既有 C10-2 行为）。
  f.component(ONBOARDING, onboardingDeps(auth, replaces, logoutCalls))
  await flush()
  await flush()
  await flush()

  // 设置页关闭（system-global 固定 push 知识库）后主守卫送回引导页 → 第二次到达。
  f.component(ONBOARDING, onboardingDeps(auth, replaces, logoutCalls))
  await flush()
  await flush()
  await flush()

  const redirects = settingsRedirects(replaces)
  assert.ok(redirects.length <= 1,
    `同一会话内自动跳设置最多一次，实际 ${redirects.length} 次：replaces=${JSON.stringify(replaces)}`)
})

// M1F-3（守卫，预期绿）：引导页的退出登录入口仍可用。
test('M1F-3 无空间系统管理员仍可退出登录', async t => {
  const storage = makeStorage()
  const f = fixture(t, storage)
  const replaces: string[] = []
  const logoutCalls = { count: 0 }
  const auth = onboardingAuth({
    isSystemAdmin: true,
    canAccessAllTenants: true,
    pendingInvitationCount: 1,
  })
  const { vm } = f.component(ONBOARDING, onboardingDeps(auth, replaces, logoutCalls))
  await flush()
  await flush()

  assert.equal(typeof (vm as { handleLogout?: unknown }).handleLogout, 'function',
    '引导页必须保留退出登录入口')
  await (vm as { handleLogout: () => Promise<void> }).handleLogout()
  assert.equal(logoutCalls.count, 1, '点击退出登录必须真正调用登出接口')
  assert.ok(replaces.includes('/login'),
    `退出登录后必须回到登录页，实际 replaces=${JSON.stringify(replaces)}`)
})

// ---------------------------------------------------------------------------
// D3 豁免的 singleTenant 条件（直接执行 router/index.ts 的主守卫）。
// ---------------------------------------------------------------------------

const SOURCE = readFileSync(new URL('./index.ts', import.meta.url), 'utf8')
  .replace('import.meta.env.BASE_URL', JSON.stringify('/'))
  .replace(/import\.meta\.env\.DEV/g, 'false')

interface GuardOptions {
  auth?: Record<string, unknown>
  storedToken?: string
}

function indexAuthStore(overrides: Record<string, unknown> = {}) {
  return {
    isLoggedIn: true,
    hasValidTenant: false,
    isSystemAdmin: false,
    canAccessAllTenants: false,
    memberships: [],
    singleTenant: true,
    currentTenantRole: '',
    isLiteMode: false,
    token: 'token',
    refreshFromAuthMe: async () => true,
    ...overrides,
  }
}

function loadIndexGuard(options: GuardOptions = {}) {
  const auth = options.auth ?? indexAuthStore()
  const storedToken = options.storedToken ?? null
  const beforeEach: Array<(to: any, from: any, next: (arg?: unknown) => void) => unknown> = []
  const router = {
    beforeEach(fn: (to: any, from: any, next: (arg?: unknown) => void) => unknown) {
      beforeEach.push(fn)
    },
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
      getItem: (key: string) => (key === 'weknora_token' ? storedToken : null),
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
        // R10 F-M2：router 可能为窄路径解析未知外壳状态；默认给「已确认关闭」，
        // 保持本文件原有的 multi-tenant 期望。
        case '@/stores/capabilities':
          return {
            useCapabilitiesStore: () => ({
              loaded: true,
              singleTenant: false,
              refresh: async () => {},
            }),
          }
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
  return { navigate }
}

const SETTINGS_TARGET = {
  path: '/platform/settings',
  name: 'settings',
  query: { section: 'system-global' },
}

// M1F-4（预期红）：外壳关闭时无空间系统管理员访问系统设置必须仍回引导页。
test('M1F-4 singleTenant=false 时 D3 豁免不生效', async () => {
  const { navigate } = loadIndexGuard({
    auth: indexAuthStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      singleTenant: false,
      memberships: [],
    }),
  })
  const nextArg = await navigate(SETTINGS_TARGET)
  assert.equal(nextArg, '/onboarding/workspace',
    `外壳关闭时必须维持旧行为（送 onboarding），实际 next=${JSON.stringify(nextArg)}`)
})

// M1F-5（预期红）：恢复会话分支同样不得在外壳关闭时豁免。
test('M1F-5 恢复会话的 D3 豁免同样要求 singleTenant', async () => {
  const auth = indexAuthStore({ isLoggedIn: false, singleTenant: false, memberships: [] })
  auth.refreshFromAuthMe = async () => {
    auth.isLoggedIn = true
    auth.isSystemAdmin = true
    auth.canAccessAllTenants = true
    auth.hasValidTenant = false
    auth.memberships = []
    return true
  }
  const { navigate } = loadIndexGuard({ auth, storedToken: 'restored-token' })
  const nextArg = await navigate({
    ...SETTINGS_TARGET,
    fullPath: '/platform/settings?section=system-global',
  })
  assert.equal(nextArg, '/onboarding/workspace',
    `恢复会话分支在外壳关闭时不得豁免，实际 next=${JSON.stringify(nextArg)}`)
})

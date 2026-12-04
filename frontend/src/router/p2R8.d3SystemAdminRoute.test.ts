/**
 * P2 R8 复审补修红阶段（D3，Codex P2-R8-REVIEW-1201 业务轴 C10）：
 * 无成员记录的系统管理员必须能真正到达 `/platform/settings?section=system-global`，
 * 不能被 `requiresTenant` 守卫送回 `/onboarding/workspace`；普通受限用户仍留在
 * 邀请引导页。
 *
 * 预期红：当前守卫只看 `hasValidTenant`，系统管理员（memberships 为空）
 * 在拿到设置页导航时会被 421 行直接送回 onboarding。
 * 守卫：普通受限用户 / 非系统设置路径保持原重定向。
 */

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'

const SOURCE = readFileSync(new URL('./index.ts', import.meta.url), 'utf8')
  // node:vm 里没有 Vite 的 import.meta.env；替换路由 history 基础路径与 DEV 分支。
  .replace('import.meta.env.BASE_URL', JSON.stringify('/'))
  .replace(/import\.meta\.env\.DEV/g, 'false')

interface GuardOptions {
  auth?: Record<string, unknown>
  /** 非空时 localStorage 的 weknora_token 返回该值，用于触发恢复会话分支。 */
  storedToken?: string
}

interface GuardHarness {
  navigate: (to: Record<string, unknown>) => Promise<unknown>
}

function authStore(overrides: Record<string, unknown> = {}) {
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

function loadIndexGuard(options: GuardOptions = {}): GuardHarness {
  const auth = options.auth ?? authStore()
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
          return {
            createRouter: () => router,
            createWebHistory: () => ({}),
          }
        case 'vue':
          return { defineComponent: (options: unknown) => options }
        case '@/stores/auth':
          return { useAuthStore: () => auth }
        // R10 F-M2：router 可能为窄路径解析未知外壳状态；这里保持本文件的
        // 原语义（auth.singleTenant 为权威）。
        case '@/stores/capabilities':
          return {
            useCapabilitiesStore: () => ({
              loaded: true,
              singleTenant: (auth.singleTenant as boolean) === true,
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
          return {
            autoSetup: async () => ({ success: false }),
            userInfoFromApi: () => null,
          }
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

const SYSTEM_SETTINGS = '/platform/settings?section=system-global'

// D3-1（预期红）：系统管理员无成员 → 允许进入系统设置页。
test('D3-1 无成员系统管理员可到达系统设置页', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: true, canAccessAllTenants: true, memberships: [] }),
  })
  const nextArg = await navigate({
    path: '/platform/settings',
    name: 'settings',
    query: { section: 'system-global' },
  })
  assert.equal(nextArg, undefined,
    `系统管理员不得被送回 onboarding；目标 ${SYSTEM_SETTINGS}，实际 next=${JSON.stringify(nextArg)}`)
})

// D3-2（守卫）：普通受限用户仍留在邀请引导页。
test('D3-2 普通受限用户仍被送往邀请引导页', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: false, canAccessAllTenants: false, memberships: [] }),
  })
  const nextArg = await navigate({
    path: '/platform/settings',
    name: 'settings',
    query: { section: 'system-global' },
  })
  assert.equal(nextArg, '/onboarding/workspace',
    '普通受限用户没有成员记录时必须留在邀请引导页')
})

// D3-3（守卫）：同一管理员访问其他需要租户的页面不享受豁免。
test('D3-3 系统管理员访问非系统设置页仍回 onboarding', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({ isSystemAdmin: true, canAccessAllTenants: true, memberships: [] }),
  })
  const nextArg = await navigate({ path: '/platform/knowledge-bases' })
  assert.equal(nextArg, '/onboarding/workspace',
    '只对约定的系统设置路径生效，不能放开所有 requiresTenant 页面')
})

// D3-4（守卫）：已有有效空间时系统设置页正常放行（不触发 onboarding）。
test('D3-4 有成员的系统管理员访问系统设置页正常放行', async () => {
  const { navigate } = loadIndexGuard({
    auth: authStore({
      isSystemAdmin: true,
      canAccessAllTenants: true,
      hasValidTenant: true,
      memberships: [{ tenant_id: 10024, role: 'admin' }],
    }),
  })
  const nextArg = await navigate({
    path: '/platform/settings',
    name: 'settings',
    query: { section: 'system-global' },
  })
  assert.equal(nextArg, undefined)
})

// E3 恢复会话分支：isLoggedIn=false 时守卫会先 hydrateSessionFromToken；
// 恢复出的系统管理员 memberships 为空，导航系统设置页当前被送
// /onboarding/workspace（D3 豁免在恢复分支之后，走不到）。
const SETTINGS_FULL_PATH = '/platform/settings?section=system-global'

// E3-R1（预期红）：无成员系统管理员通过 token 恢复会话后，可到达系统设置页。
test('E3-R1 恢复会话的无成员系统管理员可到达系统设置页', async () => {
  const auth = authStore({ isLoggedIn: false, memberships: [] })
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
    path: '/platform/settings',
    name: 'settings',
    query: { section: 'system-global' },
    fullPath: SETTINGS_FULL_PATH,
  })
  assert.notEqual(nextArg, '/onboarding/workspace',
    `恢复会话的系统管理员不得被送回 onboarding；目标 ${SETTINGS_FULL_PATH}，实际 next=${JSON.stringify(nextArg)}`)
  assert.notEqual(nextArg, '/login', 'token 恢复成功后不得再被送回登录页')
})

// E3-R2（守卫）：同一恢复场景下的普通受限用户仍送邀请引导页。
test('E3-R2 恢复会话的普通受限用户仍被送往邀请引导页', async () => {
  const auth = authStore({ isLoggedIn: false, memberships: [] })
  auth.refreshFromAuthMe = async () => {
    auth.isLoggedIn = true
    auth.isSystemAdmin = false
    auth.canAccessAllTenants = false
    auth.hasValidTenant = false
    auth.memberships = []
    return true
  }
  const { navigate } = loadIndexGuard({ auth, storedToken: 'restored-token' })

  const nextArg = await navigate({
    path: '/platform/settings',
    name: 'settings',
    query: { section: 'system-global' },
    fullPath: SETTINGS_FULL_PATH,
  })
  assert.equal(nextArg, '/onboarding/workspace',
    '恢复会话的普通受限用户没有成员记录时必须留在邀请引导页')
})

// E3-R3（守卫）：恢复会话的系统管理员访问其他 requiresTenant 页面仍回 onboarding。
test('E3-R3 恢复会话的系统管理员访问非系统设置页仍回 onboarding', async () => {
  const auth = authStore({ isLoggedIn: false, memberships: [] })
  auth.refreshFromAuthMe = async () => {
    auth.isLoggedIn = true
    auth.isSystemAdmin = true
    auth.canAccessAllTenants = true
    auth.hasValidTenant = false
    auth.memberships = []
    return true
  }
  const { navigate } = loadIndexGuard({ auth, storedToken: 'restored-token' })

  const nextArg = await navigate({ path: '/platform/knowledge-bases' })
  assert.equal(nextArg, '/onboarding/workspace',
    '恢复分支只对约定的系统设置路径豁免，不能放开所有 requiresTenant 页面')
})

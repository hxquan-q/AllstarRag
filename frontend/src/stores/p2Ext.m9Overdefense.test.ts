/**
 * P2 外部合并修复轮红阶段（fix_round 9，M9）：过度防御清理的行为契约。
 *
 * 生产代码里有只为「不存在的数据形态 / 测试夹具」服务的分支（logic-frontend.md M4）：
 * (a) `stores/auth.ts` 按 memberships.status 过滤——后端 memberships 无 status 字段，
 *     只返回 active 行；
 * (b) `/auth/me` 与 `App.vue` 读 `capabilities.single_tenant` 的回落——后端
 *     `/auth/me` 的 capabilities 没有该字段，权威值在顶层；
 * (c) `singleTenantGuard.ts` 的 `isLoggedIn === false` 特殊分支——为旧测试/未水合替身写的；
 * (d) `stores/auth.ts` 把 tenant.id 改写成数字并用 `as unknown as` 绕开类型。
 *
 * 期望：不存在的形态不被特殊放行/丢弃；能力失败时兜底来源是已确认的
 * `authStore.singleTenant`；归一时保留快照原类型。
 *
 * 预期红（当前 HEAD）：(a)(b)(c)(d) 均存在。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { runInNewContext } from 'node:vm'
import * as vue from 'vue'
import * as pinia from 'pinia'
import ts from 'typescript'
import * as hiddenRoutes from '../router/singleTenantHiddenRoutes.ts'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_SOURCE = readFileSync(AUTH_STORE, 'utf8')
const APP_SOURCE = readFileSync(new URL('../App.vue', import.meta.url), 'utf8')
const GUARD_SOURCE = readFileSync(new URL('../router/singleTenantGuard.ts', import.meta.url), 'utf8')

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

interface AuthStoreOptions {
  getCurrentUser?: () => Promise<unknown>
}

function loadAuthStore(t: TestContext, options: AuthStoreOptions = {}, storage = makeStorage()) {
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(AUTH_SOURCE, {
    vue,
    pinia,
    '@/api/auth': {
      userInfoFromApi: (u: unknown) => u,
      getCurrentUser: options.getCurrentUser ?? (async () => ({ success: false })),
    },
    '@/stores/authPersistence': { persistLoginResponseToStore() {} },
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
    '@/composables/useFont': { reloadFontFromStorage() {} },
    '@/composables/useTheme': { reloadThemeFromStorage() {} },
    '@/composables/preferenceStorage': { resetMigrationLatch() {} },
    '@/api/agent': { BUILTIN_QUICK_ANSWER_ID: 'builtin-quick-answer' },
    '@/api/tenant/invitations': {
      getMyPendingInvitationCount: async () => ({ success: true, data: { pending_count: 0 } }),
    },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/editorResources': { useEditorResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/organization': { useOrganizationStore: () => ({ clearState() {} }) },
    '@/stores/sequencedRefresh': {
      createSequencedRefresh: (fn: (isCurrent: () => boolean) => Promise<unknown>) => ({
        refresh: () => Promise.resolve(fn(() => true)),
        share: () => Promise.resolve(fn(() => true)),
        invalidate() {},
      }),
    },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ refresh: () => {}, reset() {} }),
    },
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  const store: any = useAuthStore()
  t.after(() => store.$dispose())
  return { store }
}

// M9-1（预期红）：/auth/me 的 capabilities.single_tenant 回落不再生效。
test('M9-1 /auth/me 只认顶层 single_tenant，不读 capabilities 回落', async t => {
  const { store } = loadAuthStore(t, {
    getCurrentUser: async () => ({
      success: true,
      data: {
        user: {
          id: 'p2-ext-m9a',
          username: 'p2-ext-m9a',
          email: 'm9a@example.com',
          tenant_id: 10024,
          is_active: true,
          created_at: '2026-01-01T00:00:00Z',
          updated_at: '2026-01-01T00:00:00Z',
        },
        tenant: { id: 10024, name: '主系统' },
        memberships: [
          { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
        ],
        // 后端 /auth/me 的 capabilities 实际没有 single_tenant；顶层也缺失。
        capabilities: { single_tenant: true },
      },
    }),
  })
  store.setSingleTenant(false)

  const applied = await store.refreshFromAuthMe()
  assert.equal(applied, true, '前置：/auth/me 应用成功')
  assert.equal(store.singleTenant, false,
    `不存在的 capabilities.single_tenant 形态不得被特殊识别，实际=${store.singleTenant}`)
})

// M9-2（预期红，静态）：auth.ts 不再按不存在的 memberships.status 过滤。
test('M9-2 auth.ts 不再按 memberships.status 过滤', () => {
  assert.ok(!/entry\.status\s*===\s*'active'/.test(AUTH_SOURCE),
    'auth.ts 仍存在 entry.status === \'active\' 的过滤分支（后端无该字段）')
  assert.ok(!/status\?:\s*string/.test(AUTH_SOURCE),
    'auth.ts 的成员类型仍声明 status?: string（不存在的投影字段）')
})

// M9-3（预期红，静态）：App.vue 不再读 capabilities.single_tenant 回落。
test('M9-3 App.vue 不读 capabilities.single_tenant 回落', () => {
  assert.ok(!/capabilities\?\.\s*single_tenant/.test(APP_SOURCE),
    'App.vue 仍读 capabilities?.single_tenant 回落（后端 /auth/me capabilities 无此字段）')
})

// M9-4（预期红）：守卫对未水合（isLoggedIn undefined）按未登录处理，直接放行，
// 不再 await 能力后把隐藏深链重定向。
test('M9-4 守卫未水合时按未登录放行', async () => {
  const state = { refreshCalls: 0, landingCalls: 0, singleTenant: true }
  const authStore = { isLoggedIn: undefined, singleTenant: true }
  const capabilitiesStore = {
    get singleTenant() { return state.singleTenant },
    async refresh() { state.refreshCalls += 1 },
  }
  const exports: any = {}
  const compiled = ts.transpileModule(GUARD_SOURCE, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  runInNewContext(compiled, {
    exports,
    console,
    require(name: string) {
      if (name === '@/stores/auth') return { useAuthStore: () => authStore }
      if (name === '@/stores/capabilities') return { useCapabilitiesStore: () => capabilitiesStore }
      if (name === '@/config/customerAccess') {
        return {
          defaultLandingPath: (_auth: unknown, fallback: string) => {
            state.landingCalls += 1
            return `/landing?from=${fallback}`
          },
        }
      }
      if (name === './singleTenantHiddenRoutes') return hiddenRoutes
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })
  let handler: any = null
  exports.installSingleTenantRouteGuard({ beforeEach(fn: unknown) { handler = fn } })
  assert.equal(typeof handler, 'function')

  let nextArg: unknown = '__not-called__'
  await handler({ path: '/join', query: {} }, { path: '/previous' }, (arg?: unknown) => { nextArg = arg })

  assert.equal(nextArg, undefined,
    `未水合时必须交给鉴权守卫放行，实际 next=${JSON.stringify(nextArg)}`)
  assert.equal(state.refreshCalls, 0, '未水合时不应先刷新能力再重定向')
})

// M9-5（预期红）：归一保留 tenant 快照 id 原类型，不再用 as unknown as 改写。
test('M9-5 归一时保留 tenant 快照 id 原类型', t => {
  const { store } = loadAuthStore(t)
  store.setSingleTenant(true)
  store.setUser({ id: 'p2-ext-m9e', username: 'p2-ext-m9e', email: 'm9e@example.com', tenant_id: 10024 })
  store.setTenant({
    id: '10024',
    name: '主系统',
    owner_id: 'p2-ext-m9e',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  } as any)

  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  assert.equal(typeof store.tenant?.id, 'string',
    `归一不得把快照 id 改写成数字，实际 type=${typeof store.tenant?.id} value=${store.tenant?.id}`)
  assert.equal(String(store.tenant?.id), '10024', '快照 id 内容必须保留')
})

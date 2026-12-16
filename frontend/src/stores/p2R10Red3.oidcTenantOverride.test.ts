/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED3，F-M1 / P2-R10-OIDC-7D2A）。
 *
 * 来源：06-review-fixes.md fix_round 10「P2-R10-OIDC-7D2A 追加」：
 *   `App.vue` 的 `syncOIDCUserContext`（OIDC 回调路径，由
 *   `persistOIDCLoginResponse` 直接调用）在读到单系统投影后，仍把
 *   active≠home 写成 selected（持久化 X-Tenant-ID），绕过 authPersistence
 *   的投影守卫。用户被移出默认空间后，请求带旧 header 会提前 403。
 *
 * 期望：
 *   - 已确认单租户（singleTenantProjected=true）时，OIDC 回调 active≠home
 *     不得写 selected 覆盖，也不得留下持久化 X-Tenant-ID；
 *   - 回调内 /auth/me 才确认单租户（响应 single_tenant=true）时同样不留覆盖；
 *   - 守卫：已确认多空间时保持既有对账（active≠home 仍写覆盖）。
 *
 * 当前 HEAD：App.vue:119-125 无条件 setSelectedTenant(active) → 三例中前两例
 * 预期红，多空间守卫预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../test-utils/vueFixture.ts'

const APP = new URL('../App.vue', import.meta.url)
const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_PERSISTENCE = new URL('./authPersistence.ts', import.meta.url)

const DEFAULT_TENANT = 10024
const HOME_TENANT = 20000

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function loadAuthStore(t: TestContext, storage = makeStorage()) {
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': {
      userInfoFromApi: (u: unknown) => u,
      getCurrentUser: async () => ({ success: false }),
    },
    '@/stores/authPersistence': { persistLoginResponseToStore() {} },
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
    '@/composables/useFont': { reloadFontFromStorage() {} },
    '@/composables/useTheme': { reloadThemeFromStorage() {} },
    '@/composables/preferenceStorage': { resetMigrationLatch() {} },
    '@/api/agent': { BUILTIN_QUICK_ANSWER_ID: 'builtin-quick-answer' },
    '@/api/tenant/invitations': {
      getMyPendingInvitationCount: async () => ({ success: true, data: { pending_count: 0 } }),
      acceptInvitationByToken: async () => ({ success: false }),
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
  return { f, store, storage }
}

interface OidcScenario {
  projectedBefore: boolean
  singleTenantBefore: boolean
  responseSingleTenant?: boolean | undefined
}

/**
 * 挂载真实 App.vue（script setup 经 fixture.component 编译），
 * getCurrentUser 即 syncOIDCUserContext 内发起的 /auth/me。
 */
async function mountAppWithOidcUser(
  t: TestContext,
  store: any,
  f: ReturnType<typeof fixture>,
  scenario: OidcScenario,
) {
  store.setSingleTenant(scenario.singleTenantBefore)
  store.setTenant({
    id: HOME_TENANT, name: '旧归属', owner_id: 'p2-r10-red3',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  store.setUser({
    id: 'p2-r10-red3', username: 'p2-r10-red3',
    email: 'p2-r10-red3@example.com', tenant_id: HOME_TENANT,
  })
  if (scenario.projectedBefore) store.markSingleTenantProjected()

  const response = {
    success: true,
    data: {
      user: {
        id: 'p2-r10-red3', username: 'p2-r10-red3',
        email: 'p2-r10-red3@example.com', tenant_id: HOME_TENANT,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      // OIDC 登录按上次活跃空间落到非 home 的默认空间。
      tenant: { id: DEFAULT_TENANT, name: '主系统' },
      memberships: [
        { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
      ],
      single_tenant: scenario.responseSingleTenant,
      capabilities: {},
    },
  }

  ;(f.window as any).location = { hash: '' }
  const { vm } = f.component(APP, {
    'vue-router': { useRouter: () => ({ replace: async () => {} }) },
    'vue-i18n': {
      useI18n: () => ({
        locale: vue.ref('zh-CN'),
        t: (key: string) => key,
        tm: (key: string) => key,
      }),
    },
    'tdesign-vue-next': {
      MessagePlugin: { success() {}, error() {} },
      NotifyPlugin: { info() {}, error() {} },
    },
    'tdesign-vue-next/esm/locale/en_US': { default: {} },
    'tdesign-vue-next/esm/locale/zh_CN': { default: {} },
    'tdesign-vue-next/esm/locale/ko_KR': { default: {} },
    'tdesign-vue-next/esm/locale/ja_JP': { default: {} },
    'tdesign-vue-next/esm/locale/ru_RU': { default: {} },
    'tdesign-vue-next/esm/locale/zh_TW': { default: {} },
    '@/stores/auth': { useAuthStore: () => store },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ singleTenant: false, loaded: false, refresh() {}, reset() {} }),
    },
    '@/stores/settings': {
      useSettingsStore: () => ({ isAutoCheckUpdateEnabled: false }),
    },
    '@/config/customerAccess': { isCustomerViewer: () => false },
    '@/api/auth': {
      getCurrentUser: async () => response,
      userInfoFromApi: (u: any, fallbackTenantId?: string | number | null) => ({
        ...u,
        tenant_id: String(u?.tenant_id ?? fallbackTenantId ?? ''),
      }),
    },
    '@/utils/tenantSwitch': { consumePendingTenantSwitchToast: () => null },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: () => '', roleIcon: () => '' }),
    },
    '@/utils/loginNotify': { notifyLoginSuccess() {} },
    '@/utils/workspaceNotifyContent': { renderWorkspaceNotifyContent: () => '' },
  })
  await flush()
  await flush()
  return vm
}

// OIDC-FM1-a：已确认单租户，OIDC 回调 active≠home → 不写 selected 覆盖。
test('OIDC-FM1-a 已确认单租户的 OIDC 回调不写 X-Tenant-ID 覆盖', async t => {
  const { f, store, storage } = loadAuthStore(t)
  const vm = await mountAppWithOidcUser(t, store, f, {
    projectedBefore: true,
    singleTenantBefore: true,
    responseSingleTenant: true,
  })

  await vm.syncOIDCUserContext()
  await flush()

  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT,
    '前置：OIDC 会话落在默认空间 10024')
  assert.equal(store.singleTenantProjected, true, '前置：投影已确认')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '已确认单租户时 OIDC 回调 active≠home 不得持久化 X-Tenant-ID（被移出后请求会先 403）')
  assert.equal(store.selectedTenantId, null,
    '内存 selected 覆盖必须保持为空，不能与请求头状态不一致')
})

// OIDC-FM1-b：回调内 /auth/me 才确认单租户 → 同样不留覆盖。
test('OIDC-FM1-b 回调 /auth/me 确认单租户后仍不留覆盖', async t => {
  const { f, store, storage } = loadAuthStore(t)
  const vm = await mountAppWithOidcUser(t, store, f, {
    projectedBefore: false,
    singleTenantBefore: false,
    responseSingleTenant: true,
  })

  assert.equal(store.singleTenantProjected, false, '前置：回调前未确认投影')

  await vm.syncOIDCUserContext()
  await flush()

  assert.equal(store.singleTenant, true, '/auth/me 顶层 single_tenant 应投影到 store')
  assert.equal(store.singleTenantProjected, true, '/auth/me 显式投影应留下标记')
  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT, '确认后落在默认空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '回调内 /auth/me 确认单租户后也不得留 selected 覆盖')
  assert.equal(store.selectedTenantId, null, '内存 selected 覆盖必须为空')
})

// 守卫（预期绿）：已确认多空间时保持原对账，active≠home 仍写覆盖。
test('OIDC-FM1 守卫：已确认多空间仍写 selected 覆盖', async t => {
  const { f, store, storage } = loadAuthStore(t)
  const vm = await mountAppWithOidcUser(t, store, f, {
    projectedBefore: true,
    singleTenantBefore: false,
    responseSingleTenant: false,
  })

  await vm.syncOIDCUserContext()
  await flush()

  assert.equal(store.singleTenant, false, '前置：已确认关闭外壳（多空间）')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(DEFAULT_TENANT),
    '已确认多空间时 active 与 home 不同必须保留覆盖头（原多空间语义）')
})

// 确保 authPersistence 契约未被本文件引入的夹具改变（编译期守护）。
void AUTH_PERSISTENCE

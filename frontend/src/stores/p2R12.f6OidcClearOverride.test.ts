/**
 * P2 fix_round 12 前端红阶段（R12-A，F6）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F6（App.vue:120-121）：OIDC 回调 `syncOIDCUserContext` 在第一次
 *   `getCurrentUser()` 之后才收口 selected 覆盖。若浏览器还留着上一个会话的
 *   X-Tenant-ID 覆盖，请求拦截器会把旧 header 带给新 OIDC token：
 *   `/auth/me` 可能先 403，或解析到旧空间而不是新 JWT 指向的空间。
 *   期望：回调入口在首次 `/auth/me` 之前先清旧 selected / X-Tenant-ID 覆盖，
 *   再用响应做对账。
 *
 * 预期红（当前 HEAD=d613d26f5）：首个 /auth/me 请求发出时旧覆盖仍在；守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../test-utils/vueFixture.ts'

const APP = new URL('../App.vue', import.meta.url)
const AUTH_STORE = new URL('./auth.ts', import.meta.url)

const HOME_TENANT = 20000
const DEFAULT_TENANT = 10024
const OLD_OVERRIDE = 30000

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
        hasInFlightRequest: () => false,
      }),
    },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ refresh() {}, reset() {} }),
    },
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  const store: any = useAuthStore()
  t.after(() => store.$dispose())
  return { f, store, storage }
}

interface Captured {
  memorySelected: number | null | undefined
  storageSelected: string | null | undefined
}

function mountApp(
  t: TestContext,
  f: ReturnType<typeof fixture>,
  store: any,
  storage: ReturnType<typeof makeStorage>,
  response: Record<string, unknown>,
  captured: Captured,
) {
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
      MessagePlugin: { success() {}, error() {}, warning() {} },
      NotifyPlugin: { info() {}, error() {}, success() {} },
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
      getCurrentUser: async () => {
        // 捕获首个身份请求发出时的覆盖状态：请求拦截器此刻会带 X-Tenant-ID。
        captured.memorySelected = store.selectedTenantId
        captured.storageSelected = storage.getItem('weknora_selected_tenant_id')
        return response
      },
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
  return vm
}

function oidcResponse(singleTenant: boolean) {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r12-f6', username: 'p2-r12-f6',
        email: 'p2-r12-f6@example.com', tenant_id: HOME_TENANT,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: DEFAULT_TENANT, name: '默认空间' },
      memberships: [
        { tenant_id: DEFAULT_TENANT, tenant_name: '默认空间', role: 'viewer' },
      ],
      single_tenant: singleTenant,
      capabilities: {},
    },
  }
}

// F6-1（预期红）：OIDC 回调首次 /auth/me 前必须清掉上一会话的 selected 覆盖。
test('F6-1 OIDC 回调首个 /auth/me 前清旧 selected 覆盖', async t => {
  const { f, store, storage } = loadAuthStore(t)
  store.setUser({
    id: 'p2-r12-f6', username: 'p2-r12-f6',
    email: 'p2-r12-f6@example.com', tenant_id: HOME_TENANT,
  })
  store.setTenant({
    id: HOME_TENANT, name: '归属空间', owner_id: 'p2-r12-f6',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  // 上一会话遗留的覆盖头。
  store.setSelectedTenant(OLD_OVERRIDE, '旧空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(OLD_OVERRIDE),
    '前置：旧覆盖已持久化')

  const captured: Captured = { memorySelected: undefined, storageSelected: undefined }
  const vm = mountApp(t, f, store, storage, oidcResponse(true), captured)
  await flush()
  await flush()

  await vm.syncOIDCUserContext()
  await flush()

  assert.equal(captured.memorySelected, null,
    `OIDC 回调首个 /auth/me 发出前必须先清旧 selected（否则请求会带旧 X-Tenant-ID），实际=${JSON.stringify(captured.memorySelected)}`)
  assert.equal(captured.storageSelected, null,
    '持久化的 X-Tenant-ID 也必须在首个身份请求前清掉')
})

// F6-2（守卫，预期绿）：回调后仍按响应做对账（多空间 active≠home 写覆盖）。
test('F6 守卫：OIDC 回调后仍按响应对账多空间覆盖', async t => {
  const { f, store, storage } = loadAuthStore(t)
  store.setUser({
    id: 'p2-r12-f6', username: 'p2-r12-f6',
    email: 'p2-r12-f6@example.com', tenant_id: HOME_TENANT,
  })
  store.setTenant({
    id: HOME_TENANT, name: '归属空间', owner_id: 'p2-r12-f6',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  const captured: Captured = { memorySelected: undefined, storageSelected: undefined }
  const vm = mountApp(t, f, store, storage, oidcResponse(false), captured)
  await flush()
  await flush()

  await vm.syncOIDCUserContext()
  await flush()

  assert.equal(store.singleTenant, false, '前置：回调确认多空间')
  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT,
    '回调后仍须按 /auth/me active 空间对账')
})

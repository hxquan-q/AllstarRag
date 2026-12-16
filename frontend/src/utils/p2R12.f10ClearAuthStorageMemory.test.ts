/**
 * P2 fix_round 12 前端红阶段（R12-A，F10）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F10（utils/authRefresh.ts:79-103）：登录页/embed 页刷新失败时
 *   `clearAuthStorage()` 只清持久化键（及归一 latch），不查内存 Pinia；
 *   `/login` 与 `/embed/` 又故意不重载页面，旧会话的 user/token/selected
 *   会残留到下一次登录。
 *   期望：登录页失效时同时清内存 store。
 *
 * 预期红（当前 HEAD=d613d26f5）：clearAuthStorage 后内存仍有 user/token/selected；
 * 守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('../stores/auth.ts', import.meta.url)
const AUTH_REFRESH = new URL('./authRefresh.ts', import.meta.url)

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
  return { store, f, storage }
}

function seedSession(store: any) {
  store.setUser({
    id: 'p2-r12-f10', username: 'p2-r12-f10',
    email: 'p2-r12-f10@example.com', tenant_id: 10024,
  })
  store.setToken('r12-f10-token')
  store.setRefreshToken('r12-f10-refresh')
  store.setTenant({
    id: 10024, name: '默认空间', owner_id: 'p2-r12-f10',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  store.setSelectedTenant(10024, '默认空间')
  store.setSingleTenant(true)
}

// F10-1（预期红）：会话失效清存储时必须同时清内存 store。
test('F10-1 clearAuthStorage 同时清内存 store', async t => {
  const { store, f, storage } = loadAuthStore(t)
  seedSession(store)
  assert.equal(store.isLoggedIn, true, '前置：内存会话有效')
  assert.equal(store.selectedTenantId, 10024, '前置：内存 selected 已设置')

  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {
    '@/stores/auth': { useAuthStore: () => store },
    '../stores/auth': { useAuthStore: () => store },
  })
  clearAuthStorage()
  await flush()
  await flush()

  assert.equal(store.user, null,
    '登录页失效只清存储会留下旧 user；/login 不重载页面，下一次登录会复用旧会话')
  assert.equal(store.token, '')
  assert.equal(store.tenant, null)
  assert.equal(store.selectedTenantId, null)
  assert.equal(store.singleTenant, false)
  assert.equal(storage.getItem('weknora_token'), null, '前置：持久化 token 已清理')
})

// F10-2（守卫，预期绿）：clearAuthStorage 仍清全部持久化认证键。
test('F10 守卫：clearAuthStorage 清持久化认证键', t => {
  const storage = makeStorage({
    weknora_token: 't', weknora_refresh_token: 'r', weknora_user: '{}',
    weknora_tenant: '{}', weknora_selected_tenant_id: '10024',
  })
  const f = fixture(t, storage)
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {})
  clearAuthStorage()
  for (const key of [
    'weknora_token', 'weknora_refresh_token', 'weknora_user', 'weknora_tenant',
    'weknora_selected_tenant_id',
  ]) {
    assert.equal(storage.getItem(key), null, `${key} 应被 clearAuthStorage 清掉`)
  }
})

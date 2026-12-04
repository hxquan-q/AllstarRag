/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M5）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（utils/authRefresh.ts:20）。
 *
 * 现状：`clearAuthStorage` 删了持久化的 `weknora_single_tenant_normalized`，
 * 但 Pinia store 里的内存 latch 仍是 true。刷新失败只会在非 /login、非 /embed
 * 页面重定向，原地重新登录会复用旧 latch、跳过归一。
 * 期望：清会话时同时复位内存 latch（单一事实来源，或清理时同步 store），
 * 下一次成功的成员关系刷新能重新归一。
 *
 * 预期红（当前 HEAD）：clearAuthStorage 后内存 latch 仍为 true，重新归一被跳过。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_REFRESH = new URL('../utils/authRefresh.ts', import.meta.url)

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
  return { store, f, storage }
}

// F-M5-1（预期红）：清会话后内存 latch 必须复位，下一次刷新能重新归一。
test('F-M5-1 clearAuthStorage 同时复位内存 latch', async t => {
  const { store, f, storage } = loadAuthStore(t)
  store.setSingleTenant(true)
  store.setUser({
    id: 'p2-r10-fm5', username: 'p2-r10-fm5',
    email: 'p2-r10-fm5@example.com', tenant_id: 10024,
  })
  store.setTenant({
    id: 10024, name: '主系统', owner_id: 'p2-r10-fm5',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  store.setMemberships([{ tenant_id: 10024, tenant_name: '主系统', role: 'viewer' }])
  assert.equal(storage.getItem('weknora_single_tenant_normalized'), 'true',
    '前置：归一完成后持久化 latch 存在')

  // 模拟 refresh 失败路径：authRefresh 清会话（同一页面内不跳转）。
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {
    '@/stores/auth': { useAuthStore: () => store },
    '../stores/auth': { useAuthStore: () => store },
  })
  clearAuthStorage()
  await flush()
  await flush()

  assert.equal(storage.getItem('weknora_single_tenant_normalized'), null,
    '前置：持久化 latch 已被清掉')
  // 重新登录（同一页面）后成员关系为空：若内存 latch 已复位，归一必须清空旧空间。
  store.setMemberships([])
  assert.equal(store.effectiveTenantId, null,
    `内存 latch 未复位：原地重登后归一被跳过，旧空间仍生效（effective=${store.effectiveTenantId}）`)
})

// 守卫（预期绿）：clearAuthStorage 仍清掉持久化 latch。
test('F-M5 守卫：clearAuthStorage 清持久化 latch 键', t => {
  const storage = makeStorage({ weknora_single_tenant_normalized: 'true' })
  const f = fixture(t, storage)
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {})
  clearAuthStorage()
  assert.equal(storage.getItem('weknora_single_tenant_normalized'), null)
})

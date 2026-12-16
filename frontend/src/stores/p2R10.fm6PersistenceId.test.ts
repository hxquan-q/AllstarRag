/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M6）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（stores/authPersistence.ts:25）。
 *
 * 现状：登录写入用 `id: activeTenant.id as unknown as string` 把 number
 * 塞进声明为 string 的 TenantInfo.id；关闭单租户时也改变了持久化格式
 * （password/ticket 登录写 number，OIDC 与 /auth/me 仍写 string）。
 * 期望：关闭外壳时保持原有格式（登录边界转 string）；开启时也不得让
 * 同一字段在不同写入方之间漂移。
 *
 * 预期红（当前 HEAD）：关闭外壳 + 数值 active_tenant.id → store/localStorage
 * 均得到 number。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_PERSISTENCE = new URL('./authPersistence.ts', import.meta.url)

function makeStorage() {
  const map = new Map<string, string>()
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function load(t: TestContext, storage = makeStorage()) {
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
  const { persistLoginResponseToStore } = f.evaluate(
    readFileSync(AUTH_PERSISTENCE, 'utf8'),
    { '@/api/auth': { userInfoFromApi: (u: unknown) => u } },
  )
  return { store, storage, persistLoginResponseToStore }
}

function loginResponse(singleTenant: boolean) {
  return {
    success: true,
    token: 'p2-r10-fm6-token',
    user: {
      id: 'p2-r10-fm6', username: 'p2-r10-fm6',
      email: 'p2-r10-fm6@example.com', tenant_id: 10024,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    // 服务端返回数值 id（真实 wire shape）。
    active_tenant: { id: 10024, name: '主系统' },
    memberships: [{ tenant_id: 10024, tenant_name: '主系统', role: 'viewer' }],
    capabilities: { single_tenant: singleTenant },
  }
}

// F-M6-1（预期红）：关闭外壳时持久化格式保持不变（string）。
test('F-M6-1 关闭外壳时 tenant.id 持久化为 string', t => {
  const { store, storage, persistLoginResponseToStore } = load(t)
  persistLoginResponseToStore(store, loginResponse(false))

  assert.equal(typeof store.tenant?.id, 'string',
    `关闭外壳时不得把 TenantInfo.id 写成 number，实际 type=${typeof store.tenant?.id}`)
  const persisted = storage.getItem('weknora_tenant')
  assert.ok(persisted, '前置：tenant 快照已持久化')
  assert.equal(typeof JSON.parse(persisted as string).id, 'string',
    `持久化格式不得从 string 变成 number，实际=${persisted}`)
  assert.equal(String(store.tenant?.id), '10024', 'id 内容必须保留')
})

// 守卫（预期绿）：开启外壳时同样落到默认空间，内容一致。
test('F-M6 守卫：开启外壳时仍落到默认空间', t => {
  const { store, persistLoginResponseToStore } = load(t)
  persistLoginResponseToStore(store, loginResponse(true))
  assert.equal(Number(store.effectiveTenantId), 10024)
  assert.equal(String(store.tenant?.id), '10024')
})

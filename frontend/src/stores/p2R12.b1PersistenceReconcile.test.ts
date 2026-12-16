/**
 * P2 fix_round 12 前端红阶段（R12-A，B1）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * B1（stores/authPersistence.ts:56-63）：冷启动登录时外壳模式未知，登录响应
 *   不写覆盖（正确）；但随后 `/auth/me` 确认多空间后，`applyAuthMeResponse`
 *   也不按本次 active 空间补写覆盖。登录 JWT 初指 active_tenant，刷新令牌
 *   轮换时会按服务端 last-active 重新解析；若另一浏览器改过 last-active，
 *   本标签页请求会静默漂到别的空间而界面仍显示原空间。
 *   期望：模式未知不写覆盖；确认多空间后按 `/auth/me` active 空间对账一次。
 *
 * 预期红（当前 HEAD=d613d26f5）：多空间确认后 selected 仍为 null；守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_PERSISTENCE = new URL('./authPersistence.ts', import.meta.url)

const HOME_TENANT = 20000
const ACTIVE_TENANT = 10024

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function loadAuthStore(t: TestContext, getCurrentUser: () => Promise<unknown>) {
  const storage = makeStorage()
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': { userInfoFromApi: (u: unknown) => u, getCurrentUser },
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
  const { persistLoginResponseToStore } = f.evaluate(
    readFileSync(AUTH_PERSISTENCE, 'utf8'),
    { '@/api/auth': { userInfoFromApi: (u: unknown) => u } },
  )
  return { store, storage, persistLoginResponseToStore }
}

function coldLoginResponse() {
  // 真实登录响应：无顶层 single_tenant，也无 capabilities.single_tenant。
  return {
    success: true,
    token: 'r12-b1-token',
    user: {
      id: 'p2-r12-b1', username: 'p2-r12-b1',
      email: 'p2-r12-b1@example.com', tenant_id: HOME_TENANT,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: ACTIVE_TENANT, name: '默认空间' },
    memberships: [
      { tenant_id: ACTIVE_TENANT, tenant_name: '默认空间', role: 'viewer' },
      { tenant_id: HOME_TENANT, tenant_name: '归属空间', role: 'viewer' },
    ],
  }
}

function authMeMultiSpace(activeTenantId: number) {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r12-b1', username: 'p2-r12-b1',
        email: 'p2-r12-b1@example.com', tenant_id: HOME_TENANT,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: activeTenantId, name: '默认空间' },
      memberships: [
        { tenant_id: ACTIVE_TENANT, tenant_name: '默认空间', role: 'viewer' },
        { tenant_id: HOME_TENANT, tenant_name: '归属空间', role: 'viewer' },
      ],
      single_tenant: false,
      capabilities: {},
    },
  }
}

// B1-1（预期红）：冷启动登录不写覆盖；/auth/me 确认多空间后按 active 对账一次。
test('B1-1 多空间确认后按 /auth/me active 空间补写覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(ACTIVE_TENANT),
  )

  persistLoginResponseToStore(store, coldLoginResponse())
  assert.equal(store.singleTenantProjected, false, '前置：登录响应未确认外壳模式')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '前置：模式未知时登录不写覆盖')

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true, '前置：/auth/me 应成功')
  assert.equal(store.singleTenant, false, '前置：/auth/me 确认多空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(ACTIVE_TENANT),
    `确认多空间后必须按 /auth/me 的 active 空间 10024 对账一次（否则刷新令牌轮换后请求可能漂到别的空间），实际=${storage.getItem('weknora_selected_tenant_id')}`)
  assert.equal(store.selectedTenantId, ACTIVE_TENANT, '内存 selected 覆盖应同步对账')
})

// B1-2（守卫，预期绿）：冷启动登录（模式未知）仍然不写覆盖。
test('B1 守卫：冷启动模式未知时登录不写覆盖', t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => ({ success: false }),
  )
  persistLoginResponseToStore(store, coldLoginResponse())
  assert.equal(store.singleTenantProjected, false)
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '模式未知时不得凭登录响应写 X-Tenant-ID 覆盖')
})

// B1-3（守卫，预期绿）：多空间但 active == home 时无需写覆盖。
test('B1 守卫：多空间 active 与 home 相同时不写覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(HOME_TENANT),
  )
  store.setUser({
    id: 'p2-r12-b1', username: 'p2-r12-b1',
    email: 'p2-r12-b1@example.com', tenant_id: HOME_TENANT,
  })
  store.setSingleTenant(false)
  store.markSingleTenantProjected()

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true)
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    'active 与 home 相同时没有切换空间，不应写覆盖')
})

// M2 / R12-R3-4（预期红）：用户已手动切到 B 后，旧 /auth/me 响应（active=A）
// 落地不得把 selected 改回 A。B1 只应在 selected 为 null 时对账。
const MANUAL_TENANT = 30000

test('B1-4 已手动选择空间后旧 /auth/me 不覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(ACTIVE_TENANT),
  )
  persistLoginResponseToStore(store, coldLoginResponse())
  store.setSelectedTenant(MANUAL_TENANT, '手动空间')
  assert.equal(store.selectedTenantId, MANUAL_TENANT, '前置：用户已手动选择空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(MANUAL_TENANT))

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true, '前置：/auth/me 应成功')
  assert.equal(store.selectedTenantId, MANUAL_TENANT,
    `已手动选择空间后旧 /auth/me 不得改回 A；实际=${store.selectedTenantId}`)
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(MANUAL_TENANT),
    `持久化覆盖也不得被旧 /auth/me 改回 A；实际=${storage.getItem('weknora_selected_tenant_id')}`)
})

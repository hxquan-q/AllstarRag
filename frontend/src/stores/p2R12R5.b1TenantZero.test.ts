/**
 * P2 fix_round 12 CP3 修复红阶段（R12-R5 / B1）。
 *
 * 来源：06-review-fixes.md「P2 R12-R5」B1；Codex P2-FINAL-OCR-63E2 #1。
 * `stores/auth.ts` 的 B1 对账要求 homeId > 0 才补写 X-Tenant-ID。多空间
 * 模式下没有 home（user.tenant_id=0）但 /auth/me 有有效 active 空间时，
 * 刷新令牌轮换会按服务端 last-active 重新解析，而本浏览器不写覆盖，
 * 界面仍显示旧空间。
 *
 * 期望：tenant_id=0 + 有效 active + 多空间已投影 → 写 X-Tenant-ID；
 * 保留 selected===null 守卫；home 正常场景不变。
 *
 * 红阶段预期：当前 homeId>0 条件阻止 tenant_id=0 写入 → RED；守卫绿。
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
const MANUAL_TENANT = 30000

function makeStorage() {
  const map = new Map<string, string>()
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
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

function loginResponse(homeTenantId: number) {
  return {
    success: true,
    token: 'r12-r5-b1-token',
    user: {
      id: 'p2-r12-r5-b1', username: 'p2-r12-r5-b1',
      email: 'p2-r12-r5-b1@example.com', tenant_id: homeTenantId,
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

function authMeMultiSpace(activeTenantId: number, homeTenantId: number) {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r12-r5-b1', username: 'p2-r12-r5-b1',
        email: 'p2-r12-r5-b1@example.com', tenant_id: homeTenantId,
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

// B1-1（预期红）：user.tenant_id=0 且有有效 active 时也应写 X-Tenant-ID。
test('B1-R5 tenant_id=0 时按 /auth/me active 空间补写覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(ACTIVE_TENANT, 0),
  )
  persistLoginResponseToStore(store, loginResponse(0))
  assert.equal(store.singleTenantProjected, false, '前置：登录响应未确认外壳模式')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '前置：模式未知时登录不写覆盖')

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true, '前置：/auth/me 应成功')
  assert.equal(store.singleTenant, false, '前置：/auth/me 确认多空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(ACTIVE_TENANT),
    `tenant_id=0 但服务端确认有效 active 空间时必须补写 X-Tenant-ID，实际=${storage.getItem('weknora_selected_tenant_id')}`)
  assert.equal(store.selectedTenantId, ACTIVE_TENANT, '内存 selected 覆盖应同步对账')
})

// B1 守卫（预期绿）：selected 非 null 时不覆盖（tenant_id=0 也不得覆盖）。
test('B1-R5 守卫：tenant_id=0 且已手动选择空间时不覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(ACTIVE_TENANT, 0),
  )
  persistLoginResponseToStore(store, loginResponse(0))
  store.setSelectedTenant(MANUAL_TENANT, '手动空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(MANUAL_TENANT))

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true)
  assert.equal(store.selectedTenantId, MANUAL_TENANT, 'selected 非 null 时不得覆盖')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(MANUAL_TENANT),
    '已手动选择空间后旧 /auth/me 不得改写持久化覆盖')
})

// B1 守卫（预期绿）：home 正常（>0）且 active==home 时不写冗余覆盖。
test('B1-R5 守卫：home 正常且 active 与 home 相同时不写覆盖', async t => {
  const { store, storage, persistLoginResponseToStore } = loadAuthStore(
    t,
    async () => authMeMultiSpace(HOME_TENANT, HOME_TENANT),
  )
  persistLoginResponseToStore(store, loginResponse(HOME_TENANT))

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true)
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    'active 与 home 相同时没有切换空间，不应写覆盖')
})

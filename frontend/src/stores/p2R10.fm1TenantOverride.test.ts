/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M1）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（stores/auth.ts:380-383、381-383）。
 *
 * F-M1-a：归一逻辑在比较 candidate 与「生效空间」之前就替换了 tenant 快照，
 *   随后用新快照算出 effectiveId，于是旧空间→默认空间这次真实变化被跳过：
 *   既不写 X-Tenant-ID 覆盖，也不清租户级偏好，UI 与请求可能指向不同空间。
 *   期望：用替换前的 effectiveTenantId 比较；真实变化时写 selected 并清偏好。
 *
 * F-M1-b：单租户下 password/OIDC 登录签发的 JWT 已指向确认的默认空间，
 *   但 active_tenant.id ≠ user.tenant_id 的普通用户仍被持久化一条
 *   X-Tenant-ID 覆盖。被移出默认空间后，请求带 header 先 403，到不了受限
 *   会话。期望：单租户（已确认投影）下不持久化这条冗余覆盖；多空间仍保留
 *   原对账行为。
 *
 * 契约（CP3-FIX-P2-R10-TESTFIX1）：登录响应不再携带/投影 single_tenant；
 * 选中覆盖只有在 `markSingleTenantProjected()` 确认投影后才判定。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_PERSISTENCE = new URL('./authPersistence.ts', import.meta.url)

const DEFAULT_TENANT = 10024
const OLD_TENANT = 20000

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function loadAuthStore(
  t: TestContext,
  storage = makeStorage(),
  getCurrentUser: () => Promise<unknown> = async () => ({ success: false }),
) {
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': {
      userInfoFromApi: (u: unknown) => u,
      getCurrentUser,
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

const TENANT_SCOPED_SETTINGS = JSON.stringify({
  selectedAgentId: 'agent-keep',
  isAgentEnabled: true,
  conversationModels: { selectedChatModelId: 'model-keep' },
  selectedKnowledgeBases: [{ id: 'kb-keep' }],
})

// F-M1-a（回归守卫）：旧空间→默认空间是真实变化，必须写 selected 并清偏好。
test('F-M1-a 归一比较用替换前快照：真实换空间时写 selected 并清偏好', t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, storage)
  store.setSingleTenant(true)
  store.setUser({
    id: 'p2-r10-fm1a', username: 'p2-r10-fm1a',
    email: 'p2-r10-fm1a@example.com', tenant_id: OLD_TENANT,
  })
  // 旧 JWT 的空间仍是 20000，selected 为空（没有覆盖头）。
  store.setTenant({
    id: OLD_TENANT, name: '旧空间', owner_id: 'p2-r10-fm1a',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  assert.equal(store.selectedTenantId, null, '前置：没有 selected 覆盖')
  storage.setItem('WeKnora_settings', TENANT_SCOPED_SETTINGS)

  // /auth/me 确认默认空间 10024，唯一成员也是 10024。
  store.setMemberships(
    [{ tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' }],
    DEFAULT_TENANT,
  )

  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT,
    '前置：归一后落到默认空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(DEFAULT_TENANT),
    '生效空间从旧空间 20000 变为默认空间 10024 时，必须写 selected 覆盖，保证请求空间与 UI 一致')
  const settings = storage.getItem('WeKnora_settings')
  const parsed = settings ? JSON.parse(settings) : null
  assert.notEqual(parsed?.selectedAgentId, 'agent-keep',
    `真实换空间时必须清掉旧空间偏好，实际 settings=${settings}`)
})

// F-M1-b：单租户下 active≠home 的普通用户登录不持久化覆盖头。
// 单租户由前端权威投影（/auth/me 或 /auth/capabilities）确认后置位，
// 登录响应本身不带 single_tenant；这里先确认投影再走登录写入。
test('F-M1-b 单租户 active≠home 登录不得持久化 X-Tenant-ID', t => {
  const storage = makeStorage()
  const { store, persistLoginResponseToStore } = loadAuthStore(t, storage)
  store.setSingleTenant(true)
  store.markSingleTenantProjected()

  persistLoginResponseToStore(store, {
    success: true,
    token: 'p2-r10-fm1b-token',
    user: {
      id: 'p2-r10-fm1b', username: 'p2-r10-fm1b',
      email: 'p2-r10-fm1b@example.com', tenant_id: OLD_TENANT,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: DEFAULT_TENANT, name: '主系统' },
    memberships: [
      { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
    ],
  })

  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT,
    '登录后必须落在默认空间 10024')
  assert.equal(store.hasValidTenant, true, '默认空间必须有效')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '单租户下 JWT 已指向默认空间，不得再持久化冗余的 X-Tenant-ID（被移出后请求会先 403）')
})

// 守卫（预期绿）：已确认投影为多空间时保留原对账：active≠home 仍写覆盖头。
test('F-M1 守卫：已确认多空间 active≠home 仍写 selected 覆盖', t => {
  const storage = makeStorage()
  const { store, persistLoginResponseToStore } = loadAuthStore(t, storage)
  // 监管者口径：只有投影已确认（markSingleTenantProjected）才判定覆盖。
  store.markSingleTenantProjected()

  persistLoginResponseToStore(store, {
    success: true,
    token: 'p2-r10-fm1c-token',
    user: {
      id: 'p2-r10-fm1c', username: 'p2-r10-fm1c',
      email: 'p2-r10-fm1c@example.com', tenant_id: OLD_TENANT,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: DEFAULT_TENANT, name: '主系统' },
    memberships: [
      { tenant_id: OLD_TENANT, tenant_name: '旧空间', role: 'viewer' },
      { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
    ],
  })

  assert.equal(store.singleTenant, false, '前置：已确认关闭外壳（多空间）')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(DEFAULT_TENANT),
    '已确认多空间时 active 与 home 不同必须保留覆盖头（原多空间语义）')
})

// 守卫（预期绿）：未确认投影时不得凭登录响应写覆盖。
test('F-M1 守卫：未确认投影 active≠home 不写 selected 覆盖', t => {
  const storage = makeStorage()
  const { store, persistLoginResponseToStore } = loadAuthStore(t, storage)

  persistLoginResponseToStore(store, {
    success: true,
    token: 'p2-r10-fm1d-token',
    user: {
      id: 'p2-r10-fm1d', username: 'p2-r10-fm1d',
      email: 'p2-r10-fm1d@example.com', tenant_id: OLD_TENANT,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: DEFAULT_TENANT, name: '主系统' },
    memberships: [
      { tenant_id: OLD_TENANT, tenant_name: '旧空间', role: 'viewer' },
      { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
    ],
  })

  assert.equal(store.singleTenantProjected, false, '前置：登录响应未确认投影')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '未确认投影时不得凭登录响应写 selected 覆盖')
})

// 监管者新用例：登录响应不带 single_tenant、active≠home → 不写覆盖；
// 随后 /auth/me 确认单租户后也不留覆盖。
test('F-M1 新：登录不投影单租户，/auth/me 确认后亦不留 selected 覆盖', async t => {
  const storage = makeStorage()
  const { store, persistLoginResponseToStore } = loadAuthStore(t, storage, async () => ({
    success: true,
    data: {
      user: {
        id: 'p2-r10-fm1e', username: 'p2-r10-fm1e',
        email: 'p2-r10-fm1e@example.com', tenant_id: OLD_TENANT,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: DEFAULT_TENANT, name: '主系统' },
      memberships: [
        { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
      ],
      single_tenant: true,
      capabilities: {},
    },
  }))

  // 登录响应真实 wire shape：没有 capabilities.single_tenant，也没有顶层投影。
  persistLoginResponseToStore(store, {
    success: true,
    token: 'p2-r10-fm1e-token',
    user: {
      id: 'p2-r10-fm1e', username: 'p2-r10-fm1e',
      email: 'p2-r10-fm1e@example.com', tenant_id: OLD_TENANT,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: DEFAULT_TENANT, name: '主系统' },
    memberships: [
      { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
    ],
  })

  assert.equal(store.singleTenantProjected, false, '前置：登录响应不得确认投影')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '登录响应未确认投影时不得写 selected 覆盖')

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true, '/auth/me 应成功')
  assert.equal(store.singleTenant, true, '/auth/me 顶层 single_tenant 应投影到 store')
  assert.equal(store.singleTenantProjected, true, '/auth/me 显式投影应留下标记')
  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT, '确认后仍落在默认空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '/auth/me 确认单租户后也不得留 selected 覆盖（不写冗余 X-Tenant-ID）')
})

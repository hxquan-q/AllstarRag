/**
 * P2 外部合并修复轮红阶段（fix_round 9，M2 / M3）：
 *
 * M2：单租户归一时无条件 `setSelectedTenant(candidate)`。即使生效空间
 *   没变（tenant 已经是默认空间、selected 为 null），selected 从 null → 10024
 *   也会被判为「切换空间」，清掉本地所选智能体/模型/知识库；之后所有请求
 *   都带 `X-Tenant-ID: 10024`，被移出成员时 /auth/me 直接 403，走不到受限
 *   引导页。期望：生效空间未变时不写 selected，不动租户级偏好。
 *
 * M3：归一 latch 只在显式 logout 清除。开关 on→off→on、或系统管理员接受旧
 *   空间分享链接后，永远跳过重归一，卡在旧 selected。期望：开关关闭时清
 *   latch；`clearAuthStorage` 一并清 latch 键；单租户下接受邀请不选中
 *   非默认空间。
 *
 * 预期红（当前 HEAD）：登录/归一写入 10024 并清偏好；latch 跨开关周期残留；
 * clearAuthStorage 不清 latch；接受邀请无条件切到旧空间。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const AUTH_PERSISTENCE = new URL('./authPersistence.ts', import.meta.url)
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

interface AuthStoreOptions {
  getCurrentUser?: () => Promise<unknown>
  acceptInvitationByToken?: (token: string) => Promise<unknown>
}

function loadAuthStore(t: TestContext, options: AuthStoreOptions = {}, storage = makeStorage()) {
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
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
      acceptInvitationByToken: options.acceptInvitationByToken
        ?? (async () => ({ success: false })),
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
  return { store, f: f as any, storage }
}

function seedUserAndDefaultTenant(store: any, userId: string) {
  store.setSingleTenant(true)
  store.setUser({
    id: userId,
    username: userId,
    email: `${userId}@example.com`,
    tenant_id: 10024,
  })
  store.setTenant({
    id: 10024,
    name: '主系统',
    owner_id: userId,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  })
}

const TENANT_SCOPED_SETTINGS = JSON.stringify({
  selectedAgentId: 'agent-keep',
  isAgentEnabled: true,
  conversationModels: { selectedChatModelId: 'model-keep', summaryModelId: 'summary-keep' },
  selectedKnowledgeBases: [{ id: 'kb-keep' }],
  selectedFiles: [{ id: 'file-keep' }],
})

function readSettings(storage: ReturnType<typeof makeStorage>): any {
  const raw = storage.getItem('WeKnora_settings')
  return raw ? JSON.parse(raw) : null
}

// M2-1（预期红）：生效空间已经是 10024、selected 为 null 时，setMemberships
// 归一不得触发 clearTenantScopedClientState。
test('M2-1 生效空间未变时保留本地所选智能体/模型/知识库', t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, {}, storage)
  seedUserAndDefaultTenant(store, 'p2-ext-m2a')
  // 服务端确认 active==home，登录时 selected 保持 null；此时本地偏好已存在。
  storage.setItem('WeKnora_settings', TENANT_SCOPED_SETTINGS)
  storage.setItem('weknora_last_chat_model_id', 'model-keep')
  storage.setItem('weknora_current_kb', JSON.stringify({ id: 'kb-keep' }))

  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  assert.equal(Number(store.effectiveTenantId), 10024, '归一后仍应落在默认空间 10024')
  const settings = readSettings(storage)
  assert.equal(settings?.selectedAgentId, 'agent-keep',
    `生效空间未变时不得清掉所选智能体，实际 settings=${JSON.stringify(settings)}`)
  assert.equal(settings?.conversationModels?.selectedChatModelId, 'model-keep',
    '生效空间未变时不得清掉所选模型')
  assert.deepEqual(settings?.selectedKnowledgeBases, [{ id: 'kb-keep' }],
    '生效空间未变时不得清掉所选知识库')
  assert.equal(storage.getItem('weknora_last_chat_model_id'), 'model-keep',
    '生效空间未变时不得清掉上次使用的模型')
})

// M2-2（预期红）：生效空间未变时不得把 selectedTenant 写成 10024
// （写入即会让后续请求带 X-Tenant-ID: 10024）。
test('M2-2 生效空间未变时不写 selectedTenant 存储', t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, {}, storage)
  seedUserAndDefaultTenant(store, 'p2-ext-m2b')

  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    `生效空间未变时不得写 selectedTenant（否则所有请求都带 X-Tenant-ID），实际=${storage.dump().weknora_selected_tenant_id}`)
})

// M2-3（预期红）：走完整登录写入路径（active==home==10024）后，不得写
// selected=10024，也不得清偏好；否则成员行被移出后 /auth/me 带 header 直接
// 403，到不了受限引导页。
test('M2-3 登录归一不写默认空间 selected，移出后仍可走 tenantless', t => {
  const storage = makeStorage()
  const { store, f } = loadAuthStore(t, {}, storage)
  const { persistLoginResponseToStore } = f.evaluate(
    readFileSync(AUTH_PERSISTENCE, 'utf8'),
    { '@/api/auth': { userInfoFromApi: (u: unknown) => u } },
  )
  storage.setItem('WeKnora_settings', TENANT_SCOPED_SETTINGS)

  persistLoginResponseToStore(store, {
    success: true,
    token: 'p2-ext-m2c-token',
    user: {
      id: 'p2-ext-m2c',
      username: 'p2-ext-m2c',
      email: 'p2-ext-m2c@example.com',
      tenant_id: 10024,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: 10024, name: '主系统' },
    memberships: [
      { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
    ],
    capabilities: { single_tenant: true },
  })

  assert.equal(Number(store.effectiveTenantId), 10024, '登录后必须落在默认空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    'active 与 home 相同，登录归一不得写 selectedTenant（否则被移出成员后请求 403）')
  assert.equal(readSettings(storage)?.selectedAgentId, 'agent-keep',
    '登录归一不得清掉本地偏好')
})

// M2-4（守卫，预期绿）：没有默认空间 active 成员时保持 tenantless，
// 请求层（读 localStorage）不会带 X-Tenant-ID。
test('M2-4 无默认空间 active 成员时保持 tenantless', t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, {}, storage)
  store.setSingleTenant(true)
  store.setUser({ id: 'p2-ext-m2d', username: 'p2-ext-m2d', email: 'd@example.com', tenant_id: 10024 })
  store.setTenant({ id: 20000, name: '旧空间', owner_id: 'p2-ext-m2d' })

  store.setMemberships([])

  assert.equal(store.effectiveTenantId, null, '无默认空间 active 成员时必须保持无空间')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '受限/引导态不得带 X-Tenant-ID')
})

// M3-1（预期红）：开关 on→off→on 后 latch 必须复位并重新归一默认空间。
test('M3-1 开关 on→off→on 后重新归一默认空间', t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, {}, storage)
  seedUserAndDefaultTenant(store, 'p2-ext-m3a')
  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  // 关闭外壳：按审查口径应清 latch；期间用户落到旧空间（接受旧链接/切空间）。
  store.setSingleTenant(false)
  store.setSelectedTenant(20000, '旧空间')
  assert.equal(Number(store.effectiveTenantId), 20000, '前置：关闭外壳期间旧空间生效')

  // 重新开启外壳并刷新成员：必须重归一默认空间 10024。
  store.setSingleTenant(true)
  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  assert.equal(Number(store.effectiveTenantId), 10024,
    `开关重新开启后必须归一默认空间，实际 effective=${store.effectiveTenantId}`)
})

// M3-2（预期红）：clearAuthStorage（refresh 失败路径）必须清归一 latch。
test('M3-2 clearAuthStorage 清除归一 latch 键', t => {
  const storage = makeStorage({ weknora_single_tenant_normalized: 'true' })
  const f = fixture(t, storage)
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {})
  clearAuthStorage()
  assert.equal(storage.getItem('weknora_single_tenant_normalized'), null,
    '清会话存储时必须一并清掉归一 latch，否则重新登录后会跳过归一')
})

// M3-3（预期红）：单租户下接受旧空间分享链接，不得把 selected 写到旧空间。
test('M3-3 单租户接受旧空间分享链接不得选中旧空间', async t => {
  const storage = makeStorage()
  const { store } = loadAuthStore(t, {
    acceptInvitationByToken: async () => ({
      success: true,
      data: { membership: { tenant_id: 20000 }, tenant_name: '旧空间' },
    }),
  }, storage)
  seedUserAndDefaultTenant(store, 'p2-ext-m3c')
  store.setMemberships([
    { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
  ])

  const result = await store.acceptInvitationByTokenAndRefresh('old-space-token')
  assert.equal(result.ok, true, '前置：邀请接受成功')

  assert.notEqual(Number(store.selectedTenantId), 20000,
    `单租户下接受旧空间邀请后不得把生效空间切到 20000，实际 selected=${store.selectedTenantId}`)
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    '单租户下不得把非默认空间写入 selectedTenant 存储')
})

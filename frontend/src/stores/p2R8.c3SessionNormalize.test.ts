/**
 * P2 R8 红阶段（C3，Codex #3）：升级后旧会话的前端归一。
 *
 * 旧 localStorage / 旧 X-Tenant-ID 可能指向升级前的旧空间。单租户下
 * memberships 是唯一可信来源：旧 tenant / 旧 header 不在 memberships 时，
 * 必须落到默认空间的 active 成员，或保持无空间（null），不得继续用旧空间。
 *
 * 预期红：当前 setMemberships 只存列表，selectedTenantId / tenant 仍保留
 * 旧空间，effectiveTenantId 继续给请求带旧 X-Tenant-ID。
 * 守卫：关闭外壳时保持原多空间行为。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)

function loadAuthStore(t: TestContext) {
  return loadAuthStoreWith(t).store
}

interface AuthStoreOptions {
  /** 覆盖动态 import 的 getCurrentUser，用于驱动 applyAuthMeResponse。 */
  getCurrentUser?: () => Promise<unknown>
}

function loadAuthStoreWith(t: TestContext, options: AuthStoreOptions = {}) {
  const f = fixture(t)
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
  return { store, f }
}

function seedLegacySession(store: any) {
  store.setUser({
    id: 'p2-r8-c3',
    username: 'p2-r8-c3',
    email: 'p2-r8-c3@example.com',
    tenant_id: 20000,
  })
  store.setTenant({ id: 20000, name: '旧空间', owner_id: 'p2-r8-c3' })
  store.setSelectedTenant(20000, '旧空间')
}

// C3-1（预期红）：旧 tenant/header 不在 memberships，且默认空间有 active
// 成员 → 归一为默认空间。
test('C3-1 旧空间不在 memberships：落到默认空间 active 成员', t => {
  const store = loadAuthStore(t)
  store.setSingleTenant(true)
  seedLegacySession(store)

  store.setMemberships([
    { tenant_id: 10024, role: 'viewer', tenant_name: '主系统', status: 'active' },
  ])

  assert.equal(store.effectiveTenantId, 10024,
    '旧 X-Tenant-ID(20000) 不得继续作为请求空间；必须归一为默认空间 active 成员')
  assert.equal(store.tenant?.id, 10024,
    'store.tenant 也必须归一为默认空间，不能保留旧空间详情')
})

// C3-2（预期红）：memberships 里没有默认空间 active 成员 → 保持无空间，
// 不采用旧 tenant/旧 header。
test('C3-2 旧空间不在 memberships 且无默认成员：保持 null', t => {
  const store = loadAuthStore(t)
  store.setSingleTenant(true)
  seedLegacySession(store)

  store.setMemberships([
    { tenant_id: 20000, role: 'viewer', tenant_name: '旧空间', status: 'active' },
  ])

  assert.equal(store.effectiveTenantId, null,
    '单租户下不得把旧空间当作有效空间（应进入受限引导）')
  assert.equal(store.tenant, null, '不得继续持有旧空间详情')
})

// C3-3（守卫，预期绿）：关闭外壳时保留原多空间选择。
test('C3-3 关闭外壳：旧空间选择保持不变', t => {
  const store = loadAuthStore(t)
  store.setSingleTenant(false)
  seedLegacySession(store)

  store.setMemberships([
    { tenant_id: 10024, role: 'viewer', tenant_name: '主系统', status: 'active' },
  ])

  assert.equal(store.effectiveTenantId, 20000,
    '关闭外壳时必须保留旧的多空间语义')
})

// ---------------------------------------------------------------------------
// E4（R8c，Codex P2-2F9A）：正常新登录不再清空有效空间。
//
// 现状：归一逻辑把 selectedTenantId 命中的行当作「遗留选择」排除。登录写库
// （persistLoginResponseToStore）在 setMemberships 之后才 setSelectedTenant，
// /auth/me（applyAuthMeResponse）在 setTenant(snapshot) 之后才 setMemberships；
// 两条路径下 selectedTenantId 都可能是本次服务端确认的默认空间，唯一有效成员
// 关系因此被清空。
//
// 修复口径（用户 2026-12-02 拍板）：前端 preferred-id——归一优先使用本次服务端
// 确认的 active tenant，不新增后端字段。
// ---------------------------------------------------------------------------

const E4_PREFERRED_TENANT_ID = 10024

function seedConfirmedDefaultTenant(store: any, userId: string) {
  store.setSingleTenant(true)
  store.setTenant({
    id: E4_PREFERRED_TENANT_ID,
    name: '主系统',
    owner_id: userId,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  })
  store.setSelectedTenant(E4_PREFERRED_TENANT_ID, '主系统')
}

// E4-1（预期红）：正常新登录。home=20000、服务端确认的默认空间=10024、
// memberships=[10024 active]。写库时 selectedTenantId 仍是本次确认的 10024，
// 归一把这条唯一有效成员当遗留选择排除，tenant 被清空（hasValidTenant=false）。
// 修复后 preferred-id 应保留 10024，登录后不会被送进 onboarding。
test('E4-1 正常新登录：保留服务端确认的默认空间', t => {
  const { store, f } = loadAuthStoreWith(t)
  seedConfirmedDefaultTenant(store, 'p2-r8c-e4')

  const { persistLoginResponseToStore } = f.evaluate(
    readFileSync(new URL('./authPersistence.ts', import.meta.url), 'utf8'),
    { '@/api/auth': { userInfoFromApi: (u: unknown) => u } },
  )

  persistLoginResponseToStore(store, {
    success: true,
    token: 'e4-login-token',
    user: {
      id: 'p2-r8c-e4',
      username: 'p2-r8c-e4',
      email: 'p2-r8c-e4@example.com',
      tenant_id: 20000,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: E4_PREFERRED_TENANT_ID, name: '主系统' },
    memberships: [
      { tenant_id: E4_PREFERRED_TENANT_ID, tenant_name: '主系统', role: 'viewer', status: 'active' },
    ],
    capabilities: { single_tenant: true },
  })

  assert.equal(store.effectiveTenantId, E4_PREFERRED_TENANT_ID,
    '登录后必须回到服务端确认的默认空间 10024，不得清空')
  assert.equal(store.hasValidTenant, true,
    '服务端确认的默认空间必须仍被视为有效空间（否则登录后被送 onboarding）')
  assert.equal(store.tenant?.id, E4_PREFERRED_TENANT_ID,
    '本次登录确认的空间详情不得被归一逻辑清空')
})

// E4-2（预期红）：/auth/me 应用。tenantSnapshot=10024、memberships=[10024]、
// selected 旧值=10024；归一把 snapshot 对应的唯一 active 行排除后清空空间。
test('E4-2 /auth/me：保持服务端确认的默认空间', async t => {
  const authMeResponse = {
    success: true,
    data: {
      user: {
        id: 'p2-r8c-e4b',
        username: 'p2-r8c-e4b',
        email: 'p2-r8c-e4b@example.com',
        tenant_id: 20000,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: E4_PREFERRED_TENANT_ID, name: '主系统' },
      memberships: [
        { tenant_id: E4_PREFERRED_TENANT_ID, tenant_name: '主系统', role: 'viewer', status: 'active' },
      ],
      single_tenant: true,
      capabilities: { single_tenant: true },
    },
  }
  const { store } = loadAuthStoreWith(t, {
    getCurrentUser: async () => authMeResponse,
  })
  seedConfirmedDefaultTenant(store, 'p2-r8c-e4b')

  const applied = await store.refreshFromAuthMe()
  assert.equal(applied, true, '/auth/me 应用失败，无法验证 E4-2')

  assert.equal(store.effectiveTenantId, E4_PREFERRED_TENANT_ID,
    '/auth/me 返回的默认空间 10024 必须保持为有效空间')
  assert.equal(store.hasValidTenant, true,
    '/auth/me 的 tenantSnapshot 不得被归一逻辑清空')
})

// ---------------------------------------------------------------------------
// R8c RED4（2026-12-03）：persistLoginResponseToStore 的写入顺序。
//
// 现状先 setMemberships 再 setSingleTenant：归一在 singleTenant=false 时被跳过，
// 预置的旧 selectedTenantId 会残留；紧随的 /auth/me 一旦失败就无法纠正。
// 期望 setSingleTenant 提前到 setMemberships 之前，登录响应自带
// capabilities.single_tenant 即可完成归一。下列用例不调用 /auth/me。
//
// CP3-FIX-P2-R10-TESTFIX1：后端 LoginCapabilities 实际没有 single_tenant，
// 单租户改由前端权威投影确认（markSingleTenantProjected）；下列用例改为
// 先显式确认投影再断言，归一/落空间的行为意图不变。
// ---------------------------------------------------------------------------

function red4LoginResponse() {
  return {
    success: true,
    token: 'red4-login-token',
    user: {
      id: 'p2-r8c-red4',
      username: 'p2-r8c-red4',
      email: 'p2-r8c-red4@example.com',
      tenant_id: 20000,
      is_active: true,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
    active_tenant: { id: 10024, name: '主系统' },
    memberships: [
      { tenant_id: 10024, tenant_name: '主系统', role: 'viewer', status: 'active' },
    ],
    // CP3-FIX-P2-R10-TESTFIX1：后端 LoginCapabilities 没有 single_tenant，
    // 单租户由前端权威投影（/auth/me 或 capabilities）确认，这里不再伪造。
  }
}

function loadPersistLogin(t: TestContext) {
  const { store, f } = loadAuthStoreWith(t)
  const { persistLoginResponseToStore } = f.evaluate(
    readFileSync(new URL('./authPersistence.ts', import.meta.url), 'utf8'),
    { '@/api/auth': { userInfoFromApi: (u: unknown) => u } },
  )
  return { store, persistLoginResponseToStore }
}

// RED4-1（回归守卫）：单租户已由前端权威投影确认，登录响应带 active_tenant=10024
// 时落默认空间；本场景不依赖登录响应的不存在的 single_tenant 字段。
test('RED4-1 已确认单租户且带 active_tenant：落默认空间', t => {
  const { store, persistLoginResponseToStore } = loadPersistLogin(t)
  store.setSingleTenant(true)
  store.markSingleTenantProjected()
  store.setSelectedTenant(20000, '旧空间')

  persistLoginResponseToStore(store, red4LoginResponse())

  assert.equal(store.effectiveTenantId, 10024,
    '登录后必须落到本次响应确认的默认空间')
  assert.equal(store.hasValidTenant, true,
    '登录响应确认的默认空间必须被视为有效空间')
  assert.equal(String(store.tenant?.id), '10024',
    'tenant 必须是本次登录确认的默认空间')
})

// RED4-1b（回归守卫）：登录响应没有 active_tenant，但成员投影已给出默认空间
// active 成员。单租户由前端权威投影确认（markSingleTenantProjected）后，
// setMemberships 必须完成归一选 10024；不依赖登录响应里的 capabilities。
test('RED4-1b 登录无 active_tenant：memberships 归一默认空间', t => {
  const { store, persistLoginResponseToStore } = loadPersistLogin(t)
  // 监管者口径：先用 singleTenantProjected 标记确认单租户，再断言归一。
  store.setSingleTenant(true)
  store.markSingleTenantProjected()
  store.setSelectedTenant(20000, '旧空间')

  const response = red4LoginResponse()
  delete (response as { active_tenant?: unknown }).active_tenant

  persistLoginResponseToStore(store, response)

  assert.equal(store.effectiveTenantId, 10024,
    '没有 active_tenant 时也必须用已确认的单租户投影 + memberships 归一')
  assert.equal(store.hasValidTenant, true,
    'memberships 中的唯一 active 成员必须被视为有效空间')
})

// RED4-2 守卫：已确认关闭外壳（single_tenant=false）时保持原多空间行为：
// 沿用登录响应的 active_tenant（多空间下 active 优先于旧 selected）。
test('RED4-2 守卫：single_tenant=false 保持旧多空间行为', t => {
  const { store, persistLoginResponseToStore } = loadPersistLogin(t)
  store.setSingleTenant(false)
  store.markSingleTenantProjected()
  store.setSelectedTenant(20000, '旧空间')

  persistLoginResponseToStore(store, red4LoginResponse())

  assert.equal(store.singleTenant, false, '关闭单租户时能力投影必须为 false')
  assert.equal(store.effectiveTenantId, 10024,
    '关闭单租户时沿用登录响应的 active_tenant（旧多空间语义）')
})

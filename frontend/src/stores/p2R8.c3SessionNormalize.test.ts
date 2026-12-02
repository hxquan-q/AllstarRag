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
import { fixture } from '../../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('../../stores/auth.ts', import.meta.url)

function loadAuthStore(t: TestContext) {
  const f = fixture(t)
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
  return store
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

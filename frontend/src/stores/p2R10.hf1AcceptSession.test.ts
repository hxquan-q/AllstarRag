/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，H-F1 / F-M3）。
 *
 * H-F1：`acceptInvitationByTokenAndRefresh` 在 `refreshFromAuthMe` 之后又
 *   reset + normalize，且不传 preferred。若 selected 已经是默认空间、成员
 *   关系只有默认空间这一条，归一逻辑会把这条唯一有效成员当成「遗留选择」
 *   排除 → setTenant(null)，接受邀请成功后会话被清空、被送引导页。
 *   期望：接受后默认空间仍有效（tenant/selected/effectiveTenantId 都在
 *   10024），不得被 setTenant(null)。
 *
 * F-M3 同区域：`/auth/me` 失败时不得按接受前的旧成员缓存归一并落下
 *   「已归一」latch；接受仍算成功，但归一必须保持 pending，等下一次成功的
 *   `/auth/me` 完成。
 *
 * 预期红（当前 HEAD）：H-F1-1 会话被清空；H-F1-2 latch 被落盘。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

const DEFAULT_TENANT = 10024

function defaultTenantSnapshot() {
  return {
    id: DEFAULT_TENANT,
    name: '主系统',
    owner_id: 'p2-r10-hf1',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function authMeDefaultTenant() {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r10-hf1',
        username: 'p2-r10-hf1',
        email: 'p2-r10-hf1@example.com',
        tenant_id: DEFAULT_TENANT,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: DEFAULT_TENANT, name: '主系统' },
      memberships: [
        { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
      ],
      single_tenant: true,
    },
  }
}

interface LoadOptions {
  getCurrentUser: () => Promise<unknown>
  acceptInvitationByToken: (token: string) => Promise<unknown>
}

function loadAuthStore(t: TestContext, options: LoadOptions, storage = makeStorage()) {
  const f = fixture(t, storage)
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': {
      userInfoFromApi: (u: unknown) => u,
      getCurrentUser: options.getCurrentUser,
    },
    '@/stores/authPersistence': { persistLoginResponseToStore() {} },
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
    '@/composables/useFont': { reloadFontFromStorage() {} },
    '@/composables/useTheme': { reloadThemeFromStorage() {} },
    '@/composables/preferenceStorage': { resetMigrationLatch() {} },
    '@/api/agent': { BUILTIN_QUICK_ANSWER_ID: 'builtin-quick-answer' },
    '@/api/tenant/invitations': {
      getMyPendingInvitationCount: async () => ({ success: true, data: { pending_count: 0 } }),
      acceptInvitationByToken: options.acceptInvitationByToken,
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
  return { store, storage }
}

/** 接受邀请前的会话：单租户、成员关系只有默认空间这一条，selected 指向默认空间。 */
function seedDefaultSpaceSession(store: any) {
  store.setSingleTenant(true)
  store.setUser({
    id: 'p2-r10-hf1',
    username: 'p2-r10-hf1',
    email: 'p2-r10-hf1@example.com',
    tenant_id: DEFAULT_TENANT,
  })
  store.setTenant(defaultTenantSnapshot())
  // 先让归一把成员关系认作唯一默认空间并落下 latch（此时还没选 selected）。
  store.setMemberships([
    { tenant_id: DEFAULT_TENANT, tenant_name: '主系统', role: 'viewer' },
  ])
  // 再把 selected 指向默认空间，复现“接受前 selected 已是默认空间”的前置。
  store.setSelectedTenant(DEFAULT_TENANT, '主系统')
}

// H-F1-1（预期红）：接受默认空间邀请后，默认空间仍必须是有效会话。
test('H-F1-1 接受邀请后默认空间仍有效，不被 setTenant(null)', async t => {
  const { store, storage } = loadAuthStore(t, {
    getCurrentUser: async () => authMeDefaultTenant(),
    acceptInvitationByToken: async () => ({
      success: true,
      data: { membership: { tenant_id: DEFAULT_TENANT }, tenant_name: '主系统' },
    }),
  })
  seedDefaultSpaceSession(store)

  const result = await store.acceptInvitationByTokenAndRefresh('default-space-token')

  assert.equal(result.ok, true, '前置：邀请接受必须成功')
  assert.equal(Number(store.effectiveTenantId), DEFAULT_TENANT,
    `接受邀请后默认空间必须仍有效，实际 effectiveTenantId=${store.effectiveTenantId}`)
  assert.equal(store.hasValidTenant, true,
    '接受邀请后不得把默认空间清成 null（否则会话被清空、被送引导页）')
  assert.notEqual(store.tenant, null, '接受邀请后不得 setTenant(null)')
  assert.notEqual(storage.getItem('weknora_tenant'), null,
    'tenant 快照被清空时 localStorage 也会被删；这里确认持久化快照仍在')
})

// H-F1-2（预期红）：/auth/me 失败时不得用接受前的旧成员缓存归一并落 latch。
test('H-F1-2 /auth/me 失败不得按旧缓存归一落 latch', async t => {
  const { store, storage } = loadAuthStore(t, {
    getCurrentUser: async () => ({ success: false }),
    acceptInvitationByToken: async () => ({
      success: true,
      data: { membership: { tenant_id: DEFAULT_TENANT }, tenant_name: '主系统' },
    }),
  })
  // 接受前：唯一成员是旧空间 20000，且 selected 指向旧空间。
  store.setSingleTenant(true)
  store.setUser({
    id: 'p2-r10-hf1b',
    username: 'p2-r10-hf1b',
    email: 'p2-r10-hf1b@example.com',
    tenant_id: 20000,
  })
  store.setTenant({
    id: 20000, name: '旧空间', owner_id: 'p2-r10-hf1b',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })
  store.setSelectedTenant(20000, '旧空间')
  store.setMemberships([{ tenant_id: 20000, tenant_name: '旧空间', role: 'viewer' }])
  // 清掉接受前归一留下的 latch，确保下面只看接受路径是否写 latch。
  storage.removeItem('weknora_single_tenant_normalized')

  const result = await store.acceptInvitationByTokenAndRefresh('stale-cache-token')

  assert.equal(result.ok, true, '接受邀请本身仍应成功（/auth/me 失败不影响接受结果）')
  assert.equal(storage.getItem('weknora_single_tenant_normalized'), null,
    '/auth/me 失败时归一必须保持 pending，不能按接受前旧缓存落 latch（否则下一次成功刷新会跳过归一）')
})

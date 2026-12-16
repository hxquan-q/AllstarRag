/**
 * P2 fix_round 12 前端红阶段（R12-A，F7 / F8 / F9）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F7（stores/auth.ts:442-459）：邀请计数并发时旧结果覆盖新结果。期望按请求
 *   代次/时序只接受最新响应，旧响应迟到不得把计数改回旧值。
 *
 * F8（stores/auth.ts:569-578）：`acceptInvitationByTokenAndRefresh` 先复位归一
 *   latch 再 `refreshFromAuthMe`；若已有更早的 /auth/me 在飞行，旧响应会先落地
 *   并按接受前快照重新归一落 latch，post-accept 请求失败后归一被误标完成。
 *   期望：按请求代次/时序复位；接受后的失败刷新必须让归一保持 pending，下一次
 *   成功的 /auth/me 仍能把会话归一到刚接受的空间。
 *
 * F9（stores/auth.ts:388 区域）：`/auth/me` 返回 `tenant: null`（快照查询失败）
 *   但成员关系里仍带默认空间时，被当成「null → 默认」的切换并持久化冗余
 *   X-Tenant-ID。期望：快照未知不算切换、不写覆盖。
 *
 * 预期红（当前 HEAD=d613d26f5）：F7 旧值覆盖、F8 旧响应重新落 latch、F9 写覆盖；
 * 守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../test-utils/vueFixture.ts'
import * as realSequencer from './sequencedRefresh.ts'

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

interface LoadOptions {
  getCurrentUser?: () => Promise<unknown>
  getMyPendingInvitationCount?: () => Promise<unknown>
  acceptInvitationByToken?: (token: string) => Promise<unknown>
  realSequencer?: boolean
  storage?: ReturnType<typeof makeStorage>
}

function loadAuthStore(t: TestContext, options: LoadOptions = {}) {
  const storage = options.storage ?? makeStorage()
  const f = fixture(t, storage)
  const stubSequencer = {
    createSequencedRefresh: (fn: (isCurrent: () => boolean) => Promise<unknown>) => ({
      refresh: () => Promise.resolve(fn(() => true)),
      share: () => Promise.resolve(fn(() => true)),
      invalidate() {},
      hasInFlightRequest: () => false,
    }),
  }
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
      getMyPendingInvitationCount:
        options.getMyPendingInvitationCount ?? (async () => ({ success: true, data: { pending_count: 0 } })),
      acceptInvitationByToken:
        options.acceptInvitationByToken ?? (async () => ({ success: false })),
    },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/editorResources': { useEditorResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/organization': { useOrganizationStore: () => ({ clearState() {} }) },
    '@/stores/sequencedRefresh': options.realSequencer ? realSequencer : stubSequencer,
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

async function flushTimes(times: number) {
  for (let i = 0; i < times; i++) await flush()
}

async function waitUntil(predicate: () => boolean, message: string) {
  for (let i = 0; i < 20; i++) {
    if (predicate()) return
    await flush()
  }
  assert.fail(message)
}

const AUTH_ME_USER = {
  id: 'p2-r12-store', username: 'p2-r12-store',
  email: 'p2-r12-store@example.com', tenant_id: 20000,
  is_active: true,
  created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
}

function authMeWithTenant(tenantId: number) {
  return {
    success: true,
    data: {
      user: { ...AUTH_ME_USER },
      tenant: { id: tenantId, name: `空间${tenantId}` },
      memberships: [{ tenant_id: tenantId, tenant_name: `空间${tenantId}`, role: 'viewer' }],
      single_tenant: true,
      capabilities: {},
    },
  }
}

// F7-1（预期红）：旧响应迟到不得覆盖更新的计数。
test('F7-1 邀请计数只接受最新响应', async t => {
  const pending: Array<(value: unknown) => void> = []
  const { store } = loadAuthStore(t, {
    getMyPendingInvitationCount: () => new Promise(resolve => { pending.push(resolve) }),
  })

  const older = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 1, '前置：首个计数请求应已发出')
  const newer = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 2, '前置：第二个计数请求应已发出')

  // 新请求先返回 0，旧请求后返回 5：最终计数必须来自新请求。
  pending[1]({ success: true, data: { pending_count: 0 } })
  await newer
  pending[0]({ success: true, data: { pending_count: 5 } })
  await older

  assert.equal(store.pendingInvitationCount, 0,
    `更旧的计数响应迟到时不得覆盖新值（可能导致误放行跳转），实际 pendingInvitationCount=${store.pendingInvitationCount}`)
})

// F7-2（守卫，预期绿）：单次请求正常更新计数。
test('F7 守卫：单次请求正常更新计数', async t => {
  const pending: Array<(value: unknown) => void> = []
  const { store } = loadAuthStore(t, {
    getMyPendingInvitationCount: () => new Promise(resolve => { pending.push(resolve) }),
  })
  const p = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 1, '前置：计数请求应已发出')
  pending[0]({ success: true, data: { pending_count: 5 } })
  assert.equal(await p, true)
  assert.equal(store.pendingInvitationCount, 5)
})

// F7b-1（预期红，队长裁决 Codex P2-R12-F7-BADGE-24E1）：接受/拒绝成功后
// MyInvitationsDialog 会本地扣减；在途旧计数响应晚到仍会被应用、角标复活。
// 期望 setter 递增计数代次，使此前在途请求失效（返回 false，不覆盖 0）。
test('F7b-1 本地扣减后旧计数响应不得复活角标', async t => {
  const pending: Array<(value: unknown) => void> = []
  const { store } = loadAuthStore(t, {
    getMyPendingInvitationCount: () => new Promise(resolve => { pending.push(resolve) }),
  })

  // 1) 启动计数请求（旧值 5），不 await。
  const inFlight = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 1, '前置：计数请求应已发出')

  // 2) 模拟接受/拒绝成功后的本地扣减。
  store.setPendingInvitationCount(0)

  // 3) 旧响应这时才落地：不得覆盖本地扣减。
  pending[0]({ success: true, data: { pending_count: 5 } })
  const applied = await inFlight

  assert.equal(store.pendingInvitationCount, 0,
    `本地扣减后，在途旧计数响应不得复活角标；实际 pendingInvitationCount=${store.pendingInvitationCount}`)
  assert.equal(applied, false,
    '旧响应必须被识别为过期并返回 false，而不是报告本次计数成功')
})

// F7b-2（守卫，预期绿）：setter 之后新发起的 fetch 仍正常应用返回值。
test('F7b 守卫：本地扣减后新发起的 fetch 正常应用返回值', async t => {
  const pending: Array<(value: unknown) => void> = []
  const { store } = loadAuthStore(t, {
    getMyPendingInvitationCount: () => new Promise(resolve => { pending.push(resolve) }),
  })

  store.setPendingInvitationCount(0)
  const inFlight = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 1, '前置：计数请求应已发出')
  pending[0]({ success: true, data: { pending_count: 3 } })

  assert.equal(await inFlight, true, '新请求是最新代次，应成功应用')
  assert.equal(store.pendingInvitationCount, 3)
})

// R12-R1 / L1（预期红，06-review-logic-R12 L1）：logout 直写计数 0 但不递增
// 代次，登出前发出的轮询晚到仍会写回旧计数、把角标复活到已登出会话。
// 期望：登出作废在途计数请求（返回 false，不覆盖 0）。
test('L1-1 登出使在途邀请计数请求失效', async t => {
  const pending: Array<(value: unknown) => void> = []
  const { store } = loadAuthStore(t, {
    getMyPendingInvitationCount: () => new Promise(resolve => { pending.push(resolve) }),
  })

  const inFlight = store.fetchPendingInvitationCount()
  await waitUntil(() => pending.length === 1, '前置：计数请求应已发出')

  // 登出后旧轮询才返回 5：不得写回。
  store.logout()
  pending[0]({ success: true, data: { pending_count: 5 } })
  const applied = await inFlight

  assert.equal(store.pendingInvitationCount, 0,
    `登出后旧计数响应不得复活角标；实际 pendingInvitationCount=${store.pendingInvitationCount}`)
  assert.equal(applied, false,
    '登出必须作废在途计数请求，旧响应应返回 false 而不是报告成功')
})

// F8-1（预期红）：已有更早 /auth/me 在飞行时接受邀请；旧响应不得在新的
// 接受结果落地前重新完成归一，失败刷新后下一次成功刷新仍须归一到新空间。
test('F8-1 更早 /auth/me 在飞行时接受邀请，失败刷新后归一保持 pending', async t => {
  const calls: Array<(value: unknown) => void> = []
  let acceptApiCalled = false
  let resolveAccept: (value: unknown) => void = () => {}

  const { store, storage } = loadAuthStore(t, {
    realSequencer: true,
    getCurrentUser: () => new Promise(resolve => { calls.push(resolve) }),
    acceptInvitationByToken: () => {
      acceptApiCalled = true
      return new Promise(resolve => { resolveAccept = resolve })
    },
  })

  // 前置：单租户会话已归一完成，当前在旧空间 20000。
  store.setSingleTenant(true)
  store.setUser({ ...AUTH_ME_USER })
  store.setMemberships([{ tenant_id: 20000, tenant_name: '旧空间', role: 'viewer' }])
  assert.equal(storage.getItem('weknora_single_tenant_normalized'), 'true',
    '前置：归一 latch 已落盘')
  assert.equal(Number(store.effectiveTenantId), 20000, '前置：当前生效旧空间 20000')

  // 更早发出的 /auth/me（接受邀请前）仍在飞行。
  const olderRefresh = store.refreshFromAuthMe()
  await waitUntil(() => calls.length === 1, '前置：更早的 /auth/me 应已发出')

  // 接受 10024 的邀请；此时更早请求仍未返回。
  const acceptPromise = store.acceptInvitationByTokenAndRefresh('r12-token')
  await waitUntil(() => acceptApiCalled, '前置：接受邀请 API 应已调用')
  resolveAccept({ success: true, data: { membership: { tenant_id: 10024 } }, tenant_name: '默认空间' })
  // 让 accept 继续执行（复位 latch 并发起 post-accept /auth/me）。
  await flushTimes(5)

  // 旧的预接受响应此时才落地（按接受前快照 20000）。
  calls[0](authMeWithTenant(20000))
  await olderRefresh
  await waitUntil(() => calls.length === 2, '前置：post-accept /auth/me 应已发出')

  // post-accept 刷新失败：接受本身仍成功。
  calls[1]({ success: false })
  const result = await acceptPromise
  assert.equal(result.ok, true, '前置：接受邀请本身仍应成功')

  // 下一次成功的 /auth/me 带回刚接受的空间 10024：归一必须仍然有效。
  const finalRefresh = store.refreshFromAuthMe()
  await waitUntil(() => calls.length === 3, '前置：最终 /auth/me 应已发出')
  calls[2](authMeWithTenant(10024))
  await finalRefresh

  assert.equal(Number(store.effectiveTenantId), 10024,
    `post-accept 刷新失败后归一必须保持 pending；下一次成功刷新应归一到 10024，实际 effectiveTenantId=${store.effectiveTenantId}`)
})

// F9-1（预期红）：/auth/me tenant:null 不算切换，不写 X-Tenant-ID 覆盖。
test('F9-1 /auth/me tenant:null 不写 selected 覆盖', async t => {
  const { store, storage } = loadAuthStore(t, {
    getCurrentUser: async () => ({
      success: true,
      data: {
        user: { ...AUTH_ME_USER, tenant_id: 10024 },
        tenant: null,
        memberships: [{ tenant_id: 10024, tenant_name: '默认空间', role: 'viewer' }],
        single_tenant: true,
        capabilities: {},
      },
    }),
  })
  store.setSingleTenant(true)

  const ok = await store.refreshFromAuthMe()
  assert.equal(ok, true, '前置：/auth/me 应成功')
  assert.equal(storage.getItem('weknora_selected_tenant_id'), null,
    `tenant:null 只是快照查询失败，不是空间切换；不得持久化冗余 X-Tenant-ID（成员被移出后会提前 403），实际=${storage.getItem('weknora_selected_tenant_id')}`)
  assert.equal(store.selectedTenantId, null, '内存 selected 覆盖同样不得写入')
})

// F9-2（守卫，预期绿）：已知空间快照的真实切换仍写覆盖。
test('F9 守卫：已知空间快照从 20000 切到 10024 仍写 selected', t => {
  const { store, storage } = loadAuthStore(t)
  store.setSingleTenant(true)
  store.setTenant({
    id: 20000, name: '旧空间', owner_id: 'p2-r12-store',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  })

  store.setMemberships([{ tenant_id: 10024, tenant_name: '默认空间', role: 'viewer' }], 10024)

  assert.equal(storage.getItem('weknora_selected_tenant_id'), String(10024),
    '已知快照下真实换空间仍必须写 selected（F-M1-a 语义不得回退）')
})

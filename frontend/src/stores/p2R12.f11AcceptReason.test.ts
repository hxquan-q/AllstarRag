/**
 * P2 fix_round 12 红阶段（R12-B，F11 store 原因码）。
 *
 * 契约（06-review-fixes.md「F11 契约」）：
 *   acceptInvitationByTokenAndRefresh 失败返回 `{ ok:false, reason, status? }`
 *   - already_in_space：HTTP 409 且 err.error.code === 2400；
 *   - membership_changed：HTTP 409 其他；
 *   - invitation_invalid：400/404/410；
 *   - error：网络/5xx 等。
 *   成功仍 `{ ok:true, tenantId, tenantName }`。
 *
 * 预期红（当前 HEAD=e80a6694b）：失败一律 `{ ok:false }` 无 reason，三端无法区分。
 * 守卫例（成功仍 ok）预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)

// 局部接口：reason 字段尚不存在于源码返回类型，用断言避免把新类型写进源码。
interface AcceptResult {
  ok: boolean
  reason?: string
  status?: number
  tenantId?: number
  tenantName?: string
}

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
  getCurrentUser?: (() => Promise<unknown>) | undefined
  acceptInvitationByToken?: (token: string) => Promise<unknown>
}

function loadAuthStore(t: TestContext, options: LoadOptions = {}) {
  const storage = makeStorage()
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
      acceptInvitationByToken:
        options.acceptInvitationByToken ?? (async () => ({ success: false })),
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
  return { store, f, storage }
}

const AUTH_ME_USER = {
  id: 'p2-r12-f11', username: 'p2-r12-f11',
  email: 'p2-r12-f11@example.com', tenant_id: 10024,
  is_active: true,
  created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
}

function authMeWithTenant(tenantId: number, tenantName: string) {
  return {
    success: true,
    data: {
      user: { ...AUTH_ME_USER, tenant_id: tenantId },
      tenant: { id: tenantId, name: tenantName },
      memberships: [{ tenant_id: tenantId, tenant_name: tenantName, role: 'viewer' }],
      single_tenant: true,
      capabilities: {},
    },
  }
}

/** 构造 request.ts 拒绝时的真实形状：{status, error:{code,...}} / 网络错误无 status。 */
function rejectWith(status: number | undefined, code?: number) {
  return async (): Promise<unknown> => {
    if (status === undefined) {
      return Promise.reject({ message: 'network down' })
    }
    return Promise.reject({
      status,
      success: false,
      message: `http ${status}`,
      error: { code, message: `http ${status}` },
    })
  }
}

function resultOf(res: unknown): AcceptResult {
  return res as AcceptResult
}

// F11-S1（预期红）：409 + error.code 2400 → already_in_space。
test('F11-S1 409 原因码 2400 映射已属其他空间', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(409, 2400) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'already_in_space',
    `409 code=2400 必须返回 reason=already_in_space，实际=${JSON.stringify(result)}`)
})

// F11-S2（预期红）：其他 409 → membership_changed。
test('F11-S2 其他 409 映射成员变化需刷新', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(409, 1005) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'membership_changed',
    `其他 409 必须返回 reason=membership_changed，实际=${JSON.stringify(result)}`)
})

// F11-S3（预期红）：410 链接失效 → invitation_invalid。
test('F11-S3 410 映射邀请链接失效', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(410) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'invitation_invalid',
    `410 必须返回 reason=invitation_invalid，实际=${JSON.stringify(result)}`)
})

// F11-S4（预期红）：400 也属于链接/参数失效 → invitation_invalid。
test('F11-S4 400 映射邀请链接失效', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(400) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'invitation_invalid',
    `400 必须返回 reason=invitation_invalid，实际=${JSON.stringify(result)}`)
})

// F11-S5（预期红）：网络错误 → error。
test('F11-S5 网络错误映射泛化错误', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(undefined) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'error',
    `网络错误必须返回 reason=error，实际=${JSON.stringify(result)}`)
})

// F11-S6（预期红）：5xx → error（不得误判为链接失效）。
test('F11-S6 500 映射泛化错误', async t => {
  const { store } = loadAuthStore(t, { acceptInvitationByToken: rejectWith(500) })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, false)
  assert.equal(result.reason, 'error',
    `5xx 必须返回 reason=error，实际=${JSON.stringify(result)}`)
})

// F11-S7（守卫，预期绿）：成功仍返回 ok + tenantId/tenantName。
test('F11 守卫：兑换成功仍返回 ok 与空间信息', async t => {
  const { store } = loadAuthStore(t, {
    acceptInvitationByToken: async () => ({
      success: true,
      data: { membership: { tenant_id: 10024 }, tenant_name: '默认空间' },
    }),
    getCurrentUser: async () => authMeWithTenant(10024, '默认空间'),
  })
  const result = resultOf(await store.acceptInvitationByTokenAndRefresh('r12b-token'))
  assert.equal(result.ok, true)
  assert.equal(result.tenantId, 10024)
  assert.equal(result.tenantName, '默认空间')
})

/**
 * P2 CP3 R3 红阶段（A12 前端）：受限会话不得因 /auth/me 带回 home tenant
 * 而把前端当成「已有有效空间」跳平台页，导致引导页邀请入口不可达。
 *
 * 背景（06-review-logic-P2-R2.json findings[0]）：受限会话 GET /auth/me
 * 由 handler 回退 user.TenantID=10024 返回 home tenant、tenant_required=false；
 * stores/auth.ts 的 applyAuthMeResponse 无条件 setTenant，hasValidTenant 变真，
 * WorkspaceOnboarding 的 watch 立即 router.replace('/platform/knowledge-bases')。
 *
 * 断言口径：
 *   1. 单租户 + 受限响应（memberships 空、tenant 存在）→ hasValidTenant=false、
 *      不跳平台页、引导页保留邀请入口/收件箱；
 *   2. 修复后响应（tenant=null、tenant_required=true）保持同一行为（契约守卫）；
 *   3. 单租户 active 成员（memberships 非空）仍 hasValidTenant=true（守卫）；
 *   4. 关闭单租户时 tenant 存在 → hasValidTenant=true（旧行为守卫）。
 *
 * 当前实现用例 1 失败（setTenant 后跳转）→ 红。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { compileTemplate, flatten, renderWith } from '../singleTenantSurfaces.helpers.ts'

const AUTH_STORE = new URL('../../stores/auth.ts', import.meta.url)
const ONBOARDING = new URL('./WorkspaceOnboarding.vue', import.meta.url)
const INVITATIONS_KEY = 'auth.workspaceOnboarding.invitations'

type AuthMeResponse = {
  success: boolean
  data: {
    user: Record<string, unknown>
    tenant: Record<string, unknown> | null
    memberships: Array<Record<string, unknown>>
    capabilities?: Record<string, unknown>
    tenant_required?: boolean
  }
}

function baseUser() {
  return {
    id: 'p2-r3-invitee',
    username: 'p2-r3-invitee',
    email: 'p2-r3-invitee@example.com',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function authMe(tenant: Record<string, unknown> | null, memberships: Array<Record<string, unknown>>): AuthMeResponse {
  return {
    success: true,
    data: { user: baseUser(), tenant, memberships, capabilities: {}, tenant_required: tenant === null },
  }
}

function loadAuthStore(t: TestContext, getCurrentUser: () => Promise<AuthMeResponse>) {
  const f = fixture(t)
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
  return { f, store }
}

function invitationEntryRendered(vm: any): boolean {
  const nodes = flatten(renderWith(vm, compileTemplate(ONBOARDING, readFileSync(ONBOARDING, 'utf8'))))
  return nodes
    .filter(n => n.type === vue.Text && typeof n.children === 'string')
    .some(n => (n.children as string).includes(INVITATIONS_KEY))
}

function mountOnboarding(f: ReturnType<typeof fixture>, store: unknown) {
  const replaces: string[] = []
  const { vm } = f.component(ONBOARDING, {
    'vue-router': { useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }) },
    '@/stores/auth': { useAuthStore: () => store },
    '@/api/auth': { logout: async () => {} },
  })
  return { vm, replaces }
}

// A12-F1：当前后端响应（tenant=10024、memberships 空）不得被当成有效租户。
test('A12-F1 单租户受限会话：home tenant 不得让 hasValidTenant 变真或跳平台页', async t => {
  const { f, store } = loadAuthStore(t, async () =>
    authMe({ id: 10024, name: '默认空间' }, []),
  )
  store.setSingleTenant(true)
  const { vm, replaces } = mountOnboarding(f, store)
  await flush()
  await flush()

  assert.equal(store.hasValidTenant, false,
    '受限会话（memberships 为空）不得因 /auth/me 带回 home tenant 就被判定为有效空间')
  assert.equal(replaces.includes('/platform/knowledge-bases'), false,
    '受限会话不得跳转平台页（当前 setTenant 后 watch 立即跳转）')
  assert.equal(vm.surfaces.showInvitations, true,
    '单租户引导页必须保留邀请入口')
  assert.ok(invitationEntryRendered(vm), '引导页应渲染「查看邀请」入口')
})

// A12-F2：修复后响应 tenant=null / tenant_required=true 保持同一行为（契约守卫）。
test('A12-F2 修复后响应 tenant=null：保持 onboarding 并显示邀请入口', async t => {
  const { f, store } = loadAuthStore(t, async () => authMe(null, []))
  store.setSingleTenant(true)
  const { vm, replaces } = mountOnboarding(f, store)
  await flush()
  await flush()

  assert.equal(store.hasValidTenant, false)
  assert.equal(replaces.includes('/platform/knowledge-bases'), false)
  assert.equal(vm.surfaces.showInvitations, true)
  assert.ok(invitationEntryRendered(vm), '引导页应渲染「查看邀请」入口')
})

// A12-F3：单租户 active 成员仍应被判定为有有效空间。
test('A12-F3 单租户 active 成员：memberships 非空时 hasValidTenant=true', async t => {
  const { store } = loadAuthStore(t, async () =>
    authMe({ id: 10024, name: '默认空间' }, [{ tenant_id: 10024, tenant_name: '默认空间', role: 'viewer' }]),
  )
  store.setSingleTenant(true)
  await store.refreshFromAuthMe()
  assert.equal(store.hasValidTenant, true, 'active 成员必须保留有效空间')
})

// A12-F4：关闭单租户时保持旧行为（tenant 存在即有效）。
test('A12-F4 多空间模式：tenant 存在时 hasValidTenant=true（旧行为守卫）', async t => {
  const { store } = loadAuthStore(t, async () =>
    authMe({ id: 10024, name: '默认空间' }, []),
  )
  store.setSingleTenant(false)
  await store.refreshFromAuthMe()
  assert.equal(store.hasValidTenant, true, '多空间模式下不得改变既有 tenant 判定')
})

/**
 * P2 CP3 R4 红阶段（A16 前端判据）：/auth/me 投影 single_tenant 后，遗留用户
 * （旧空间 active + 默认空间 pending、memberships 空）在 capabilities 尚未同步
 * 时也必须停在邀请引导页，不得因响应带回旧空间 tenant 就跳平台页。
 *
 * 场景与断言：
 *   1. 遗留用户：data.single_tenant=true、tenant=旧空间、memberships 空，
 *      store.singleTenant 初始 false（能力投影未同步）→ 不 setTenant、
 *      hasValidTenant=false、onboarding 显示邀请入口（预期红）；
 *   2. active 10024 成员（memberships 非空）→ hasValidTenant=true（守卫）；
 *   3. 关闭外壳：data.single_tenant=false + tenant 存在 → 旧行为
 *      hasValidTenant=true（守卫）；
 *   4. 投影双向：store 旧值 true，但响应 single_tenant=false → 以响应为准，
 *      store 回落 false 且恢复旧 tenant 判定（守卫）。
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
    single_tenant?: boolean
    capabilities?: Record<string, unknown>
    tenant_required?: boolean
  }
}

function baseUser() {
  return {
    id: 'p2-r4-legacy',
    username: 'p2-r4-legacy',
    email: 'p2-r4-legacy@example.com',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function authMe(
  tenant: Record<string, unknown> | null,
  memberships: Array<Record<string, unknown>>,
  singleTenant: boolean,
): AuthMeResponse {
  return {
    success: true,
    data: {
      user: baseUser(),
      tenant,
      memberships,
      single_tenant: singleTenant,
      capabilities: {},
      tenant_required: tenant === null,
    },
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

// A16-F1（预期红）：遗留用户响应（旧空间 tenant、memberships 空、single_tenant=true）
// 不得让 hasValidTenant 变真或跳平台页；引导页必须显示邀请入口。
test('A16-F1 遗留用户：/auth/me 投影 single_tenant 后停在邀请页', async t => {
  const { f, store } = loadAuthStore(t, async () =>
    authMe({ id: 20000, name: '旧空间' }, [], true),
  )
  // capabilities 尚未同步（冷启动时 store 仍为默认 false），只能依赖 /auth/me 投影。
  store.setSingleTenant(false)

  const { vm, replaces } = mountOnboarding(f, store)
  await flush()
  await flush()

  assert.equal(store.hasValidTenant, false,
    '遗留用户（memberships 为空）不得因 /auth/me 带回旧空间 tenant 就被判定为有效空间')
  assert.equal(store.tenant, null, '遗留用户不得 setTenant 到旧空间')
  assert.equal(store.singleTenant, true,
    '/auth/me 的 single_tenant=true 必须写入 store（前端判据来源）')
  assert.equal(replaces.includes('/platform/knowledge-bases'), false,
    '遗留用户不得跳转平台页（当前 setTenant 后 watch 立即跳转）')
  assert.equal(vm.surfaces.showInvitations, true, '引导页必须保留邀请入口')
  assert.ok(invitationEntryRendered(vm), '引导页应渲染「查看邀请」入口')
})

// A16-F2（守卫）：active 10024 成员（memberships 非空）仍判定为有效空间。
test('A16-F2 active 成员：memberships 非空时 hasValidTenant=true', async t => {
  const { store } = loadAuthStore(t, async () =>
    authMe({ id: 10024, name: '默认空间' },
      [{ tenant_id: 10024, tenant_name: '默认空间', role: 'viewer' }], true),
  )
  store.setSingleTenant(false)
  await store.refreshFromAuthMe()

  assert.equal(store.hasValidTenant, true, 'active 成员必须保留有效空间')
  assert.equal(store.singleTenant, true, '投影值应写入 store')
})

// A16-F3（守卫）：关闭外壳时恢复旧行为（tenant 存在即有效）。
test('A16-F3 关闭外壳：tenant 存在时 hasValidTenant=true（旧行为）', async t => {
  const { store } = loadAuthStore(t, async () =>
    authMe({ id: 20000, name: '旧空间' }, [], false),
  )
  store.setSingleTenant(false)
  await store.refreshFromAuthMe()

  assert.equal(store.hasValidTenant, true, '多空间模式下不得改变既有 tenant 判定')
  assert.equal(store.singleTenant, false, '关闭外壳时投影必须为 false')
})

// A16-F4（守卫）：响应投影优先于 store 旧值；关闭外壳即恢复旧判定。
test('A16-F4 投影以响应为准：旧值 true + 响应 false 恢复旧行为', async t => {
  const { store } = loadAuthStore(t, async () =>
    authMe({ id: 20000, name: '旧空间' }, [], false),
  )
  store.setSingleTenant(true)
  await store.refreshFromAuthMe()

  assert.equal(store.singleTenant, false, '响应 single_tenant=false 必须覆盖 store 旧值')
  assert.equal(store.hasValidTenant, true, '关闭外壳时 tenant 存在即有效空间')
})

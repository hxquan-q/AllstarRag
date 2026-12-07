/**
 * P2 fix_round 12 前端红阶段（R12-A，F3 / F4）。
 *
 * 来源：P2-R11-B-MEDIUM-LIST.md / 06-review-fixes.md「P2 R12」表。
 *
 * F3（WorkspaceOnboarding.vue:61-68）：冷启动 `/auth/me` 失败时 `singleTenant`
 *   停在未投影默认 false，失败分支的「查看邀请」入口被 `v-if="singleTenant"`
 *   藏死，单租户受限用户只剩重试、看不到收件箱。期望：失败时仍展示邀请入口/重试
 *   （未知模式不得当作已确认的多空间）。
 *
 * F4（WorkspaceOnboarding.vue:171-177）：手动「进入系统设置」入口对
 *   `canAccessAllTenants` 但非系统管理员的用户也显示，点进去 Settings 因
 *   `isSystemAdmin` 门禁 403。期望：手动入口条件增加 `isSystemAdmin`。
 *
 * 预期红（当前 HEAD=d613d26f5）：F3 入口缺失、F4 入口错误显示；守卫例预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { compileTemplate, flatten, renderWith, type VNode } from '../singleTenantSurfaces.helpers.ts'

const ONBOARDING = new URL('./WorkspaceOnboarding.vue', import.meta.url)
const AUTO_REDIRECT_KEY = 'weknora_onboarding_auto_settings_redirected'
const INVITATIONS_KEY = 'auth.workspaceOnboarding.invitations'
const SETTINGS_KEY = 'auth.workspaceOnboarding.openSystemSettings'

const SOURCE = readFileSync(ONBOARDING, 'utf8')
const renderOnboarding = compileTemplate(ONBOARDING, SOURCE)

function makeStorage(seed: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(seed))
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

interface AuthOptions {
  singleTenant?: boolean
  isSystemAdmin?: boolean
  canAccessAllTenants?: boolean
  refreshFromAuthMe?: () => Promise<boolean>
  fetchPendingInvitationCount?: () => Promise<boolean>
}

function onboardingAuth(options: AuthOptions = {}) {
  return vue.reactive({
    singleTenant: options.singleTenant ?? true,
    canCreateTenant: false,
    accessRevoked: false,
    pendingInvitationCount: 0,
    hasValidTenant: false,
    isSystemAdmin: options.isSystemAdmin ?? true,
    canAccessAllTenants: options.canAccessAllTenants ?? true,
    memberships: [] as unknown[],
    user: {
      id: 'p2-r12-onboarding',
      is_system_admin: options.isSystemAdmin ?? true,
      can_access_all_tenants: options.canAccessAllTenants ?? true,
    },
    refreshFromAuthMe: options.refreshFromAuthMe ?? (async () => true),
    fetchPendingInvitationCount: options.fetchPendingInvitationCount ?? (async () => true),
    logout() {},
  })
}

async function mountOnboarding(t: TestContext, storage: ReturnType<typeof makeStorage>, auth: any) {
  const f = fixture(t, storage)
  const replaces: string[] = []
  const { vm } = f.component(ONBOARDING, {
    'vue-router': { useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }) },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/auth': { logout: async () => {} },
  })
  await flush()
  await flush()
  await flush()
  return { f, vm, replaces }
}

function renderVm(vm: any): VNode[] {
  return renderWith(vm, renderOnboarding)
}

function textOfNode(node: VNode): string {
  return typeof node.children === 'string' ? node.children : ''
}

function textOf(nodes: VNode[]): string {
  return nodes.map(textOfNode).join(' ')
}

function hasClass(node: VNode, className: string): boolean {
  const value = node.props?.class
  if (typeof value === 'string') return value.split(/\s+/).includes(className)
  if (Array.isArray(value)) return value.some(v => typeof v === 'string' && v.split(/\s+/).includes(className))
  return false
}

function findInviteAction(nodes: VNode[]): VNode | undefined {
  return nodes.find((n) => {
    const text = textOf(flatten(n))
    return text.includes(INVITATIONS_KEY) && typeof n.props?.onClick === 'function'
  })
}

function findSettingsEntry(nodes: VNode[]): VNode | undefined {
  return nodes.find(n => n.type === 'button' && hasClass(n, 'settings-entry'))
}

// F3-1（预期红）：冷启动未投影（singleTenant 默认 false）+ /auth/me 失败时，
// 失败分支仍必须给出「查看邀请」入口。
test('F3-1 冷启动 /auth/me 失败时未投影用户仍有邀请入口', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({
    singleTenant: false,
    refreshFromAuthMe: async () => false,
  })
  const { vm } = await mountOnboarding(t, storage, auth)
  assert.equal(vm.policyLoadFailed, true, '前置：/auth/me 失败进入失败分支')

  const nodes = renderVm(vm)
  const invite = findInviteAction(nodes)
  assert.ok(invite,
    `模式未知（singleTenant=false 且未投影）时失败分支仍必须展示「查看邀请」，实际文本=${JSON.stringify(textOf(nodes))}`)
  invite!.props!.onClick()
  assert.equal(vm.invitationsVisible, true, '点击「查看邀请」应打开收件箱')
})

// F3-2（守卫，预期绿）：已确认单租户时失败分支邀请入口保持可用。
test('F3 守卫：已确认单租户时失败分支邀请入口可用', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({ singleTenant: true, refreshFromAuthMe: async () => false })
  const { vm } = await mountOnboarding(t, storage, auth)
  assert.equal(vm.policyLoadFailed, true)
  assert.ok(findInviteAction(renderVm(vm)), '已确认单租户时失败分支邀请入口必须保留')
})

// F3-3（守卫，预期绿）：失败分支仍展示重试入口。
test('F3 守卫：失败分支仍展示重试', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({ singleTenant: false, refreshFromAuthMe: async () => false })
  const { vm } = await mountOnboarding(t, storage, auth)
  const nodes = renderVm(vm)
  assert.ok(textOf(nodes).includes('workspaceOnboarding.retry'), '失败分支必须保留重试入口')
})

// F4-1（预期红）：canAccessAllTenants 但非系统管理员的无空间用户不得看到
// 手动「进入系统设置」入口（点进去会 403）。
test('F4-1 非系统管理员（仅 canAccessAllTenants）不显示手动设置入口', async t => {
  // 预先置一次性标记，避免自动跳转干扰手动入口断言。
  const storage = makeStorage({ [AUTO_REDIRECT_KEY]: 'true' })
  const auth = onboardingAuth({ singleTenant: true, isSystemAdmin: false, canAccessAllTenants: true })
  const { vm } = await mountOnboarding(t, storage, auth)

  const entry = findSettingsEntry(renderVm(vm))
  assert.equal(entry, undefined,
    'Settings 的 system-global 分区只认 isSystemAdmin；仅 canAccessAllTenants 的用户点进手动入口会 403，必须隐藏')
})

// F4-2（守卫，预期绿）：系统管理员保留手动设置入口。
test('F4 守卫：系统管理员保留手动设置入口', async t => {
  const storage = makeStorage({ [AUTO_REDIRECT_KEY]: 'true' })
  const auth = onboardingAuth({ singleTenant: true, isSystemAdmin: true, canAccessAllTenants: false })
  const { vm } = await mountOnboarding(t, storage, auth)

  const entry = findSettingsEntry(renderVm(vm))
  assert.ok(entry, '系统管理员应保留手动进入系统设置的入口')
  assert.ok(textOf(flatten(entry!)).includes(SETTINGS_KEY))
})

// R12-R1 / L2（预期红，06-review-logic-R12 L2）：自动跳转条件比 F4 手动入口宽，
// 仅 canAccessAllTenants 的非系统管理员无成员记录时会被自动送到 system-global，
// 进入后 403。期望：自动跳转与手动入口一致，收紧为 isSystemAdmin。
test('L2-1 仅 canAccessAllTenants 的非系统管理员不自动跳系统设置', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({
    singleTenant: true,
    isSystemAdmin: false,
    canAccessAllTenants: true,
  })
  const { replaces } = await mountOnboarding(t, storage, auth)

  assert.ok(!replaces.includes('/platform/settings?section=system-global'),
    `仅 canAccessAllTenants 的用户不得被自动送到 system-global（会 403）；实际跳转=${JSON.stringify(replaces)}`)
  assert.equal(storage.getItem(AUTO_REDIRECT_KEY), null,
    '不得为不合法的自动跳转写入一次性标记')
})

// L2 守卫（预期绿）：系统管理员仍自动跳转系统设置（行为与现状一致）。
test('L2 守卫：系统管理员仍自动跳系统设置', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({
    singleTenant: true,
    isSystemAdmin: true,
    canAccessAllTenants: false,
  })
  const { replaces } = await mountOnboarding(t, storage, auth)

  assert.ok(replaces.includes('/platform/settings?section=system-global'),
    `系统管理员无成员记录时应自动落到系统设置；实际跳转=${JSON.stringify(replaces)}`)
  assert.equal(storage.getItem(AUTO_REDIRECT_KEY), 'true',
    '合法自动跳转应写入一次性标记')
})

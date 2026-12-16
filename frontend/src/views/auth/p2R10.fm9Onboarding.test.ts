/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M9）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（views/auth/WorkspaceOnboarding.vue）：
 *   - :136 自动跳转标记按 tab 而非会话；
 *   - :143 邀请计数请求失败（store 吞错、停在 0）也自动跳设置页；
 *   - :169 自动跳转后再回引导页，没有手动重新进入设置的入口；
 *   - :34-35 提示用户点「查看邀请」，但该按钮只在 policy 成功分支渲染，
 *     /auth/me 失败时受限用户看不到入口。
 *
 * 期望：
 *   - 邀请计数失败不跳设置页（成功且为 0 才跳）；
 *   - 自动跳转后仍保留一个可手动进入系统设置的入口；
 *   - policy 加载失败分支也能看到并使用「查看邀请」；
 *   - 会话失效（clearAuthStorage）时自动跳转标记一并清理，下一次登录
 *     重新获得一次自动跳转机会。
 *
 * 预期红（当前 HEAD）：计数失败仍跳；无手动入口；失败分支无邀请按钮；
 * clearAuthStorage 不清 onboarding 标记。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import {
  compileTemplate, renderWith, type VNode,
} from '../../views/singleTenantSurfaces.helpers.ts'

const ONBOARDING = new URL('./WorkspaceOnboarding.vue', import.meta.url)
const AUTH_REFRESH = new URL('../../utils/authRefresh.ts', import.meta.url)

const AUTO_REDIRECT_KEY = 'weknora_onboarding_auto_settings_redirected'
const SETTINGS_PATH = '/platform/settings?section=system-global'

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
  refreshFromAuthMe?: () => Promise<boolean>
  fetchPendingInvitationCount?: () => Promise<boolean>
}

function onboardingAuth(options: AuthOptions = {}) {
  return vue.reactive({
    singleTenant: true,
    canCreateTenant: false,
    accessRevoked: false,
    pendingInvitationCount: 0,
    hasValidTenant: false,
    isSystemAdmin: true,
    canAccessAllTenants: true,
    memberships: [] as unknown[],
    user: { id: 'p2-r10-fm9', is_system_admin: true, can_access_all_tenants: true },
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

function nodeText(nodes: VNode[]): string {
  return nodes
    .map(n => (typeof n.children === 'string' ? n.children : ''))
    .join(' ')
}

function findSettingsEntry(nodes: VNode[]): VNode | undefined {
  return nodes.find((n) => {
    const text = nodeText([n]).toLowerCase()
    const to = typeof n.props?.to === 'string' ? n.props.to : ''
    return text.includes('settings') || to.includes('/platform/settings')
  })
}

// F-M9-2（预期红）：邀请计数失败（返回 false）时不得自动跳设置页。
test('F-M9-2 邀请计数失败不自动跳设置页', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({ fetchPendingInvitationCount: async () => false })
  const { replaces } = await mountOnboarding(t, storage, auth)

  const settingsRedirects = replaces.filter(path => path.startsWith('/platform/settings'))
  assert.deepEqual(settingsRedirects, [],
    `邀请计数失败时不能把管理员跳去设置页（会把待处理邀请藏起来），实际 replaces=${JSON.stringify(replaces)}`)
})

// 守卫（预期绿）：计数成功且为 0 时保留一次自动跳转。
test('F-M9 守卫：计数成功且为 0 时自动跳转一次', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({ fetchPendingInvitationCount: async () => true })
  const { replaces } = await mountOnboarding(t, storage, auth)
  assert.ok(replaces.includes(SETTINGS_PATH),
    `计数成功且无邀请时应自动跳转系统设置，实际 replaces=${JSON.stringify(replaces)}`)
})

// F-M9-3（预期红）：自动跳转用掉后，引导页仍需提供手动进入设置的入口。
test('F-M9-3 自动跳转后保留手动进入系统设置的入口', async t => {
  const storage = makeStorage({ [AUTO_REDIRECT_KEY]: 'true' })
  const auth = onboardingAuth()
  const { vm, replaces } = await mountOnboarding(t, storage, auth)

  const nodes = renderVm(vm)
  const entry = findSettingsEntry(nodes)
  assert.ok(entry, '自动跳转已用过时，符合条件的管理员必须能在引导页手动进入系统设置')
  if (typeof entry!.props?.to === 'string') {
    assert.ok(entry!.props.to.includes('/platform/settings'))
    return
  }
  assert.equal(typeof entry!.props?.onClick, 'function', '手动入口应有可点击动作')
  await entry!.props!.onClick()
  assert.ok(replaces.some(path => path.startsWith('/platform/settings')),
    `点击手动入口后应进入系统设置，实际 replaces=${JSON.stringify(replaces)}`)
})

// F-M9-4（预期红）：/auth/me 失败时受限用户仍能看到「查看邀请」入口。
test('F-M9-4 policy 失败分支可见「查看邀请」', async t => {
  const storage = makeStorage()
  const auth = onboardingAuth({ refreshFromAuthMe: async () => false })
  const { vm } = await mountOnboarding(t, storage, auth)
  assert.equal(vm.policyLoadFailed, true, '前置：/auth/me 失败进入失败分支')

  const nodes = renderVm(vm)
  const invite = nodes.find((n) => {
    const text = nodeText([n])
    return text.includes('workspaceOnboarding.invitations') && typeof n.props?.onClick === 'function'
  })
  assert.ok(invite, 'policy 加载失败时用户看到「查看邀请」提示，但按钮不可达；失败分支必须保留邀请入口')
  invite!.props!.onClick()
  assert.equal(vm.invitationsVisible, true, '点击后应打开邀请收件箱')
})

// F-M9-1（预期红）：会话失效清存储时，自动跳转标记一并清理。
// P2-R10-OIDC-7D2A：WorkspaceOnboarding 实际写 sessionStorage（:186/:210），
// 而 clearAuthStorage 只遍历 localStorage；必须按实际存储清理。
test('F-M9-1 clearAuthStorage 清理会话级自动跳转标记（sessionStorage）', t => {
  const local = makeStorage()
  const session = makeStorage({ [AUTO_REDIRECT_KEY]: 'true' })
  const f = fixture(t, local, session)
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {})
  clearAuthStorage()
  assert.equal(session.getItem(AUTO_REDIRECT_KEY), null,
    '自动跳转标记写在 sessionStorage；会话失效（refresh 失败清会话）后必须清掉，下一次登录重新获得跳转机会')
})

// F-M9-1-b（预期红）：同一标签页重新登录后不得再带旧会话的跳转标记。
test('F-M9-1 同标签页重登：清理后引导页重新获得自动跳转机会', async t => {
  const local = makeStorage()
  const session = makeStorage({ [AUTO_REDIRECT_KEY]: 'true' })
  const f = fixture(t, local, session)
  const { clearAuthStorage } = f.evaluate(readFileSync(AUTH_REFRESH, 'utf8'), {})
  clearAuthStorage()

  // 清理后在同一 tab 重新走引导页：标记已消失，管理员应重新获得一次自动跳转。
  const replaces: string[] = []
  const auth = onboardingAuth()
  f.component(ONBOARDING, {
    'vue-router': { useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }) },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/auth': { logout: async () => {} },
  })
  await flush()
  await flush()
  await flush()

  assert.ok(replaces.includes(SETTINGS_PATH),
    `清理会话后同标签页重登必须重新获得自动跳转机会，实际 replaces=${JSON.stringify(replaces)}`)
})

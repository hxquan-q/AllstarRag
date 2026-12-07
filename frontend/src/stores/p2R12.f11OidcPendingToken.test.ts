/**
 * P2 fix_round 12 红阶段（R12-B，F11 App.vue OIDC 入口）。
 *
 * 契约（06-review-fixes.md「F11 契约」）：
 *   App.vue OIDC：`weknora_pending_invite_token` 只在兑换成功后移除；
 *   失败按 reason 提示，already_in_space / membership_changed 保留 token，
 *   invitation_invalid 可清除。
 *
 * 用真实 zh-CN locale 文案断言语义（新键缺失时 t 回退为键名 → 预期红）。
 *
 * 预期红（当前 HEAD=e80a6694b）：兑换前无条件移除 token，且所有失败一律
 * invalidBody。守卫例（成功移除/成功提示、410 原提示）预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../test-utils/vueFixture.ts'
import { LOCALE_BUNDLES, getLocaleValueAtPath } from '../i18n/localeKeyAudit.ts'

const APP = new URL('../App.vue', import.meta.url)
const PENDING_KEY = 'weknora_pending_invite_token'
const ZH = LOCALE_BUNDLES['zh-CN']

function localeText(key: string): string {
  const value = getLocaleValueAtPath(ZH, key)
  return typeof value === 'string' ? value : key
}

const INVITE_INVALID_BODY = localeText('inviteRegister.invalidBody')
const INVITE_JOINED = localeText('inviteRegister.joined')

function makeT() {
  return (key: string, params?: Record<string, unknown>) => {
    const raw = localeText(key)
    if (!params) return raw
    return raw.replace(/\{(\w+)\}/g, (_match, name: string) => String(params[name] ?? `{${name}}`))
  }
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

interface Message {
  type: 'success' | 'warning' | 'error'
  text: string
}

function oidcUserResponse() {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r12-f11-oidc', username: 'p2-r12-f11-oidc',
        email: 'p2-r12-f11-oidc@example.com', tenant_id: 10024,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: 10024, name: '默认空间' },
      memberships: [{ tenant_id: 10024, tenant_name: '默认空间', role: 'viewer' }],
      single_tenant: true,
      capabilities: {},
    },
  }
}

async function flushTimes(times: number) {
  for (let i = 0; i < times; i++) await flush()
}

function mountApp(t: TestContext, acceptResult: Record<string, unknown>) {
  const storage = makeStorage({ [PENDING_KEY]: 'r12b-oidc-token' })
  const f = fixture(t, storage, storage)
  ;(f.window as any).location = { hash: '' }
  const messages: Message[] = []
  const replaces: string[] = []
  const auth = vue.reactive({
    isLoggedIn: false,
    singleTenant: true,
    singleTenantProjected: true,
    hasValidTenant: true,
    setToken() {},
    setRefreshToken() {},
    setSelectedTenant() {},
    setUser() {},
    setTenant() {},
    setMemberships() {},
    setCanCreateTenant() {},
    setSingleTenant() {},
    setAccessRevoked() {},
    markSingleTenantProjected() {},
    fetchPendingInvitationCount() {},
    logout() {},
    acceptInvitationByTokenAndRefresh: async () => acceptResult,
  })
  const { vm } = f.component(APP, {
    'vue-router': {
      useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }),
    },
    'vue-i18n': {
      useI18n: () => ({ t: makeT(), tm: makeT(), locale: vue.ref('zh-CN') }),
    },
    'tdesign-vue-next': {
      MessagePlugin: {
        success: (text: string) => messages.push({ type: 'success', text }),
        warning: (text: string) => messages.push({ type: 'warning', text }),
        error: (text: string) => messages.push({ type: 'error', text }),
      },
      NotifyPlugin: { info() {}, error() {}, success() {} },
    },
    'tdesign-vue-next/esm/locale/en_US': { default: {} },
    'tdesign-vue-next/esm/locale/zh_CN': { default: {} },
    'tdesign-vue-next/esm/locale/ko_KR': { default: {} },
    'tdesign-vue-next/esm/locale/ja_JP': { default: {} },
    'tdesign-vue-next/esm/locale/ru_RU': { default: {} },
    'tdesign-vue-next/esm/locale/zh_TW': { default: {} },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ singleTenant: false, loaded: false, refresh() {}, reset() {} }),
    },
    '@/stores/settings': {
      useSettingsStore: () => ({ isAutoCheckUpdateEnabled: false }),
    },
    '@/config/customerAccess': { isCustomerViewer: () => false },
    '@/api/auth': {
      getCurrentUser: async () => oidcUserResponse(),
      userInfoFromApi: (u: any, fallbackTenantId?: string | number | null) => ({
        ...u,
        tenant_id: String(u?.tenant_id ?? fallbackTenantId ?? ''),
      }),
    },
    '@/utils/tenantSwitch': { consumePendingTenantSwitchToast: () => null },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: () => '', roleIcon: () => '' }),
    },
    '@/utils/loginNotify': { notifyLoginSuccess() {} },
    '@/utils/workspaceNotifyContent': { renderWorkspaceNotifyContent: () => '' },
  })
  return { vm, storage, messages, replaces }
}

function lastWarning(messages: Message[]): string {
  const warnings = messages.filter(m => m.type === 'warning')
  assert.ok(warnings.length > 0, '失败必须给出用户提示')
  return warnings[warnings.length - 1].text
}

// F11-O1（守卫，预期绿）：兑换成功后移除暂存 token 并提示已加入。
test('F11 守卫：OIDC 兑换成功后移除暂存 token', async t => {
  const { vm, storage, messages } = mountApp(t, { ok: true, tenantId: 10024 })
  await flushTimes(2)
  await vm.persistOIDCLoginResponse({ token: 'oidc-jwt' })
  await flushTimes(2)

  assert.equal(storage.getItem(PENDING_KEY), null, '成功后必须移除 weknora_pending_invite_token')
  assert.ok(messages.some(m => m.type === 'success' && m.text === INVITE_JOINED),
    `成功后应提示「${INVITE_JOINED}」；实际: ${JSON.stringify(messages)}`)
})

// F11-O2（预期红）：已属其他空间失败 → 保留暂存 token，并给专属提示。
test('F11-O2 OIDC 已属其他空间保留 token 并给专属提示', async t => {
  const { vm, storage, messages } = mountApp(t, { ok: false, reason: 'already_in_space' })
  await flushTimes(2)
  await vm.persistOIDCLoginResponse({ token: 'oidc-jwt' })
  await flushTimes(2)

  assert.equal(storage.getItem(PENDING_KEY), 'r12b-oidc-token',
    'already_in_space 说明链接仍有效，失败时不得移除暂存 token')
  const text = lastWarning(messages)
  assert.match(text, /已属|其他空间/,
    `OIDC 入口必须按 reason 说明已属其他空间；实际提示: ${text}`)
  assert.match(text, /链接/, `提示应说明链接仍有效；实际提示: ${text}`)
})

// F11-O3（预期红）：成员变化失败 → 保留暂存 token，提示刷新/重试。
test('F11-O3 OIDC 成员变化保留 token 并提示刷新重试', async t => {
  const { vm, storage, messages } = mountApp(t, { ok: false, reason: 'membership_changed' })
  await flushTimes(2)
  await vm.persistOIDCLoginResponse({ token: 'oidc-jwt' })
  await flushTimes(2)

  assert.equal(storage.getItem(PENDING_KEY), 'r12b-oidc-token',
    'membership_changed 说明链接仍有效，失败时不得移除暂存 token')
  const text = lastWarning(messages)
  assert.match(text, /刷新|重试/,
    `OIDC 入口必须按 reason 提示刷新/重试；实际提示: ${text}`)
})

// F11-O4（守卫，预期绿）：410 链接失效可清除 token，并保持原失效提示。
test('F11 守卫：OIDC 410 可清除 token 并保持原提示', async t => {
  const { vm, storage, messages } = mountApp(t, { ok: false, reason: 'invitation_invalid' })
  await flushTimes(2)
  await vm.persistOIDCLoginResponse({ token: 'oidc-jwt' })
  await flushTimes(2)

  assert.equal(storage.getItem(PENDING_KEY), null, 'invitation_invalid 允许清除失效链接的暂存 token')
  assert.equal(lastWarning(messages), INVITE_INVALID_BODY, '410 必须保持原失效提示')
})

// R12-R1 / OQ2（预期红，06-review-spec-R12 OQ2）：reason=error（网络/5xx）在
// OIDC 入口不得回落 invalidBody；需专用「网络异常，请稍后重试，链接仍有效」提示，
// 并保留待兑换 token（当前 token 保留已正确，提示应红）。
test('OQ2-2 OIDC 网络/5xx 失败给出专用提示并保留暂存 token', async t => {
  const { vm, storage, messages } = mountApp(t, { ok: false, reason: 'error' })
  await flushTimes(2)
  await vm.persistOIDCLoginResponse({ token: 'oidc-jwt' })
  await flushTimes(2)

  assert.equal(storage.getItem(PENDING_KEY), 'r12b-oidc-token',
    '网络失败说明链接仍有效，不得移除暂存 token')
  const text = lastWarning(messages)
  assert.match(text, /网络|稍后/,
    `OIDC 入口网络/5xx 必须说明是网络异常；实际提示: ${text}`)
  assert.match(text, /重试/, `提示应引导稍后重试；实际提示: ${text}`)
  assert.match(text, /链接/, `提示应说明邀请链接仍有效；实际提示: ${text}`)
  assert.match(text, /有效/, `提示应说明邀请链接仍有效；实际提示: ${text}`)
  assert.notEqual(text, INVITE_INVALID_BODY,
    '网络/5xx 不得回落为「链接/邀请失效」通用提示')
})

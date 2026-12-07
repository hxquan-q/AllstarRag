/**
 * P2 fix_round 12 红阶段（R12-B，F11 Login.vue 提示）。
 *
 * 契约（06-review-fixes.md「F11 契约」）：
 *   Login.vue 按 reason 提示：
 *   - already_in_space：说明账号已属其他空间、链接仍有效、请换被邀请账号或先离开原空间；
 *   - membership_changed：提示刷新/重试、链接仍有效；
 *   - invitation_invalid：保持原失效提示；
 *   失败时不得清掉邀请 banner/token。
 *
 * 用真实 zh-CN locale 文案断言语义（新键缺失时 t 回退为键名 → 预期红），
 * 不绑定具体新键名，给 ② 留命名自由。
 *
 * 预期红（当前 HEAD=e80a6694b）：所有失败一律 invalidBody，三类原因无法区分。
 * 守卫例（成功/410 原提示）预期绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { LOCALE_BUNDLES, getLocaleValueAtPath } from '../../i18n/localeKeyAudit.ts'

const LOGIN = new URL('./Login.vue', import.meta.url)
const ZH = LOCALE_BUNDLES['zh-CN']

function localeText(key: string): string {
  const value = getLocaleValueAtPath(ZH, key)
  return typeof value === 'string' ? value : key
}

const INVITE_INVALID_BODY = localeText('inviteRegister.invalidBody')
const INVITE_INVALID_TITLE = localeText('inviteRegister.invalidTitle')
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

interface MountOptions {
  token: string
  isLoggedIn: boolean
  acceptResult: Record<string, unknown>
  lookupReject?: boolean
  refreshFromAuthMe?: () => Promise<boolean>
}

async function flushTimes(times: number) {
  for (let i = 0; i < times; i++) await flush()
}

async function mountLogin(t: TestContext, options: MountOptions) {
  const storage = makeStorage()
  const f = fixture(t, storage)
  const messages: Message[] = []
  const replaces: string[] = []
  const auth = vue.reactive({
    isLoggedIn: options.isLoggedIn,
    refreshFromAuthMe: options.refreshFromAuthMe ?? (async () => true),
    acceptInvitationByTokenAndRefresh: async () => options.acceptResult,
    setLiteMode() {},
  })
  const { vm } = f.component(LOGIN, {
    'vue-router': {
      useRoute: () => ({ query: { token: options.token } }),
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
    },
    '@/stores/auth': {
      useAuthStore: () => auth,
      persistLoginResponseToStore() {},
    },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: () => '', roleIcon: () => '' }),
    },
    '@/utils/loginNotify': { notifyLoginSuccess() {} },
    '@/api/auth': {
      login: async () => ({ success: false }),
      autoSetup: async () => ({ success: false }),
      getInvitationByToken: options.lookupReject
        ? async () => { throw new Error('lookup failed') }
        : async () => ({ success: true, data: { tenant_name: '被邀请空间' } }),
      getAuthConfig: async () => ({ registration_mode: 'invite_only' }),
    },
    '@/brand': {
      applyDocumentBrand() {},
      brandConfig: { logoUrl: '/brand/allstar-logo.png', productName: '小爱', loginSubtitle: 'sub', logoWidth: 120 },
    },
  })
  await flushTimes(5)
  return { vm, messages, replaces, storage }
}

function lastWarning(messages: Message[]): string {
  const warnings = messages.filter(m => m.type === 'warning')
  assert.ok(warnings.length > 0, '失败必须给出用户提示')
  return warnings[warnings.length - 1].text
}

// F11-L1（预期红）：409 已属其他空间 → 说明已属其他空间 + 链接仍有效 + 换账号/离开。
test('F11-L1 已属其他空间给出专属提示并保留邀请上下文', async t => {
  const { vm, messages } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'already_in_space' },
  })
  assert.ok(vm.inviteLookup, '前置：邀请 banner 已加载')

  await vm.acceptAndEnter('r12b-login-token')
  const text = lastWarning(messages)
  assert.match(text, /已属|其他空间/,
    `已属其他空间的 409 必须明确说明；实际提示: ${text}`)
  assert.match(text, /链接/,
    `提示必须说明链接仍有效（不是重发/失效）；实际提示: ${text}`)
  assert.match(text, /离开|换/,
    `提示必须引导换被邀请账号或先离开原空间；实际提示: ${text}`)
  assert.equal(vm.inviteToken, 'r12b-login-token', '失败不得清掉邀请 token')
  assert.ok(vm.inviteLookup, '失败不得清掉邀请 banner')
})

// F11-L2（预期红）：其他 409 → 刷新/重试 + 链接仍有效，且保留邀请上下文。
test('F11-L2 成员变化提示刷新重试并保留邀请上下文', async t => {
  const { vm, messages } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'membership_changed' },
  })
  await vm.acceptAndEnter('r12b-login-token')
  const text = lastWarning(messages)
  assert.match(text, /刷新|重试/,
    `成员变化的 409 必须提示刷新/重试；实际提示: ${text}`)
  assert.match(text, /有效/,
    `提示必须说明链接仍有效；实际提示: ${text}`)
  assert.equal(text, lastWarning(messages))
  assert.notEqual(text, INVITE_INVALID_BODY,
    '成员变化不得压成「链接失效」通用提示')
  assert.equal(vm.inviteToken, 'r12b-login-token', '失败不得清掉邀请 token')
  assert.ok(vm.inviteLookup, '失败不得清掉邀请 banner')
})

// F11-L3（守卫，预期绿）：410 保持原失效提示。
test('F11 守卫：410 保持原失效提示', async t => {
  const { vm, messages } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'invitation_invalid' },
  })
  await vm.acceptAndEnter('r12b-login-token')
  assert.equal(lastWarning(messages), INVITE_INVALID_BODY,
    '410 必须保持原「链接已失效」提示')
  assert.ok(vm.inviteLookup, '前置：banner 保留（410 不要求清）')
})

// F11-L4（预期红）：lookup 失败后的已登录兜底也要按 reason 区分，
// 已属其他空间不得再显示「链接已失效」，且保留 token。
test('F11-L4 lookup 失败兜底对已属其他空间给出专属提示', async t => {
  const { vm } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: true,
    lookupReject: true,
    acceptResult: { ok: false, reason: 'already_in_space' },
  })
  const text = String(vm.inviteLookupError ?? '')
  assert.match(text, /已属|其他空间/,
    `lookup 失败兜底遇到 409 原因码 2400 时必须说明已属其他空间；实际: ${text}`)
  assert.notEqual(text, INVITE_INVALID_TITLE, '不得压成通用「链接已失效」')
  assert.equal(vm.inviteToken, 'r12b-login-token', '失败不得清掉邀请 token')
})

// F11-L5（守卫，预期绿）：lookup 失败兜底遇到 410 仍显示原失效标题。
test('F11 守卫：lookup 失败兜底 410 保持原失效标题', async t => {
  const { vm } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: true,
    lookupReject: true,
    acceptResult: { ok: false, reason: 'invitation_invalid' },
  })
  assert.equal(String(vm.inviteLookupError ?? ''), INVITE_INVALID_TITLE,
    '410 兜底必须保持原「邀请链路已失效」标题')
})

// F11-L6（守卫，预期绿）：兑换成功提示已加入并进入平台。
test('F11 守卫：兑换成功提示已加入', async t => {
  const { vm, messages, replaces } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: true, tenantId: 10024, tenantName: '默认空间' },
  })
  await vm.acceptAndEnter('r12b-login-token')
  assert.ok(messages.some(m => m.type === 'success' && m.text === INVITE_JOINED),
    `成功后应提示「${INVITE_JOINED}」；实际: ${JSON.stringify(messages)}`)
  assert.ok(replaces.includes('/platform/knowledge-bases'), '成功后应进入平台')
})

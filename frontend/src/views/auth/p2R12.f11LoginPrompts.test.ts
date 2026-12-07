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
  acceptResult?: Record<string, unknown>
  /** 依次返回的兑换结果（用于「失败后重试」场景）；优先于 acceptResult。 */
  acceptResults?: Array<Record<string, unknown>>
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
  const acceptCalls: string[] = []
  let acceptIndex = 0
  const auth = vue.reactive({
    isLoggedIn: options.isLoggedIn,
    refreshFromAuthMe: options.refreshFromAuthMe ?? (async () => true),
    acceptInvitationByTokenAndRefresh: async (token: string) => {
      acceptCalls.push(token)
      if (options.acceptResults && options.acceptResults.length > 0) {
        const next = options.acceptResults[Math.min(acceptIndex, options.acceptResults.length - 1)]
        acceptIndex += 1
        return next
      }
      return options.acceptResult ?? { ok: false, reason: 'error' }
    },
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
  return { vm, messages, replaces, storage, acceptCalls }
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

// R12-D（F11b，Codex P2-R12-F11-RETRY-18C7）：membership_changed 提示刷新/重试，
// acceptAndEnter 的 finally 却无条件跳走，丢掉邀请落地页与 query token，用户没有
// 实际重试入口。期望：该原因不跳转，保留 banner/token，调用方可再次发起兑换。
test('F11b-1 membership_changed 留在邀请落地页且可再次兑换', async t => {
  const token = 'r12b-login-token'
  const { vm, messages, replaces, acceptCalls } = await mountLogin(t, {
    token,
    isLoggedIn: false,
    acceptResults: [
      { ok: false, reason: 'membership_changed' },
      { ok: true, tenantId: 10024, tenantName: '默认空间' },
    ],
  })
  assert.ok(vm.inviteLookup, '前置：邀请 banner 已加载')

  await vm.acceptAndEnter(token)

  assert.equal(replaces.length, 0,
    `membership_changed 必须留在邀请落地页以便刷新/重试，实际已跳转: ${JSON.stringify(replaces)}`)
  assert.equal(vm.inviteToken, token, '重试需要原 query token，不得清掉')
  assert.ok(vm.inviteLookup, '重试需要邀请 banner，不得清掉')
  assert.match(lastWarning(messages), /刷新|重试/,
    '仍需提示刷新/重试')

  // 重试入口仍可触发兑换：再次调用应真正调用 API，成功后再跳转。
  await vm.acceptAndEnter(token)
  assert.equal(acceptCalls.length, 2, '失败后必须能再次触发兑换（重试入口存在）')
  assert.ok(replaces.includes('/platform/knowledge-bases'),
    '重试成功后应进入平台')
})

// R12-D 守卫（预期绿）：invitation_invalid（410）仍按现有契约跳转。
test('F11b 守卫：410 仍按现有契约跳转', async t => {
  const { vm, replaces } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'invitation_invalid' },
  })
  await vm.acceptAndEnter('r12b-login-token')
  assert.ok(replaces.includes('/platform/knowledge-bases'),
    '410 失效链接保持现有跳转契约')
})

// R12-D 守卫（预期绿）：already_in_space 当前契约跳转，保持不变。
test('F11b 守卫：already_in_space 仍保持当前跳转契约', async t => {
  const { vm, replaces } = await mountLogin(t, {
    token: 'r12b-login-token',
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'already_in_space' },
  })
  await vm.acceptAndEnter('r12b-login-token')
  assert.ok(replaces.includes('/platform/knowledge-bases'),
    'already_in_space 本轮不改跳转行为')
})

// R12-R1 / OQ2（预期红，06-review-spec-R12 OQ2）：网络错误/5xx（reason=error）
// 当前回落 invalidBody「请联系邀请人重新发送链接」，把可重试的网络问题误导成
// 链接失效。期望：专用提示「网络异常，请稍后重试，链接仍有效」，并保留 token/banner。
test('OQ2-1 Login 网络/5xx 失败给出专用提示并保留邀请上下文', async t => {
  const token = 'r12b-login-token'
  const { vm, messages } = await mountLogin(t, {
    token,
    isLoggedIn: false,
    acceptResult: { ok: false, reason: 'error' },
  })

  await vm.acceptAndEnter(token)
  const text = lastWarning(messages)
  assert.match(text, /网络|稍后/,
    `网络/5xx 失败必须说明是网络异常；实际提示: ${text}`)
  assert.match(text, /重试/, `提示应引导稍后重试；实际提示: ${text}`)
  assert.match(text, /链接/, `提示应说明邀请链接仍有效；实际提示: ${text}`)
  assert.match(text, /有效/, `提示应说明邀请链接仍有效；实际提示: ${text}`)
  assert.notEqual(text, INVITE_INVALID_BODY,
    '网络/5xx 不得回落为「链接/邀请失效」通用提示')
  assert.equal(vm.inviteToken, token, '网络失败应保留待兑换 token')
  assert.ok(vm.inviteLookup, '网络失败应保留邀请 banner')
})

// R12-R2（用户裁决 A，CP3 三次修复）：reason='error' 与 membership_changed 一样
// 是「可重试」失败，acceptAndEnter 的 finally 不得无条件跳走，否则丢掉邀请落地页
// 与 query token、没有实际重试入口。期望：不跳转、保留 banner/token，再次兑换成功。
test('R12R2-1 reason=error 留在邀请落地页且可再次兑换', async t => {
  const token = 'r12b-login-token'
  const { vm, messages, replaces, acceptCalls } = await mountLogin(t, {
    token,
    isLoggedIn: false,
    acceptResults: [
      { ok: false, reason: 'error' },
      { ok: true, tenantId: 10024, tenantName: '默认空间' },
    ],
  })
  assert.ok(vm.inviteLookup, '前置：邀请 banner 已加载')

  await vm.acceptAndEnter(token)

  assert.equal(replaces.length, 0,
    `reason=error 必须留在邀请落地页以便重试，实际已跳转: ${JSON.stringify(replaces)}`)
  assert.equal(vm.inviteToken, token, '重试需要原 query token，不得清掉')
  assert.ok(vm.inviteLookup, '重试需要邀请 banner，不得清掉')
  assert.match(lastWarning(messages), /网络|稍后/,
    'reason=error 仍需显示网络异常提示')

  // 重试入口仍可触发兑换：第二次成功后才跳转。
  await vm.acceptAndEnter(token)
  assert.equal(acceptCalls.length, 2, '失败后必须能再次触发兑换（重试入口存在）')
  assert.ok(replaces.includes('/platform/knowledge-bases'), '重试成功后应进入平台')
})

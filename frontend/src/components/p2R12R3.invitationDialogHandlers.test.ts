/**
 * P2 fix_round 12 R12-R3 前端红阶段（L2 / L3）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-FULL-2026-12-07-SUMMARY.md「建议趁热一起修的
 * low」；06-review-fixes.md「P2 R12-R3」L2/L3。
 *
 * L2：MyInvitationsDialog onAccept/onDecline 收到 409 时直出英文 err.message；
 *     P2 新增可达的 ErrMembershipChanged 英文串会漏到中文界面。期望使用本地化
 *     membershipChanged 文案。
 * L3：zh-CN membershipChanged 仍写「加入空间时…」，单租户口径下应改中性；
 *     单租户接受成功提示应使用 invitationTenantLabelKey 而非 tenant_name。
 *
 * 断言按语义（不绑定新键名）：t() 对含 membershipChanged / tenantLabel 的键
 * 返回可识别标记。当前 HEAD=ceda466f8 预期红；关闭外壳的既有行为写守卫。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { evaluate } from '../views/singleTenantSurfaces.helpers.ts'

const DIALOG = new URL('./MyInvitationsDialog.vue', import.meta.url)
const ZH_CN = new URL('../i18n/locales/zh-CN.ts', import.meta.url)

const MEMBERSHIP_MARK = '【本地化-成员变化】'
const TENANT_LABEL_MARK = '【本地化-系统】'
const RAW_409 = 'membership role changed, refresh and retry'
const STORED_TENANT_NAME = '默认空间'

type Message = { kind: 'success' | 'error'; text: string }

function makeT() {
  return (key: string, params?: { tenant?: string }) => {
    if (key.includes('membershipChanged')) return MEMBERSHIP_MARK
    if (key.includes('tenantLabel')) return TENANT_LABEL_MARK
    if (key.includes('acceptSuccess')) return `acceptSuccess:${params?.tenant ?? ''}`
    return key
  }
}

function scenario(singleTenant: boolean) {
  const messages: Message[] = []
  const MessagePlugin = {
    success: (text: string) => messages.push({ kind: 'success', text }),
    error: (text: string) => messages.push({ kind: 'error', text }),
  }
  const row = {
    id: 1, tenant_id: 10024, tenant_name: STORED_TENANT_NAME,
    role: 'viewer', status: 'pending',
  }
  const deps = {
    t: makeT(),
    MessagePlugin,
    invitations: { value: [row] },
    acting: { value: null as number | null },
    invitationTenantLabelKey: {
      value: singleTenant
        ? 'singleTenant.invitationInbox.tenantLabel'
        : 'tenantInvitation.myInbox.tenantLabel',
    },
    authStore: {
      singleTenant,
      pendingInvitationCount: 1,
      setPendingInvitationCount() {},
      refreshFromAuthMe: async () => true,
    },
  }
  return { row, messages, deps }
}

function conflict409(): never {
  const err: any = new Error(RAW_409)
  err.status = 409
  throw err
}

async function runAccept(
  singleTenant: boolean,
  acceptInvitation: (id: number) => Promise<unknown>,
) {
  const { row, messages, deps } = scenario(singleTenant)
  const onAccept = evaluate(DIALOG, ['onAccept'], 'onAccept', {
    ...deps, acceptInvitation,
  }) as (r: unknown) => Promise<void>
  await onAccept(row)
  return messages
}

// L2-1（预期红）：接受邀请 409 必须用本地化 membershipChanged，不得直出英文。
test('L2-1 收件箱接受 409 使用本地化 membershipChanged', async () => {
  const messages = await runAccept(true, async () => conflict409())
  assert.equal(messages.length, 1, `应只提示一次，实际 ${JSON.stringify(messages)}`)
  assert.equal(messages[0]!.kind, 'error')
  assert.equal(messages[0]!.text, MEMBERSHIP_MARK,
    `409 必须使用本地化 membershipChanged，不得直出英文 err.message；实际=${messages[0]!.text}`)
})

// L2-2（预期红）：拒绝邀请 409 同口径。
test('L2-2 收件箱拒绝 409 使用本地化 membershipChanged', async () => {
  const { row, messages, deps } = scenario(true)
  const onDecline = evaluate(DIALOG, ['onDecline'], 'onDecline', {
    ...deps,
    declineInvitation: async () => conflict409(),
  }) as (r: unknown) => Promise<void>
  await onDecline(row)
  assert.equal(messages.length, 1)
  assert.equal(messages[0]!.kind, 'error')
  assert.equal(messages[0]!.text, MEMBERSHIP_MARK,
    `409 必须使用本地化 membershipChanged，不得直出英文 err.message；实际=${messages[0]!.text}`)
})

// 按对象块定位 membershipChanged：不能只匹配文件中第一个同名键（收件箱键
// 通常排在 inviteRegister 之前，会把分享链接键的回归漏掉）。
function extractMembershipChangedInBlock(source: string, blockName: string): string | undefined {
  const blockStart = source.indexOf(`${blockName}: {`)
  if (blockStart < 0) return undefined
  const matched = source.slice(blockStart).match(/membershipChanged:\s*'([^']*)'/)
  return matched?.[1]
}

// L3-1（预期红）：zh-CN 分享链接键 inviteRegister.membershipChanged 改中性措辞，
// 不再说「加入空间时…」。必须按 inviteRegister 块定位，避免匹配到收件箱键。
test('L3-1 zh-CN 分享链接 membershipChanged 改中性措辞', () => {
  const source = readFileSync(ZH_CN, 'utf8')
  const shareCopy = extractMembershipChangedInBlock(source, 'inviteRegister')
  assert.ok(shareCopy, 'zh-CN 应定义 inviteRegister.membershipChanged')
  assert.ok(!shareCopy!.includes('加入空间'),
    `inviteRegister.membershipChanged 仍写「加入空间时…」，应收敛为中性措辞：${shareCopy}`)
})

// L3-2（预期红）：单租户接受成功提示用本地化系统标签，不用存储的 tenant_name。
test('L3-2 单租户接受成功提示使用本地化系统标签', async () => {
  const messages = await runAccept(true, async () => ({ success: true }))
  assert.equal(messages.length, 1)
  assert.equal(messages[0]!.kind, 'success')
  assert.ok(!messages[0]!.text.includes(STORED_TENANT_NAME),
    `单租户接受成功提示不得显示存储的空间名「${STORED_TENANT_NAME}」；实际=${messages[0]!.text}`)
  assert.ok(messages[0]!.text.includes(TENANT_LABEL_MARK),
    `单租户接受成功提示应使用 invitationTenantLabelKey；实际=${messages[0]!.text}`)
})

// L3 守卫（预期绿）：关闭外壳时接受成功提示保留存储的空间名。
test('L3 守卫：关闭外壳保留存储的空间名', async () => {
  const messages = await runAccept(false, async () => ({ success: true }))
  assert.equal(messages.length, 1)
  assert.equal(messages[0]!.kind, 'success')
  assert.ok(messages[0]!.text.includes(STORED_TENANT_NAME),
    `关闭外壳时应保留存储空间名；实际=${messages[0]!.text}`)
})

// ---------------------------------------------------------------------------
// R12-R4 / L2b（Codex P2-R12-INBOX409）：收件箱 409 不能复用分享链接文案。
//
// 收件箱的 409 可能是实名邀请已过期 / 已被另一端处理 / 已属其他空间，不能
// 承诺「邀请链接仍然有效」。期望收件箱专用中性文案「邀请状态已变化，请刷新
// 收件箱后重试。」；分享链接流程（Login/F11）仍保留 inviteRegister.membershipChanged。
// ---------------------------------------------------------------------------

const LOGIN = new URL('../views/auth/Login.vue', import.meta.url)
const INBOX_409_COPY = '邀请状态已变化，请刷新收件箱后重试。'
// 仅作为测试替身里「分享链接键」的标记，不代表 zh-CN 原文；分享文案按 L3
// 应为中性措辞，本文件不锁定其原文，只要求它存在且被 Login 使用。
const SHARE_LINK_MARK = '【分享链接-membershipChanged】'

// 只有分享链接键映射到分享标记；收件箱应使用另一个本地化键。
function inbox409T() {
  return (key: string) =>
    key === 'inviteRegister.membershipChanged' ? SHARE_LINK_MARK : INBOX_409_COPY
}

// L2b-1（预期红）：接受邀请 409 显示收件箱中性文案，不得承诺链接有效。
test('L2b-1 收件箱接受 409 使用收件箱中性文案', async () => {
  const { row, messages, deps } = scenario(true)
  const onAccept = evaluate(DIALOG, ['onAccept'], 'onAccept', {
    ...deps, t: inbox409T(), acceptInvitation: async () => conflict409(),
  }) as (r: unknown) => Promise<void>
  await onAccept(row)

  assert.equal(messages.length, 1)
  assert.equal(messages[0]!.kind, 'error')
  assert.equal(messages[0]!.text, INBOX_409_COPY,
    `收件箱 409 必须使用收件箱专用中性文案；实际=${messages[0]!.text}`)
  assert.ok(!messages[0]!.text.includes('链接仍然有效'),
    `收件箱 409 不得承诺邀请链接仍然有效；实际=${messages[0]!.text}`)
  assert.notEqual(messages[0]!.text, SHARE_LINK_MARK,
    '收件箱 409 不得复用分享链接文案 inviteRegister.membershipChanged')
})

// L2b-2（预期红）：拒绝邀请 409 同口径。
test('L2b-2 收件箱拒绝 409 使用收件箱中性文案', async () => {
  const { row, messages, deps } = scenario(true)
  const onDecline = evaluate(DIALOG, ['onDecline'], 'onDecline', {
    ...deps, t: inbox409T(), declineInvitation: async () => conflict409(),
  }) as (r: unknown) => Promise<void>
  await onDecline(row)

  assert.equal(messages.length, 1)
  assert.equal(messages[0]!.kind, 'error')
  assert.equal(messages[0]!.text, INBOX_409_COPY,
    `收件箱 409 必须使用收件箱专用中性文案；实际=${messages[0]!.text}`)
  assert.ok(!messages[0]!.text.includes('链接仍然有效'),
    `收件箱 409 不得承诺邀请链接仍然有效；实际=${messages[0]!.text}`)
  assert.notEqual(messages[0]!.text, SHARE_LINK_MARK,
    '收件箱 409 不得复用分享链接文案 inviteRegister.membershipChanged')
})

// L2b-3：zh-CN 收件箱中性文案存在，分享链接键保留且与收件箱文案不同。
test('L2b-3 zh-CN 提供收件箱 409 中性文案', () => {
  const source = readFileSync(ZH_CN, 'utf8')
  assert.ok(source.includes(INBOX_409_COPY),
    `zh-CN 应提供收件箱 409 中性文案「${INBOX_409_COPY}」`)
  const shareCopy = extractMembershipChangedInBlock(source, 'inviteRegister')
  assert.ok(shareCopy,
    'zh-CN 应保留分享链接键 inviteRegister.membershipChanged（原文案由 L3-1 约束）')
  assert.notEqual(shareCopy, INBOX_409_COPY,
    '收件箱 409 文案不得与分享链接 membershipChanged 文案相同')
})

// L2b 守卫（预期绿）：分享链接流程（Login/F11）仍用 inviteRegister.membershipChanged。
test('L2b 守卫：Login 分享链接 409 仍用 inviteRegister.membershipChanged', () => {
  const message = evaluate(
    LOGIN,
    ['invitationFailureMessage'],
    "invitationFailureMessage('membership_changed')",
    { t: (key: string) => (key === 'inviteRegister.membershipChanged' ? SHARE_LINK_MARK : key) },
  ) as string
  assert.equal(message, SHARE_LINK_MARK,
    `分享链接流程必须继续使用 inviteRegister.membershipChanged；实际=${message}`)
})

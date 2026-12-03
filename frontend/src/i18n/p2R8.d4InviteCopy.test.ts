/**
 * P2 R8 复审补修红阶段（D4，Codex P2-R8-REVIEW-1201 业务轴 C12）：
 * 区分「分享链接注册已入组」与「实名邀请登录后到收件箱接受」两种文案。
 *
 * 预期红：
 *   - registerHint（分享链接注册表单）仍要求去收件箱接受，与实际已入组不符；
 *   - 六个语言都没有「登录后到收件箱接受」的实名邀请说明。
 * 守卫：joined 成功文案存在；六个 locale 键结构一致。
 */

import assert from 'node:assert/strict'
import test from 'node:test'
import {
  LOCALE_BUNDLES,
  getLocaleValueAtPath,
  type LocaleName,
} from './localeKeyAudit.ts'

const LOCALES: LocaleName[] = ['en-US', 'zh-CN', 'zh-TW', 'ko-KR', 'ja-JP', 'ru-RU']

function flattenStrings(value: unknown, out: string[] = []): string[] {
  if (typeof value === 'string') out.push(value)
  else if (Array.isArray(value)) for (const item of value) flattenStrings(item, out)
  else if (value && typeof value === 'object') {
    for (const item of Object.values(value as Record<string, unknown>)) flattenStrings(item, out)
  }
  return out
}

function inviteStrings(locale: LocaleName): string[] {
  return flattenStrings(getLocaleValueAtPath(LOCALE_BUNDLES[locale], 'inviteRegister'))
}

// D4-1（预期红）：分享链接注册提示不得再要求去收件箱接受。
test('D4-1 分享链接注册提示说明「注册后已加入」', () => {
  const zhHint = getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], 'inviteRegister.registerHint')
  // 用 assert.fail（返回 never）做类型收窄，检查强度与 assert.equal(typeof …) 相同。
  if (typeof zhHint !== 'string') assert.fail('zh-CN 缺少 inviteRegister.registerHint')
  assert.ok(!zhHint.includes('收件箱'), `分享链接注册已直接入组，不能再指向收件箱；当前: ${zhHint}`)
  assert.ok(!zhHint.includes('待接受'), `分享链接注册不再是待接受状态；当前: ${zhHint}`)
  assert.ok(zhHint.includes('加入'), `注册提示应说明注册即加入；当前: ${zhHint}`)

  const enHint = getLocaleValueAtPath(LOCALE_BUNDLES['en-US'], 'inviteRegister.registerHint')
  assert.equal(typeof enHint, 'string')
  assert.ok(!/inbox|pending/i.test(enHint as string),
    `en-US 分享链接注册提示不得再要求 inbox/pending；当前: ${enHint}`)
  assert.ok(/join/i.test(enHint as string),
    `en-US 分享链接注册提示应说明注册即加入；当前: ${enHint}`)
})

// D4-2（预期红）：实名邀请保留「登录后到收件箱接受」说明。
test('D4-2 实名邀请文案说明「登录后到收件箱接受」', () => {
  const zhStrings = inviteStrings('zh-CN')
  assert.ok(
    zhStrings.some(text => text.includes('收件箱') && (text.includes('登录') || text.includes('登入'))),
    `zh-CN 必须为实名邀请保留“登录后到收件箱接受”的说明；当前 inviteRegister 文案:\n${zhStrings.join('\n')}`,
  )

  const enStrings = inviteStrings('en-US')
  assert.ok(
    enStrings.some(text => /inbox/i.test(text) && /log ?in|sign ?in/i.test(text)),
    `en-US 必须为实名邀请保留 inbox 说明；当前 inviteRegister 文案:\n${enStrings.join('\n')}`,
  )
})

// D4-3（守卫）：分享链接注册成功文案（已加入）在六个 locale 均存在。
test('D4-3 六个 locale 的已加入成功文案存在', () => {
  for (const locale of LOCALES) {
    const joined = getLocaleValueAtPath(LOCALE_BUNDLES[locale], 'inviteRegister.joined')
    assert.equal(typeof joined, 'string', `${locale} 缺少 inviteRegister.joined`)
    assert.ok((joined as string).trim().length > 0, `${locale}.inviteRegister.joined 不能为空`)
  }
  assert.ok(
    (getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], 'inviteRegister.joined') as string).includes('已加入'),
    'zh-CN 分享链接注册成功文案应为「已加入」口径',
  )
  assert.match(
    getLocaleValueAtPath(LOCALE_BUNDLES['en-US'], 'inviteRegister.joined') as string,
    /joined/i,
  )
})

// D4-1 守卫：六语言 inviteRegister 键结构一致。
test('D4 守卫：六 locale inviteRegister 键结构一致', () => {
  const keys = (locale: LocaleName) =>
    Object.keys((getLocaleValueAtPath(LOCALE_BUNDLES[locale], 'inviteRegister') ?? {}) as object)
      .sort()
      .join(',')
  for (const locale of LOCALES) {
    assert.equal(keys(locale), keys('en-US'), `${locale} 缺少或多出 inviteRegister 键`)
  }
})

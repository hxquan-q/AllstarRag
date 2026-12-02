/**
 * P2 R8 红阶段（C12，Codex #12）：静态文案/产物一致性。
 *
 * 契约：
 *   - 邀请页文案告诉待邀请用户如何接受（与注册落点一致）；
 *   - 封禁文案说明即时全账号影响；
 *   - 资源「mine」标签与单租户实际列表一致（本系统，而不是「我创建的」）；
 *   - 6 个 locale 同步、键引用存在；
 *   - 发布说明区分「旧会话需重登」与「无待接受邀请的正常登录」。
 *
 * 预期红：邀请文案仍写「自动加入」；封禁文案未说明即时全账号影响；
 * ResourceListToolbar 的 mine 标签仍复用 knowledgeList.sections.mine。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import {
  LOCALE_BUNDLES,
  getLocaleValueAtPath,
  type LocaleName,
} from './localeKeyAudit.ts'

const LOCALES: LocaleName[] = ['en-US', 'zh-CN', 'zh-TW', 'ko-KR', 'ja-JP', 'ru-RU']
const TOOLBAR = new URL('../components/ResourceListToolbar.vue', import.meta.url)
const RELEASE_NOTES = new URL(
  '../../../docs/devflow/single-tenant/P2-RELEASE-NOTES.md',
  import.meta.url,
)

function flattenStrings(value: unknown, out: string[] = []): string[] {
  if (typeof value === 'string') out.push(value)
  else if (Array.isArray(value)) for (const item of value) flattenStrings(item, out)
  else if (value && typeof value === 'object') {
    for (const item of Object.values(value as Record<string, unknown>)) flattenStrings(item, out)
  }
  return out
}

function inviteCopy(locale: LocaleName): string {
  const tree = getLocaleValueAtPath(LOCALE_BUNDLES[locale], 'inviteRegister')
  return flattenStrings(tree).join('\n')
}

// C12-1（预期红）：邀请页说明接受方式，与禁用 auto_accept 一致。
test('C12-1 邀请页文案说明「接受邀请」，不再承诺自动加入', () => {
  const zh = inviteCopy('zh-CN')
  assert.ok(zh.includes('接受邀请'),
    `zh-CN 邀请页必须告诉用户如何接受邀请；当前 inviteRegister 文案:\n${zh}`)
  assert.ok(zh.includes('本系统') || zh.includes('默认空间'),
    '邀请文案的落点应与单租户主系统一致')
  assert.ok(/accept/i.test(inviteCopy('en-US')),
    'en-US 邀请页必须包含接受邀请说明')
})

// C12-1 守卫：6 个 locale 的 inviteRegister 键结构一致（新文案齐全）。
test('C12-1 守卫：6 locale inviteRegister 键结构一致', () => {
  const keys = (locale: LocaleName) =>
    Object.keys((getLocaleValueAtPath(LOCALE_BUNDLES[locale], 'inviteRegister') ?? {}) as object)
      .sort()
      .join(',')
  for (const locale of LOCALES) {
    assert.equal(keys(locale), keys('en-US'), `${locale} 缺少或多出 inviteRegister 键`)
  }
})

// C12-2（预期红）：封禁文案说明即时全账号影响。
test('C12-2 封禁文案说明即时全账号影响', () => {
  const body = getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], 'userManagement.dialogs.banBody')
  assert.equal(typeof body, 'string')
  assert.ok(body.includes('立即'), `封禁文案需说明即时生效；当前: ${body}`)
  assert.ok(body.includes('所有') || body.includes('全部'),
    `封禁文案需说明影响全部空间/会话；当前: ${body}`)
})

// C12-3（预期红）：mine 标签与单租户实际列表一致（本系统）。
test('C12-3 单租户 mine 标签使用本系统口径', () => {
  const source = readFileSync(TOOLBAR, 'utf8')
  const mineBlock = source.match(/value:\s*'mine'[\s\S]{0,400}/)?.[0] ?? ''
  assert.ok(mineBlock, 'ResourceListToolbar 应包含 mine scope')

  const key = mineBlock.match(/t\('([^']+)'\)/)?.[1] ?? ''
  assert.ok(key.startsWith('singleTenant.'),
    `单租户 mine 标签必须使用 singleTenant.* 文案键（实际 ${key || '未找到'}）`)

  for (const locale of LOCALES) {
    const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], key)
    assert.equal(typeof value, 'string', `${locale} 缺少键 ${key}`)
    assert.ok((value as string).trim().length > 0, `${locale}.${key} 不能为空`)
  }
  assert.equal(getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], key), '本系统',
    '中文 mine 标签必须与本系统实际列表一致')
})

// C12-4（守卫/红）：发布说明区分旧会话重登与正常登录。
test('C12-4 发布说明区分旧会话重登与无待接受邀请的正常登录', () => {
  const notes = readFileSync(RELEASE_NOTES, 'utf8')
  assert.match(notes, /旧[^\n]{0,12}(refresh|会话)/, '发布说明必须点名旧会话')
  assert.match(notes, /重新登录/, '发布说明必须说明旧会话需要重新登录')
  assert.match(notes, /无待接受邀请|无 pending/, '发布说明必须区分无待接受邀请的正常登录')
})

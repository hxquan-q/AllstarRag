/**
 * P2 R8c 红阶段（E5 / 用户 2026-12-02 裁决「禁用开关 + 说明，不隐藏整行」）：
 * 系统设置里 `tenant.auto_accept_invitation` 在单租户下必须被禁用并显示说明，
 * 因为后端实际一律走 pending 邀请，开关不生效。
 *
 * 采用静态源码契约（与现有 SystemSettings 测试同为 node:test 纯函数/静态断言，
 * 项目没有 Vue 组件挂载设施）：
 *   - 组件读取单租户能力并据此锁定该行开关；
 *   - 渲染新的说明 i18n 键 `system.globalSettings.autoAcceptInviteLockedHint`；
 *   - zh-CN 文案含「单租户」与「待接受/不生效」语义，六个 locale 均存在该键。
 * 守卫：该行不得被隐藏（键仍保留在 tenant 分区列表）。
 */

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import {
  LOCALE_BUNDLES,
  getLocaleValueAtPath,
  type LocaleName,
} from '../../i18n/localeKeyAudit.ts'

const LOCALES: LocaleName[] = ['en-US', 'zh-CN', 'zh-TW', 'ko-KR', 'ja-JP', 'ru-RU']
const SYSTEM_SETTINGS = new URL('./SystemSettings.vue', import.meta.url)
const LOCK_HINT_KEY = 'system.globalSettings.autoAcceptInviteLockedHint'

// E5-FE-1（预期红）：单租户下 auto_accept 行的开关被锁定并渲染说明。
test('E5-FE-1 单租户下 auto_accept 开关禁用并显示说明', () => {
  const source = readFileSync(SYSTEM_SETTINGS, 'utf8')
  assert.match(source, /singleTenant/,
    'SystemSettings 必须读取单租户能力开关')

  const disabledBindings = [...source.matchAll(/:disabled="([^"]*)"/g)].map(match => match[1])
  assert.ok(
    disabledBindings.some(expr => /autoAccept/i.test(expr) && /singleTenant|locked/i.test(expr)),
    `auto_accept 行的 :disabled 必须包含单租户锁定条件；当前绑定：\n${disabledBindings.join('\n')}`,
  )
  assert.match(source, new RegExp(LOCK_HINT_KEY.replace(/\./g, '\\.')),
    '单租户下必须渲染 auto_accept 不生效的说明文案')
})

// E5-FE-2（预期红）：说明文案语义与六 locale 同步。
test('E5-FE-2 说明文案覆盖单租户与待接受/不生效语义', () => {
  const zhHint = getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], LOCK_HINT_KEY)
  if (typeof zhHint !== 'string') {
    assert.fail(`zh-CN 缺少 ${LOCK_HINT_KEY}`)
  }
  assert.ok(zhHint.includes('单租户'), `zh-CN 说明必须点明单租户；当前: ${zhHint}`)
  assert.ok(/待接受|不生效/.test(zhHint),
    `zh-CN 说明必须说明邀请待接受/开关不生效；当前: ${zhHint}`)

  for (const locale of LOCALES) {
    const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], LOCK_HINT_KEY)
    assert.equal(typeof value, 'string', `${locale} 缺少 ${LOCK_HINT_KEY}`)
    assert.ok((value as string).trim().length > 0,
      `${locale}.${LOCK_HINT_KEY} 不能为空`)
  }
})

// E5-FE-3（守卫）：按用户裁决保留整行，只禁用开关。
test('E5-FE-3 守卫：auto_accept 行保持可见（不隐藏）', () => {
  const source = readFileSync(SYSTEM_SETTINGS, 'utf8')
  assert.match(source, /'tenant\.auto_accept_invitation'/,
    'auto_accept_invitation 仍须出现在 tenant 分区列表（用禁用开关代替隐藏）')
})

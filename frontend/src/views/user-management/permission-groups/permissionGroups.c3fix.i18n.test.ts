/**
 * C3-FIX 红阶段：Codex P3-OCR-9D7C 业务轴 C-B1。
 *
 * 部门组删除确认必须说明：删除会丢失绑定**和手工成员关系**；若云之家仍有
 * 该部门，同步会重建组，但只按云之家员工的实际部门恢复（手工加入的外部
 * 账号不会回来）。本用例只锁“手工成员丢失”的语义关键词，不锁整句。
 *
 * 来源：docs/devflow/single-tenant/REVIEW-CODEX-P3-OCR-9D7C.md、06-review-fixes.md R3。
 */

import assert from 'node:assert/strict'
import test from 'node:test'
import {
  LOCALE_BUNDLES,
  getLocaleValueAtPath,
  type LocaleName,
} from '../../../i18n/localeKeyAudit.ts'

const KEY = 'userManagement.permissionGroups.deleteConfirm'

const MEMBER_LOSS_PATTERNS: Record<LocaleName, RegExp> = {
  'zh-CN': /(手工|手动)[^。；]*成员|成员[^。；]*(手工|手动)/,
  'zh-TW': /(手工|手動)[^。；]*成員|成員[^。；]*(手工|手動)/,
  'en-US': /(manual|hand[- ]?added)[^.]*member|member[^.]*(manual|hand[- ]?added)/i,
  'ja-JP': /(手動|手作業)[^。]*メンバー|メンバー[^。]*(手動|手作業)/,
  'ko-KR': /수동[^.]*(멤버|구성원)|(멤버|구성원)[^.]*수동/,
  'ru-RU': /вручную[^.]*(участник|член)|(участник|член)[^.]*вручную/i,
}

for (const locale of Object.keys(MEMBER_LOSS_PATTERNS) as LocaleName[]) {
  test(`C-B1 ${locale} 删除确认必须说明手工成员关系会丢失`, () => {
    const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], KEY)
    assert.equal(typeof value, 'string', `${locale}:${KEY} 必须存在且为字符串`)
    assert.match(value as string, MEMBER_LOSS_PATTERNS[locale],
      `${locale} 的删除确认必须说明手工成员关系会丢失；实际：${value}`)
  })
}

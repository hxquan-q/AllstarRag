/**
 * T12 / AC-9：权限组 6 locale 新键齐全，中文新文案不含「空间/空間」。
 *
 * 只检查本次新增的 `userManagement.permissionGroups.*` 子树；
 * 全量键对齐由 `npm run check-i18n`（localeKeyAudit）负责。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import {
  LOCALE_BUNDLES,
  collectLocaleKeys,
  getLocaleValueAtPath,
  type LocaleName,
} from '../../../i18n/localeKeyAudit.ts'

const PREFIX = 'userManagement.permissionGroups.'
const REFERENCE: LocaleName = 'en-US'

function permissionGroupKeys(locale: LocaleName): string[] {
  return [...collectLocaleKeys(LOCALE_BUNDLES[locale])].filter((key) => key.startsWith(PREFIX)).sort()
}

test('6 个 locale 的权限组新键与 en-US 完全一致（AC-9）', () => {
  const reference = permissionGroupKeys(REFERENCE)
  assert.ok(reference.length >= 60, `权限组新键应完整，实际 ${reference.length}`)
  for (const locale of Object.keys(LOCALE_BUNDLES) as LocaleName[]) {
    if (locale === REFERENCE) continue
    assert.deepEqual(permissionGroupKeys(locale), reference, `${locale} 的权限组键必须与 en-US 对齐`)
  }
})

test('zh-CN / zh-TW 的权限组新文案不含「空间/空間」（AC-9）', () => {
  for (const locale of ['zh-CN', 'zh-TW'] as const) {
    for (const key of permissionGroupKeys(locale)) {
      const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], key)
      assert.equal(typeof value, 'string', `${locale}:${key} 必须是字符串`)
      assert.doesNotMatch(value as string, /空间|空間/, `${locale}:${key} 不得出现空间字样：${value}`)
    }
  }
})

test('权限组错误文案为中文（AC-9 / C4）', () => {
  assert.equal(
    getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], `${PREFIX}errors.forbidden`),
    '只有系统管理员可以管理权限组。',
  )
  assert.match(
    getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], `${PREFIX}errors.invalidRequest`) as string,
    /[一-鿿]/,
  )
})

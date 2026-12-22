/**
 * T02 票级验收：权限组概览表格 + 云之家账号明细的 6 locale 完整性（G-25）。
 *
 * check-i18n 只能发现「某个 locale 少了一个键」，发现不了「代码引用了某个
 * 键、但 6 个 locale 全都没有」（PITFALLS G-25）。这里把 T02 的 scoped
 * 范围钉住：
 * 1. 概览/明细组件中字面出现的 `system.globalSettings.yunzhijiaSync.*` 键
 *    必须全部存在于 6 个 locale；
 * 2. 02-plan §1.3 新增键在 6 个 locale 均非空字符串；
 * 3. 概览/明细复用的非 yunzhijiaSync 命名空间键（common.retry、
 *    userManagement.permissionGroups.*）在 6 个 locale 均存在；
 * 4. 6 个 locale 的 yunzhijiaSync 键集一致（与既有用例同口径，防新增键漏译）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import { LOCALE_BUNDLES, collectLocaleKeys, type LocaleName } from './localeKeyAudit.ts'

const PREFIX = 'system.globalSettings.yunzhijiaSync.'
const GROUP_OVERVIEW = new URL('../views/system/YunzhijiaGroupOverview.vue', import.meta.url)
const EMPLOYEES_PANEL = new URL('../views/system/YunzhijiaEmployeesPanel.vue', import.meta.url)
const SYNC_PANEL = new URL('../views/system/YunzhijiaSyncPanel.vue', import.meta.url)
const SOURCES = [GROUP_OVERVIEW, EMPLOYEES_PANEL, SYNC_PANEL]
const LITERAL_KEY_PATTERN = /['"](system\.globalSettings\.yunzhijiaSync\.[A-Za-z0-9_.]+)['"]/g

/** 02-plan §1.3 新增键（不含复用既有键）。 */
const NEW_KEYS = [
  'groupColumns.name',
  'groupColumns.type',
  'groupColumns.departmentKey',
  'groupColumns.members',
  'employeesTitle',
  'employeesSearchPlaceholder',
  'employeesStatusAll',
  'employeesEmpty',
  'employeesEmptyFiltered',
  'employeesLoadFailed',
  'employeesColumns.name',
  'employeesColumns.department',
  'employeesColumns.status',
  'employeesColumns.account',
  'employeesColumns.lastSyncedAt',
  'employeesColumns.blocked',
  'employees.statuses.active',
  'employees.statuses.inactive',
  'employees.accountNotOpened',
  'employees.blockedYes',
] as const

/** 概览/明细复用的非 yunzhijiaSync 命名空间键。 */
const REUSED_KEYS = [
  'common.retry',
  'userManagement.permissionGroups.types.department',
  'userManagement.permissionGroups.types.allMembers',
  'userManagement.permissionGroups.allMembersDynamic',
] as const

const localeEntries = Object.entries(LOCALE_BUNDLES) as Array<[LocaleName, unknown]>

function valueAtPath(root: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((node, part) => {
    if (node && typeof node === 'object') return (node as Record<string, unknown>)[part]
    return undefined
  }, root)
}

function referencedLiteralKeys(): string[] {
  const keys = new Set<string>()
  for (const file of SOURCES) {
    const source = readFileSync(file, 'utf8')
    for (const match of source.matchAll(LITERAL_KEY_PATTERN)) keys.add(match[1]!)
  }
  return [...keys].sort()
}

test('every key literally referenced by T02 components exists in all six locales', () => {
  const referenced = referencedLiteralKeys()
  assert.ok(referenced.length >= 30, `expected many referenced keys, got ${referenced.length}`)

  for (const [localeName, bundle] of localeEntries) {
    const localeKeys = collectLocaleKeys(bundle)
    const missing = referenced.filter((key) => !localeKeys.has(key))
    assert.deepEqual(missing, [], `${localeName} is missing: ${missing.join(', ')}`)
  }
})

test('T02 new keys exist and are non-empty in all six locales', () => {
  for (const [localeName, bundle] of localeEntries) {
    for (const key of NEW_KEYS) {
      const value = valueAtPath(bundle, `${PREFIX}${key}`)
      assert.equal(typeof value, 'string', `${localeName}:${PREFIX}${key} must be a string`)
      assert.ok((value as string).trim().length > 0, `${localeName}:${PREFIX}${key} must not be empty`)
    }
  }
})

test('reused non-yunzhijiaSync keys exist in all six locales', () => {
  for (const [localeName, bundle] of localeEntries) {
    for (const key of REUSED_KEYS) {
      const value = valueAtPath(bundle, key)
      assert.equal(typeof value, 'string', `${localeName}:${key} must be a string`)
      assert.ok((value as string).trim().length > 0, `${localeName}:${key} must not be empty`)
    }
  }
})

test('all six locales expose the same yunzhijiaSync key set after T02', () => {
  const keysOf = (bundle: unknown) =>
    [...collectLocaleKeys(bundle)].filter((key) => key.startsWith(PREFIX)).sort()
  const reference = keysOf(LOCALE_BUNDLES['zh-CN'])
  for (const [localeName, bundle] of localeEntries) {
    assert.deepEqual(keysOf(bundle), reference, `${localeName} key set differs from zh-CN`)
  }
})

/**
 * T11 票级验收：同步面板新文案的 6 locale 完整性（G-25 范围扩展到 T11 组件）。
 *
 * 覆盖：
 * - Panel / ModeTabs / GroupOverview / PreviewDialog 中字面出现的
 *   `system.globalSettings.yunzhijiaSync.*` 键必须存在于 6 个 locale；
 * - enumLabel 动态拼出的 triggers/statuses/anomalyKinds 键逐个枚举；
 * - T11 新增 8 个 key 在 6 locale 均存在且非空；
 * - 中文（zh-CN / zh-TW）的 yunzhijiaSync 文案不得再出现「空间」。
 *
 * 只新增测试文件，不改实现。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import {
  LOCALE_BUNDLES,
  collectLocaleKeys,
  collectLocaleMessages,
  type LocaleName,
} from './localeKeyAudit.ts'

const PREFIX = 'system.globalSettings.yunzhijiaSync.'
const SOURCES = [
  new URL('../views/system/YunzhijiaSyncPanel.vue', import.meta.url),
  new URL('../views/system/YunzhijiaModeTabs.vue', import.meta.url),
  new URL('../views/system/YunzhijiaGroupOverview.vue', import.meta.url),
  new URL('../views/system/YunzhijiaPreviewDialog.vue', import.meta.url),
  new URL('../views/system/YunzhijiaEmployeesPanel.vue', import.meta.url),
]
const LITERAL_KEY_PATTERN = /['"](system\.globalSettings\.yunzhijiaSync\.[A-Za-z0-9_.]+)['"]/g

const NEW_KEYS = [
  'groupsTitle',
  'groupMembers',
  'groupAllMembers',
  'groupsLoadFailed',
  'filterAll',
  'previewNewGroups',
  'previewTransferred',
  'manualSyncSummary',
] as const

const TRIGGERS = ['startup', 'cron', 'manual', 'preview'] as const
const STATUSES = ['running', 'success', 'failed'] as const
const ANOMALY_KINDS = [
  'duplicate_name',
  'duplicate_open_id',
  'unknown_department',
  'provision_failed',
  'blocked_skipped',
  'banned_skipped',
  'local_user_missing',
  'local_active_missing',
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

function dynamicKeys(): string[] {
  return [
    ...TRIGGERS.map((value) => `${PREFIX}triggers.${value}`),
    ...STATUSES.map((value) => `${PREFIX}statuses.${value}`),
    ...ANOMALY_KINDS.map((value) => `${PREFIX}anomalyKinds.${value}`),
  ]
}

test('every key literally referenced by T11 components exists in all six locales', () => {
  const referenced = referencedLiteralKeys()
  assert.ok(referenced.length >= 50, `expected many referenced keys, got ${referenced.length}`)

  for (const [localeName, bundle] of localeEntries) {
    const localeKeys = collectLocaleKeys(bundle)
    const missing = referenced.filter((key) => !localeKeys.has(key))
    assert.deepEqual(missing, [], `${localeName} is missing: ${missing.join(', ')}`)
  }
})

test('dynamic enum keys exist in all six locales', () => {
  const dynamic = dynamicKeys()
  for (const [localeName, bundle] of localeEntries) {
    const localeKeys = collectLocaleKeys(bundle)
    const missing = dynamic.filter((key) => !localeKeys.has(key))
    assert.deepEqual(missing, [], `${localeName} is missing: ${missing.join(', ')}`)
  }
})

test('the eight T11 keys exist and are non-empty in all six locales', () => {
  for (const [localeName, bundle] of localeEntries) {
    for (const key of NEW_KEYS) {
      const value = valueAtPath(bundle, `${PREFIX}${key}`)
      assert.equal(typeof value, 'string', `${localeName}:${PREFIX}${key} must be a string`)
      assert.ok((value as string).trim().length > 0, `${localeName}:${PREFIX}${key} must not be empty`)
    }
  }
})

test('Chinese yunzhijiaSync copy no longer contains the word 空间', () => {
  for (const localeName of ['zh-CN', 'zh-TW'] as const) {
    const messages = collectLocaleMessages(LOCALE_BUNDLES[localeName])
      .filter((entry) => entry.path.startsWith(PREFIX))
    assert.ok(messages.length > 0, `${localeName} must have yunzhijiaSync copy`)
    const offenders = messages
      .filter((entry) => entry.value.includes('空间') || entry.value.includes('空間'))
      .map((entry) => `${entry.path}=${entry.value}`)
    assert.deepEqual(offenders, [], `${localeName} still uses 空间/空間: ${offenders.join('; ')}`)
  }
})

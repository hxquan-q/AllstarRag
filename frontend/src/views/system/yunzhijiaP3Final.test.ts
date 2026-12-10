/**
 * P3 终态审查修复红阶段：L6 / L7（前端）/ S4。
 *
 * 来源：REVIEW-ALLSTARRAG-P3-FINAL-2026-12-10-SUMMARY.md
 *   - L6：同步概览的部门键改用 `--app-font-family`，全文不再出现
 *     `--app-font-family-mono`（静态）。
 *   - L7：单租户预览不显示「人力系统员工」统计（隐藏字段或改「本系统员工」
 *     语义）；多租户仍显示（行为）。
 *   - S4：YunzhijiaSyncPanel 删除 `typeof ... === 'number'` 防御，直接赋值
 *     run（静态）。
 *
 * 只写测试，不改生产实现。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import { mountRendered, settle, textOf } from '../user-management/t46SfcMount.ts'
import { LOCALE_BUNDLES, getLocaleValueAtPath } from '../../i18n/localeKeyAudit.ts'

const GROUP_OVERVIEW = new URL('./YunzhijiaGroupOverview.vue', import.meta.url)
const SYNC_PANEL = new URL('./YunzhijiaSyncPanel.vue', import.meta.url)
const PREVIEW = new URL('./YunzhijiaPreviewDialog.vue', import.meta.url)
const USER_MANAGEMENT = new URL('../user-management/UserManagement.vue', import.meta.url)

const ZH_BUNDLE = LOCALE_BUNDLES['zh-CN']

function zhTranslate(key: string, params?: Record<string, unknown>): string {
  const template = getLocaleValueAtPath(ZH_BUNDLE, key)
  if (typeof template !== 'string') return key
  if (!params) return template
  return template.replace(/\{(\w+)\}/g, (_, name) => String(params[name] ?? `{${name}}`))
}

function mountPreview(
  t: Parameters<typeof mountRendered>[0],
  props: Record<string, unknown>,
) {
  return mountRendered(t, {
    component: PREVIEW,
    dependencies: {
      'vue-i18n': {
        useI18n: () => ({
          t: zhTranslate,
          te: (key: string) => typeof getLocaleValueAtPath(ZH_BUNDLE, key) === 'string',
          locale: { value: 'zh-CN' },
        }),
      },
    },
    props,
  })
}

const PREVIEW_RESULT = {
  active_count: 12,
  inactive_count: 3,
  tenant_default_count: 12,
  tenant_hr_count: 0,
  new_group_count: 4,
  transferred_count: 2,
  anomalies: [],
}

// ---------------------------------------------------------------------------
// L6：概览部门键字体
// ---------------------------------------------------------------------------

test('L6 同步概览部门键使用 --app-font-family，全文无 mono', () => {
  const source = readFileSync(GROUP_OVERVIEW, 'utf8')
  assert.doesNotMatch(source, /--app-font-family-mono/,
    'L6：概览部门键不得再使用等宽字体变量')
  assert.match(source, /font-family:\s*var\(--app-font-family\)/,
    'L6：概览部门键必须改用 --app-font-family，与权限组列表一致')
})

// ---------------------------------------------------------------------------
// S4：直接赋值 run，不做字段类型防御
// ---------------------------------------------------------------------------

test('S4 同步成功后直接赋值 run，不再用 typeof number 防御', () => {
  const source = readFileSync(SYNC_PANEL, 'utf8')
  assert.doesNotMatch(source, /typeof\s+run\.created_group_count\s*===\s*['"]number['"]/,
    'S4：后端字段没有 omitempty，不得再保留 typeof number 防御')
  assert.match(source, /syncResult\.value\s*=\s*run\b/,
    'S4：同步响应应直接赋给 syncResult')
})

// ---------------------------------------------------------------------------
// L7：单租户预览隐藏「人力系统员工」
// ---------------------------------------------------------------------------

test('L7 单租户预览不显示「人力系统员工」统计', async (t) => {
  const { root } = mountPreview(t, {
    visible: true,
    result: PREVIEW_RESULT,
    singleTenant: true,
  })
  await settle()

  const text = textOf(root)
  assert.ok(!text.includes('人力系统员工'),
    `L7：单租户下预览不得显示「人力系统员工」字段，实际渲染：${text}`)
  assert.ok(text.includes('12'), 'GUARD：其余统计（默认空间员工数）仍需展示')
})

test('L7 多租户预览仍显示「人力系统员工」（GUARD）', async (t) => {
  const { root } = mountPreview(t, {
    visible: true,
    result: PREVIEW_RESULT,
    singleTenant: false,
  })
  await settle()

  const text = textOf(root)
  assert.ok(text.includes('人力系统员工'),
    `GUARD：多租户预览必须保留「人力系统员工」统计，实际渲染：${text}`)
})

test('L7 单租户标记必须从用户管理页经同步面板传到预览弹窗', () => {
  const userManagement = readFileSync(USER_MANAGEMENT, 'utf8')
  const panelTag = userManagement.match(/<YunzhijiaSyncPanel[\s\S]*?\/>/)?.[0] ?? ''
  assert.match(panelTag, /single-?[Tt]enant/,
    'L7：UserManagement 必须把 singleTenant 传给 YunzhijiaSyncPanel')

  const panel = readFileSync(SYNC_PANEL, 'utf8')
  const dialogTag = panel.match(/<YunzhijiaPreviewDialog[\s\S]*?\/>/)?.[0] ?? ''
  assert.match(dialogTag, /single-?[Tt]enant/,
    'L7：同步面板必须把单租户标记传给预览弹窗')
})

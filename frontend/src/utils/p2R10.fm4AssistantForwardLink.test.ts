/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M4）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（utils/assistantPageLink.ts:6）。
 *
 * 现状：共享隐藏判定只用于「返回路径」；前向链接 `pageLinkLocation` 仍维护
 * 一份独立规则（settings.tenant/members、organizations）。守卫隐藏集合一旦
 * 调整，前向助手链接会指向被重定向的死链。
 * 期望：生成 location 后用同一 `isHiddenSingleTenantPath(path, section)`
 *   判定，隐藏则不产出；agent 分享分区的独立规则保留。
 *
 * 本文件为静态契约红（行为守卫见 p2R8.c11AssistantLinks / d5AssistantShareLink，
 * 已绿）：当前 pageLinkLocation 内没有共享判定调用。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { pageLinkLocation, type AssistantPageLink } from './assistantPageLink.ts'

const SOURCE = readFileSync(new URL('./assistantPageLink.ts', import.meta.url), 'utf8')

/** 截出 `export function pageLinkLocation(` 到对应右花括号的函数体。 */
function extractPageLinkLocation(source: string): string {
  const start = source.indexOf('export function pageLinkLocation(')
  assert.ok(start >= 0, 'assistantPageLink.ts 应保留 pageLinkLocation')
  const bodyStart = source.indexOf('{', start)
  let depth = 0
  for (let i = bodyStart; i < source.length; i++) {
    if (source[i] === '{') depth++
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1)
  }
  assert.fail('pageLinkLocation 函数体未闭合')
}

function link(overrides: Partial<AssistantPageLink>): AssistantPageLink {
  return { display_type: 'open_page', page: 'settings', label: 'x', ...overrides }
}

// F-M4-1（预期红，静态）：pageLinkLocation 必须用共享隐藏判定过滤生成结果。
test('F-M4-1 前向链接用同一隐藏判定过滤生成结果', () => {
  const fn = extractPageLinkLocation(SOURCE)
  assert.match(fn, /isHiddenSingleTenantPath\s*\(/,
    'pageLinkLocation 仍只维护独立规则；必须对生成的 path/section 调用 isHiddenSingleTenantPath（与守卫同口径）')
})

// 守卫（预期绿）：既有隐藏规则与开关行为保持不变。
test('F-M4 守卫：单租户隐藏入口、关闭外壳恢复、技术设置保留', () => {
  for (const section of ['tenant', 'members']) {
    assert.equal(pageLinkLocation(link({ section }), { singleTenant: true }), null)
  }
  assert.equal(pageLinkLocation(link({ page: 'organizations' }), { singleTenant: true }), null)
  // agent 分享分区的独立规则保留。
  assert.equal(
    pageLinkLocation(link({ page: 'agent_editor', agent_id: 'a1', section: 'share' }), { singleTenant: true }),
    null,
  )
  assert.notEqual(pageLinkLocation(link({ section: 'models' }), { singleTenant: true }), null)
  assert.notEqual(pageLinkLocation(link({ section: 'tenant' }), { singleTenant: false }), null)
})

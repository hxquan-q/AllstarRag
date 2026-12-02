/**
 * P2 R8 红阶段（C11，Codex #11）：助手页链接与返回路径不得产出会被单租户
 * 守卫拒绝的入口。
 *
 * 预期红：
 *   - settings 的 tenant / members 分区仍产出链接（守卫会弹回首页）；
 *   - 返回路径未过滤隐藏路由（组织页 / 空间设置）；
 * 守卫：关闭外壳恢复原链接；技术设置（models 等）保留。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import {
  pageLinkLocation,
  pageLinkReturnPath,
  type AssistantPageLink,
} from './assistantPageLink.ts'

function link(overrides: Partial<AssistantPageLink>): AssistantPageLink {
  return { display_type: 'open_page', page: 'settings', label: 'x', ...overrides }
}

// C11-1（预期红）：单租户下 settings 的 tenant / members 链接不产出。
test('C11-1 单租户不产出 settings?section=tenant|members 链接', () => {
  for (const section of ['tenant', 'members']) {
    const location = pageLinkLocation(link({ section }), { singleTenant: true })
    assert.equal(location, null,
      `singleTenant 下 settings?section=${section} 会被守卫弹回，不应产出链接`)
  }
})

// C11-2（预期红）：返回路径过滤隐藏路由。
test('C11-2 返回路径过滤隐藏路由', () => {
  const fn = pageLinkReturnPath as unknown as (
    link: AssistantPageLink,
    options?: { singleTenant?: boolean },
  ) => string
  for (const returnPath of [
    '/platform/organizations',
    '/platform/settings?section=tenant',
    '/platform/settings?section=members',
  ]) {
    assert.equal(
      fn(link({ navigated: true, return_path: returnPath }), { singleTenant: true }),
      '',
      `返回路径 ${returnPath} 在单租户下会被守卫重定向，必须过滤`,
    )
  }
})

// 守卫：普通返回路径保留。
test('C11-2 守卫：普通返回路径保留', () => {
  const fn = pageLinkReturnPath as unknown as (
    link: AssistantPageLink,
    options?: { singleTenant?: boolean },
  ) => string
  assert.equal(
    fn(link({ navigated: true, return_path: '/platform/knowledge-bases' }), { singleTenant: true }),
    '/platform/knowledge-bases',
  )
})

// 守卫：关闭外壳时 tenant/members 链接与技术设置均保留。
test('C11-1 守卫：关闭外壳恢复 settings 链接', () => {
  for (const section of ['tenant', 'members', 'models']) {
    const location = pageLinkLocation(link({ section }), { singleTenant: false })
    assert.notEqual(location, null, `关闭外壳时 settings?section=${section} 应保留`)
  }
})

// 守卫：单租户下技术设置（models）仍可用（用户裁决保留技术设置）。
test('C11-1 守卫：单租户保留技术设置链接', () => {
  const location = pageLinkLocation(link({ section: 'models' }), { singleTenant: true })
  assert.notEqual(location, null)
  assert.equal(location?.path, '/platform/settings')
})

// 守卫：组织链接在单租户下已不产出（A2 已实现）。
test('C11 守卫：组织页链接单租户不产出', () => {
  assert.equal(
    pageLinkLocation(link({ page: 'organizations' }), { singleTenant: true }),
    null,
  )
})

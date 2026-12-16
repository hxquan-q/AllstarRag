/**
 * P2 R8 复审补修红阶段（D5，Codex P2-R8-REVIEW-1201 业务轴 C11）：
 * 单租户下助手不再生成「分享」分区链接——该分区已隐藏，点击只会打开基础
 * 设置，属于误导入口。
 *
 * 预期红：`pageLinkLocation` 对 agent_editor + section=share 仍返回链接。
 * 守卫：关闭外壳 / 非 share 分区仍产出链接。
 */

import assert from 'node:assert/strict'
import test from 'node:test'
import { pageLinkLocation, pageLinkReturnPath, type AssistantPageLink } from './assistantPageLink.ts'

function link(overrides: Partial<AssistantPageLink>): AssistantPageLink {
  return { display_type: 'open_page', page: 'agent_editor', label: 'x', ...overrides }
}

// D5-5（预期红）：单租户不产出智能体分享分区链接。
test('D5-5 单租户不产出智能体分享分区链接', () => {
  const location = pageLinkLocation(
    link({ page: 'agent_editor', agent_id: 'agent-1', section: 'share' }),
    { singleTenant: true },
  )
  assert.equal(location, null,
    '单租户下分享分区已隐藏，助手不得生成只会落到基础设置的分享链接')
})

// D5-6（守卫）：关闭外壳时分享链接保留。
test('D5-6 关闭外壳保留智能体分享分区链接', () => {
  const location = pageLinkLocation(
    link({ page: 'agent_editor', agent_id: 'agent-1', section: 'share' }),
    { singleTenant: false },
  )
  assert.notEqual(location, null)
  assert.equal(location?.path, '/platform/agents')
  assert.equal(location?.query.edit, 'agent-1')
  assert.equal(location?.query.section, 'share')
})

// D5-7（守卫）：单租户下智能体编辑器的其他分区仍可跳转。
test('D5-7 单租户保留智能体基础/模型分区链接', () => {
  for (const section of ['basic', 'model', 'knowledge']) {
    const location = pageLinkLocation(
      link({ page: 'agent_editor', agent_id: 'agent-1', section }),
      { singleTenant: true },
    )
    assert.notEqual(location, null, `单租户下非分享分区 ${section} 应保留`)
  }
})

// P2 R8c E7（D5 收尾）：单租户下 /platform/tenant 已被路由守卫隐藏，
// 助手返回路径不得再指向该页面。

// E7-1（预期红）：单租户下 /platform/tenant 返回路径置空。
test('E7-1 单租户下拒绝 /platform/tenant 返回路径', () => {
  const path = pageLinkReturnPath(
    link({ page: 'settings', navigated: true, return_path: '/platform/tenant?x=1' }),
    { singleTenant: true },
  )
  assert.equal(path, '',
    '单租户下 /platform/tenant 是已隐藏的空间页，返回路径必须置空，避免死链')
})

// E7-2（守卫）：关闭外壳时保持原样。
test('E7-2 关闭外壳保留 /platform/tenant 返回路径', () => {
  const path = pageLinkReturnPath(
    link({ page: 'settings', navigated: true, return_path: '/platform/tenant?x=1' }),
    { singleTenant: false },
  )
  assert.equal(path, '/platform/tenant?x=1')
})

// E7-3（守卫）：既有组织页与空间设置分区的返回路径继续拒绝。
test('E7-3 守卫：既有隐藏路径的返回路径仍被拒绝', () => {
  for (const hidden of [
    '/platform/organizations',
    '/platform/settings?section=tenant',
    '/platform/settings?section=members',
  ]) {
    const path = pageLinkReturnPath(
      link({ page: 'settings', navigated: true, return_path: hidden }),
      { singleTenant: true },
    )
    assert.equal(path, '', `${hidden} 应继续被拒绝为返回路径`)
  }
})

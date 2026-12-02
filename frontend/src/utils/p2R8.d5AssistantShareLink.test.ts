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
import { pageLinkLocation, type AssistantPageLink } from './assistantPageLink.ts'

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

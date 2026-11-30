/**
 * P2 CP3 修复轮红阶段（A2）：单租户下 assistantPageLink 的 organizations
 * 链接不得产出死链。
 *
 * pageLinkLocation 目前只按 page 返回固定路径；单租户需要第二个「当前是否
 * 单租户」输入，命中 organizations 时返回 null（等价于「此处不可打开」），
 * 其他页面不受影响。红阶段锁定该接口：pageLinkLocation(link, { singleTenant })。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { pageLinkLocation, type AssistantPageLink } from './assistantPageLink'

function link(patch: Partial<AssistantPageLink>): AssistantPageLink {
  return { display_type: 'open_page', page: 'organizations', label: '组织', ...patch }
}

type LocationWithOptions = (
  value: AssistantPageLink,
  options?: { singleTenant?: boolean },
) => { path: string; query: Record<string, string> } | null

const locate = pageLinkLocation as unknown as LocationWithOptions

test('A2 assistantPageLink：单租户 organizations 链接不产出路径', () => {
  assert.equal(locate(link({}), { singleTenant: true }), null)
})

test('A2 assistantPageLink：非单租户保留 organizations 路径（守卫）', () => {
  assert.deepEqual(locate(link({})), { path: '/platform/organizations', query: {} })
  assert.deepEqual(locate(link({}), { singleTenant: false }), { path: '/platform/organizations', query: {} })
})

test('A2 assistantPageLink：单租户其他页面链接不受影响', () => {
  assert.deepEqual(locate(link({ page: 'knowledge_bases' }), { singleTenant: true }),
    { path: '/platform/knowledge-bases', query: {} })
  assert.deepEqual(locate(link({ page: 'agents' }), { singleTenant: true }),
    { path: '/platform/agents', query: {} })
})

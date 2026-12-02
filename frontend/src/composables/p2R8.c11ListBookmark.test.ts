/**
 * P2 R8 红阶段（C11，Codex #11）：旧组织筛选书签（?scope=<orgId>）在单租户下
 * 归一到 all，并保留关键词等有效条件。
 *
 * 预期红：useListUrlState 当前原样采用 ?scope=，组织页已隐藏后该筛选会得到
 * 空列表 / 死链；期望 singleTenant 下归一为 all 且 q 不变。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture } from '../test-utils/vueFixture.ts'

const SOURCE = new URL('./useListUrlState.ts', import.meta.url)

function loadComposable(
  t: TestContext,
  query: Record<string, unknown>,
) {
  const f = fixture(t)
  const replaces: unknown[] = []
  const route = { query, path: '/platform/knowledge-bases' }
  const { useListUrlState } = f.evaluate(readFileSync(SOURCE, 'utf8'), {
    vue,
    'vue-router': {
      useRoute: () => route,
      useRouter: () => ({ replace: async (to: unknown) => { replaces.push(to) } }),
    },
  })
  return { useListUrlState, replaces }
}

// C11-3（预期红）：?scope=<orgId>&q=... 单租户下归一 all，保留 q。
test('C11-3 旧组织书签归一 all 并保留关键词', t => {
  const { useListUrlState } = loadComposable(t, { scope: 'org-42', q: '合同' })
  const state = useListUrlState({ defaultScope: 'all', singleTenant: true } as any)
  assert.equal(state.scope.value, 'all',
    '单租户下组织筛选不可见，旧 scope 必须归一 all')
  assert.equal(state.query.value, '合同', '关键词等仍有效的条件必须保留')
})

// 守卫：关闭外壳时保留组织筛选书签。
test('C11-3 守卫：关闭外壳保留组织筛选', t => {
  const { useListUrlState } = loadComposable(t, { scope: 'org-42', q: '合同' })
  const state = useListUrlState({ defaultScope: 'all', singleTenant: false } as any)
  assert.equal(state.scope.value, 'org-42')
  assert.equal(state.query.value, '合同')
})

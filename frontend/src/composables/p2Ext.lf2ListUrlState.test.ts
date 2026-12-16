/**
 * P2 外部合并修复轮红阶段（fix_round 9，L-F2）：useListUrlState 的单租户归一。
 *
 * 现状（logic-frontend.md L2）：
 * - `LIST_SCOPE_VALUES` 含 `created`、`joined`，单租户下这两个组织列表 scope
 *   不会归一，知识库/智能体列表会请求组织共享接口得到空列表；
 * - `opts.singleTenant` 是初始化时的一次性快照，开关迟到翻转不生效。
 *
 * 期望：单租户下合法值只保留 all/mine/favorites/recents（shared 由页面自己归一），
 * singleTenant 变化要响应；关闭外壳时行为不变。
 *
 * 预期红（当前 HEAD）：created/joined 被保留；singleTenant 为 Ref 时不响应。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture as createFixture } from '../test-utils/vueFixture.ts'

const SOURCE = new URL('./useListUrlState.ts', import.meta.url)

function loadWithFixture(f: ReturnType<typeof createFixture>, query: Record<string, unknown>) {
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

function loadComposable(t: TestContext, query: Record<string, unknown>) {
  return loadWithFixture(createFixture(t), query)
}

// LF2-1（预期红）：组织列表的 created/joined 书签在单租户下归一默认 scope。
test('LF2-1 created/joined 在单租户下归一默认 scope', t => {
  const f = createFixture(t)
  for (const legacy of ['created', 'joined']) {
    const { useListUrlState } = loadWithFixture(f, { scope: legacy, q: '合同' })
    const state = useListUrlState({ defaultScope: 'all', singleTenant: true } as any)
    assert.equal(state.scope.value, 'all',
      `?scope=${legacy} 是组织列表 scope，单租户下必须归一 all`)
    assert.equal(state.query.value, '合同', '关键词等有效条件必须保留')
  }
})

// LF2-2（预期红）：singleTenant 迟到翻转后必须重新归一既有 scope。
test('LF2-2 singleTenant 迟到翻转后 scope 重新归一', async t => {
  const { useListUrlState } = loadComposable(t, { scope: 'created' })
  const singleTenant = vue.ref(false)
  const state = useListUrlState({ defaultScope: 'all', singleTenant: singleTenant as any })
  assert.equal(state.scope.value, 'created', '前置：外壳关闭时保留 created')

  singleTenant.value = true
  await vue.nextTick()
  await vue.nextTick()

  assert.equal(state.scope.value, 'all',
    `外层 singleTenant 翻转为 true 后必须把 created 归一 all，实际=${state.scope.value}`)
})

// LF2-3（守卫，预期绿）：关闭外壳时保留组织列表 scope。
test('LF2-3 关闭外壳时保留 created/joined', t => {
  const f = createFixture(t)
  for (const legacy of ['created', 'joined']) {
    const { useListUrlState } = loadWithFixture(f, { scope: legacy })
    const state = useListUrlState({ defaultScope: 'all', singleTenant: false } as any)
    assert.equal(state.scope.value, legacy, `关闭外壳时必须保留 ?scope=${legacy}`)
  }
})

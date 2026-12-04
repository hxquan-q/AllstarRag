/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-R4，F-M8）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json
 *   - composables/useListUrlState.ts:45（单租户 allowlist 仍含 shared）
 *   - :81-82 与 AgentList.vue:841、KnowledgeBaseList.vue:776（传普通布尔，
 *     能力迟到翻转时 watcher 永不触发）
 *
 * 期望：
 *   1. 单租户下 `?scope=shared` 不再被当作合法 scope（共享空间入口已退役），
 *      归一为 defaultScope；关闭外壳时保留；
 *   2. singleTenant 传 Ref 时迟到翻转为 true 要重新归一，并把 URL 同步掉；
 *   3. 两个生产调用方传响应式值（computed/storeToRefs 等），不要传解包后的
 *      普通布尔。
 *
 * 预期红（当前 HEAD）：shared 被保留；两个调用方传普通布尔。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture as createFixture } from '../test-utils/vueFixture.ts'

const SOURCE = new URL('./useListUrlState.ts', import.meta.url)
const AGENT_LIST = new URL('../views/agent/AgentList.vue', import.meta.url)
const KB_LIST = new URL('../views/knowledge/KnowledgeBaseList.vue', import.meta.url)

function loadComposable(t: TestContext, query: Record<string, unknown>) {
  const f = createFixture(t)
  const replaces: Array<Record<string, any>> = []
  const route = { query, path: '/platform/agents' }
  const { useListUrlState } = f.evaluate(readFileSync(SOURCE, 'utf8'), {
    vue,
    'vue-router': {
      useRoute: () => route,
      useRouter: () => ({ replace: async (to: Record<string, any>) => { replaces.push(to) } }),
    },
  })
  return { useListUrlState, replaces }
}

// F-M8-1（预期红）：shared 不再是单租户合法 scope。
test('F-M8-1 单租户下 ?scope=shared 归一默认 scope', t => {
  const { useListUrlState } = loadComposable(t, { scope: 'shared' })
  const state = useListUrlState({ defaultScope: 'all', singleTenant: true } as any)
  assert.equal(state.scope.value, 'all',
    `共享空间入口已退役，?scope=shared 必须归一 all，实际=${state.scope.value}`)
})

// F-M8-2（预期红）：能力迟到翻转要重新归一并同步 URL。
test('F-M8-2 singleTenant 迟到翻转为 true 后归一 scope 并更新 URL', async t => {
  const { useListUrlState, replaces } = loadComposable(t, { scope: 'shared', q: '合同' })
  const singleTenant = vue.ref(false)
  const state = useListUrlState({ defaultScope: 'all', singleTenant: singleTenant as any })
  assert.equal(state.scope.value, 'shared', '前置：关闭外壳时保留 shared')

  singleTenant.value = true
  await vue.nextTick()
  await vue.nextTick()

  assert.equal(state.scope.value, 'all',
    `能力迟到翻转后必须重新归一，实际=${state.scope.value}`)
  assert.ok(replaces.some((to) => !('scope' in (to.query ?? {})) && to.query?.q === '合同'),
    `归一后 URL 必须去掉 scope 并保留 q，实际 replaces=${JSON.stringify(replaces)}`)
})

// 守卫（预期绿）：关闭外壳时保留 shared 书签。
test('F-M8 守卫：关闭外壳保留 ?scope=shared', t => {
  const { useListUrlState } = loadComposable(t, { scope: 'shared' })
  const state = useListUrlState({ defaultScope: 'all', singleTenant: false } as any)
  assert.equal(state.scope.value, 'shared')
})

// F-M8-3（预期红，静态）：两个调用方必须传响应式值。
test('F-M8-3 AgentList / KnowledgeBaseList 传响应式 singleTenant', () => {
  for (const file of [AGENT_LIST, KB_LIST]) {
    const source = readFileSync(file, 'utf8')
    assert.ok(!/singleTenant\s*:\s*authStore\.singleTenant\b/.test(source),
      `${file.pathname} 仍把解包后的布尔传给 useListUrlState，能力迟到翻转时 watcher 永不触发`)
    assert.match(source,
      /singleTenant\s*:\s*(computed\s*\(|storeToRefs\s*\(|toRef\s*\(|[\w$]*[Rr]ef\b)/,
      `${file.pathname} 必须传 Ref/computed，让 singleTenant 变化可被监听`)
  }
})

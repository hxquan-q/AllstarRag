/**
 * P2 CP3 R2 红阶段（A2 卡片）。
 *
 * R1 low：singleTenant 下 organizations 的 pageLinkLocation 返回 null，但
 * OpenPageCard 模板只在按钮上 :disabled="!location"，卡片（标题 +「打开」
 * + chevron）仍渲染，是可见的失效入口；与 prop 注释「组织链接已停用，
 * 不再渲染」不符。修复后 location 为空时整张卡片不渲染（不是 disabled）。
 *
 * 用例：singleTenant=true + organizations 链接 → 渲染树里没有 open-page-card
 * 元素；singleTenant=false → 恢复渲染（守卫）。当前仍渲染 → 红。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { fixture } from '../../test-utils/vueFixture.ts'
import { classPresent, compileTemplate, renderWith } from '../../views/singleTenantSurfaces.helpers.ts'
import * as pageLink from '../../../utils/assistantPageLink'

const CARD = new URL('./OpenPageCard.vue', import.meta.url)
const CARD_SOURCE = readFileSync(CARD, 'utf8')
const renderCard = compileTemplate(CARD, CARD_SOURCE)

function routerStub() {
  const resolver = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:pathMatch(.*)*', component: {} }],
  })
  return {
    currentRoute: vue.shallowRef(resolver.resolve('/platform/knowledge-bases')),
    resolve: resolver.resolve,
    push: async () => {},
  }
}

function mountCard(t: Parameters<typeof fixture>[0], singleTenant: boolean) {
  const f = fixture(t)
  const { vm } = f.component(CARD, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'vue-router': { useRouter: () => routerStub() },
    '@/stores/assistant': { useAssistantStore: () => ({ setPageDraft() {} }) },
    '@/utils/assistantPageLink': pageLink,
  }, {
    link: { display_type: 'open_page', page: 'organizations', label: '组织', detail: '查看组织' },
    singleTenant,
  })
  return vm
}

test('A2 单租户 organizations 卡片：location 为空时不渲染（不是 disabled）', t => {
  const vm = mountCard(t, true)
  const nodes = renderWith(vm, renderCard)
  assert.equal(classPresent(nodes, 'open-page-card'), false,
    '单租户下 organizations 链接为空时不应渲染 open-page-card（当前渲染 disabled 卡片）')
})

test('A2 守卫：关闭外壳时 organizations 卡片照常渲染', t => {
  const vm = mountCard(t, false)
  const nodes = renderWith(vm, renderCard)
  assert.equal(classPresent(nodes, 'open-page-card'), true,
    '关闭单租户时 organizations 链接应恢复渲染')
})

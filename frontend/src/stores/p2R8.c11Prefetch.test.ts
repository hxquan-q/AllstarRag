/**
 * P2 R8 红阶段（C11，Codex #11）：隐藏的（组织/空间）选择器不得继续预取。
 *
 * 预期红：prefetchChatInput 仍无条件调用 orgStore.fetchOrganizations；
 * 单租户下组织入口已隐藏，这次请求纯属泄漏/浪费。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import * as resources from './resourceCache.ts'
import * as localized from './localizedResourceCache.ts'
import { fixture } from '../test-utils/vueFixture.ts'

const SOURCE = new URL('./chatResources.ts', import.meta.url)

function setup(t: TestContext, singleTenant: boolean) {
  const f = fixture(t)
  const fetchOrganizations = t.mock.fn(async () => {})
  const api = {
    listKnowledgeBases: t.mock.fn(async () => ({ data: [] })),
    getKnowledgeBaseById: t.mock.fn(async () => ({ data: null })),
    listAgents: t.mock.fn(async () => ({ data: [] })),
    listModels: t.mock.fn(async () => []),
    listWebSearchProviders: t.mock.fn(async () => []),
    listSandboxConfigs: t.mock.fn(async () => []),
  }
  const { useChatResourcesStore } = f.evaluate(readFileSync(SOURCE, 'utf8'), {
    vue,
    pinia,
    '@/utils/assistantDataChange': f.dataChange,
    '@/api/knowledge-base': api,
    '@/api/agent': api,
    '@/api/model': api,
    '@/api/web-search-provider': api,
    '@/api/system': api,
    '@/utils/request': { getCurrentLanguage: () => 'zh-CN' },
    '@/stores/auth': {
      useAuthStore: () => ({ singleTenant }),
    },
    '@/stores/organization': {
      useOrganizationStore: () => ({
        fetchOrganizations,
        async fetchSharedKnowledgeBases() {},
        async fetchSharedAgents() {},
      }),
    },
    './resourceCache': resources,
    './localizedResourceCache': localized,
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  const store: any = useChatResourcesStore()
  t.after(() => store.$dispose())
  return { store, fetchOrganizations }
}

// C11-4（预期红）：单租户下预取不得拉组织列表。
test('C11-4 单租户预取不请求隐藏的组织选择器', async t => {
  const { store, fetchOrganizations } = setup(t, true)
  await store.prefetchChatInput()
  assert.equal(fetchOrganizations.mock.callCount(), 0,
    '组织入口在单租户下已隐藏，预取不得再请求 fetchOrganizations')
})

// 守卫：关闭外壳时保持原预取。
test('C11-4 守卫：关闭外壳继续预取组织列表', async t => {
  const { store, fetchOrganizations } = setup(t, false)
  await store.prefetchChatInput()
  assert.equal(fetchOrganizations.mock.callCount(), 1)
})

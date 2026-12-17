/**
 * C3-FIX 红阶段：Codex P3-OCR-9D7C 前端 C-L2 / C-L3 / C-L6 / C-B2 / C-B3。
 *
 * 来源与口径见 docs/devflow/single-tenant/REVIEW-CODEX-P3-OCR-9D7C.md 与
 * 06-review-fixes.md「R3 Codex 独立终审」。本轮只写测试，不改生产实现。
 *
 *   - C-L2：编辑器记录 agent/KB 改动类别；同 id 外部刷新时只更新未改类别，
 *     保存只 PUT 改过的类别。
 *   - C-L3：保存甲的个人例外后回读前，必须确认当前选中的仍是甲；切到乙
 *     后不得用乙的回读覆盖乙的未保存勾选。
 *   - C-L6：改名弹窗不得在 TDesign 组件上用 `@submit.prevent`（回调参数
 *     不是原生 Event，preventDefault 会抛异常）。
 *   - C-B2：内置 agent 在绑定/个人例外中标记“默认可用、不能在此收权”且
 *     不可勾选；非内置项保持可选。
 *   - C-B3：个人例外搜索成功但 0 条时显示“没有匹配成员”；初始态与网络
 *     错误不得误报无匹配。
 *
 * 测试契约（红阶段锁定）：
 *   - `ResourceOption` 新增可选 `builtin?: boolean`；
 *   - 内置项提示 key 为 `userManagement.permissionGroups.bindings.builtinUnavailable`；
 *   - 个人例外无匹配 key 为 `userManagement.permissionGroups.grants.noMatch`。
 */

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, FORM, FORM_RENDER, GRANTS, GRANTS_RENDER,
  RESOURCE, RESOURCE_RENDER, TAB, TAB_RENDER,
  deptGroup, findAll, find, i18n, plain, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

const BUILTIN_HINT = 'userManagement.permissionGroups.bindings.builtinUnavailable'
const NO_MATCH = 'userManagement.permissionGroups.grants.noMatch'

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => { resolve = res })
  return { promise, resolve }
}

// ---------------------------------------------------------------------------
// C-L2：只提交改动过的绑定类别
// ---------------------------------------------------------------------------

const c3Group = {
  id: 'g-c3-l2', name: '研发部', department_key: 'dept-c3', is_all_members: false,
  member_count: 1, member_ids: ['u1'], agent_ids: ['a1'], knowledge_base_ids: ['kb1'],
}

function bindingDeps() {
  const calls = { agents: [] as any[], kbs: [] as any[] }
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async () => ({}),
  }
  return {
    calls,
    deps: {
      'vue-i18n': i18n(),
      'tdesign-vue-next': simpleMessage(),
      '@/api/system/permissionGroups': api,
      './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
    },
  }
}

test('C-L2 只改 KB 且外部刷新撤掉 agent：保存只 PUT KB，未改 agent 本地跟新', async (t) => {
  const { calls, deps } = bindingDeps()
  const f = fixture(t)
  const { vm } = f.component(EDITOR, deps, {
    group: c3Group, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' }],
  })

  // 用户只改知识库。
  vm.localKnowledgeBaseIds = ['kb1', 'kb2']
  await flush()

  // 同 id 外部刷新：另一管理员已撤掉 agent a1，KB 保持 kb1。
  vm.$.props.group = { ...c3Group, agent_ids: [], knowledge_base_ids: ['kb1'] }
  await flush()

  await vm.saveBindings()

  assert.deepEqual(plain(calls.agents), [],
    'C-L2：agent 未被用户改动，不得提交旧集合（会把别人刚撤的授权写回）')
  assert.deepEqual(plain(calls.kbs), [[7, 'g-c3-l2', ['kb1', 'kb2']]],
    '只提交用户改动的 KB 集合')
  assert.deepEqual([...vm.localAgentIds], [],
    '未改动的 agent 类别应跟随同 id 外部刷新')
})

test('C-L2 只改 agent 且外部刷新换掉 KB：保存只 PUT agent，未改 KB 本地跟新', async (t) => {
  const { calls, deps } = bindingDeps()
  const f = fixture(t)
  const { vm } = f.component(EDITOR, deps, {
    group: c3Group, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' }],
  })

  // 用户只改 agent。
  vm.localAgentIds = ['a1', 'a2']
  await flush()

  // 同 id 外部刷新：KB 已换成 kb2，agent 保持 a1。
  vm.$.props.group = { ...c3Group, agent_ids: ['a1'], knowledge_base_ids: ['kb2'] }
  await flush()

  await vm.saveBindings()

  assert.deepEqual(plain(calls.kbs), [],
    'C-L2：KB 未被用户改动，不得提交旧集合')
  assert.deepEqual(plain(calls.agents), [[7, 'g-c3-l2', ['a1', 'a2']]],
    '只提交用户改动的 agent 集合')
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb2'],
    '未改动的 KB 类别应跟随同 id 外部刷新')
})

// ---------------------------------------------------------------------------
// C-L3：保存回读不得覆盖已切换用户的草稿
// ---------------------------------------------------------------------------

const GRANT_USER_A = {
  user_id: 'uA', email: 'a@example.com', username: '甲',
  role: 'viewer', status: 'active', is_active: true, created_at: '',
}
const GRANT_USER_B = {
  user_id: 'uB', email: 'b@example.com', username: '乙',
  role: 'viewer', status: 'active', is_active: true, created_at: '',
}

test('C-L3 保存甲期间切到乙：甲的保存回读不得覆盖乙的未保存勾选', async (t) => {
  const put = deferred<any>()
  const calls = { getUserGrants: [] as string[], put: [] as any[] }
  const deps = {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      getUserGrants: async (_tenantId: number | null, userId: string) => {
        calls.getUserGrants.push(userId)
        return {
          user_id: userId,
          grants: [{ resource_type: 'agent', resource_id: userId === 'uA' ? 'a1' : 'b1' }],
        }
      },
      replaceUserGrants: async (...args: any[]) => {
        calls.put.push(args)
        return put.promise
      },
    },
    '@/api/user-management': {
      listUsers: async () => ({ success: true, data: { items: [], total: 0, role_counts: {} } }),
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }
  const f = fixture(t)
  const { vm } = f.component(GRANTS, deps, {
    tenantId: 7, agentOptions: [], knowledgeBaseOptions: [],
  })

  await vm.selectUser(GRANT_USER_A)
  assert.deepEqual([...vm.agentIds], ['a1'])

  // 甲保存挂起（PUT 未返回）。
  const savingA = vm.saveGrants()
  await flush()
  assert.equal(calls.put.length, 1, '甲已发出 PUT')

  // 保存期间切到乙，乙加载完成，并作出未保存的新勾选。
  await vm.selectUser(GRANT_USER_B)
  vm.agentIds = ['b1', 'b2']
  await flush()
  const callsBeforeResolve = calls.getUserGrants.length

  // 甲的 PUT 这时才返回。
  put.resolve({ user_id: 'uA', grants: [] })
  await savingA
  await flush()

  assert.deepEqual([...vm.agentIds], ['b1', 'b2'],
    'C-L3：甲的保存回读不得冲掉乙的未保存勾选')
  assert.equal(calls.getUserGrants.length, callsBeforeResolve,
    'C-L3：当前选中已是乙，不得为乙触发额外回读')
  assert.equal(calls.getUserGrants.at(-1), 'uB')
})

// ---------------------------------------------------------------------------
// C-L6：TDesign 表单提交回调
// ---------------------------------------------------------------------------

test('C-L6 改名弹窗模板不得使用 @submit.prevent', () => {
  const source = readFileSync(FORM, 'utf8')
  assert.doesNotMatch(source, /@submit\.prevent/,
    'C-L6：@submit.prevent 会在 TDesign 的 {validateResult,firstError,e} 回调对象上调用 preventDefault 而抛异常')
})

test('C-L6 用 TDesign 回调对象触发 t-form submit 不抛异常', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      createPermissionGroup: async () => c3Group,
      renamePermissionGroup: async () => c3Group,
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: true, mode: 'rename', tenantId: 7, group: deptGroup, allMembersExists: false,
  })
  await flush()

  const form = find(renderFrom(FORM_RENDER, vm), 't-form')
  assert.ok(form?.props?.onSubmit, 't-form 必须有 submit 处理器')
  assert.doesNotThrow(() => form!.props!.onSubmit({
    validateResult: true, firstError: null, e: {},
  }), 'C-L6：TDesign 提交回调对象必须能被安全处理')
})

// ---------------------------------------------------------------------------
// C-B2：内置 agent 标记与禁用
// ---------------------------------------------------------------------------

test('C-B2 内置 agent 显示不可收权提示且不可勾选，非内置可选', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(RESOURCE, {}, {
    modelValue: ['builtin-quick-answer', 'a1'],
    options: [
      { id: 'builtin-quick-answer', label: '快速问答', builtin: true },
      { id: 'a1', label: 'Agent 1' },
    ],
    searchPlaceholder: '',
    emptyText: '',
  })
  await flush()

  const nodes = renderFrom(RESOURCE_RENDER, vm)
  const checkboxes = findAll(nodes, 't-checkbox')
  const builtinBox = checkboxes.find((node) => node.props?.value === 'builtin-quick-answer')
  const customBox = checkboxes.find((node) => node.props?.value === 'a1')
  assert.ok(builtinBox, '内置 agent 仍要展示（默认可用）')
  assert.ok(customBox, '非内置 agent 仍要展示')
  assert.equal(builtinBox!.props!.disabled, true,
    'C-B2：内置 agent 不可在此收权，复选框必须禁用')
  assert.notEqual(customBox!.props!.disabled, true, '非内置 agent 必须可选')
  assert.ok(texts(nodes).includes(BUILTIN_HINT),
    `C-B2：必须显示“默认可用、不能在此收权”提示（${BUILTIN_HINT}）`)
})

test('C-B2 权限组页把 is_builtin 传给绑定/个人例外选项', async (t) => {
  const f = fixture(t)
  const deps = {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      listPermissionGroups: async () => [deptGroup],
      deletePermissionGroup: async () => {},
      createPermissionGroup: async () => deptGroup,
      renamePermissionGroup: async () => deptGroup,
      replacePermissionGroupMembers: async () => ({}),
      replacePermissionGroupAgents: async () => ({}),
      replacePermissionGroupKnowledgeBases: async () => ({}),
    },
    '@/api/agent': {
      listAgents: async () => ({
        data: [
          { id: 'builtin-quick-answer', name: '快速问答', is_builtin: true },
          { id: 'a1', name: 'Agent 1', is_builtin: false },
        ],
      }),
    },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [] }) },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }
  const { vm } = f.component(TAB, deps, { tenantId: 7 })
  await flush(); await flush()

  const options = vm.agentOptions as Array<{ id: string; builtin?: boolean }>
  assert.equal(options.find((option) => option.id === 'builtin-quick-answer')?.builtin, true,
    'C-B2：内置 agent（is_builtin=true 或 builtin- 前缀）必须带 builtin 标记')
  assert.notEqual(options.find((option) => option.id === 'a1')?.builtin, true,
    '非内置 agent 不得被标记为 builtin')

  vm.selectGroup(deptGroup)
  await flush()
  const nodes = renderFrom(TAB_RENDER, vm)
  const editor = find(nodes, 'PermissionGroupEditor')
  const grantEditor = find(nodes, 'UserGrantEditor')
  assert.ok(editor, '选中组后应渲染绑定编辑器')
  assert.ok(grantEditor, '应渲染个人例外编辑器')
  assert.ok((editor!.props!.agentOptions as any[]).some((option) => option.builtin === true),
    '绑定编辑器的 agent 选项必须保留 builtin 标记')
  assert.ok((grantEditor!.props!.agentOptions as any[]).some((option) => option.builtin === true),
    '个人例外编辑器的 agent 选项必须保留 builtin 标记')
})

// ---------------------------------------------------------------------------
// C-B3：个人例外搜索无匹配反馈
// ---------------------------------------------------------------------------

function grantDeps(listUsers: (...args: any[]) => Promise<any>) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      getUserGrants: async () => ({ user_id: 'u1', grants: [] }),
      replaceUserGrants: async () => ({}),
    },
    '@/api/user-management': { listUsers },
    './permissionGroupErrors': { resolvePermissionGroupError: (error: any) => `resolved:${error?.status ?? 'unknown'}` },
  }
}

test('C-B3 搜索成功但 0 条显示无匹配；初始态不误报', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(GRANTS, grantDeps(async () => ({
    success: true, data: { items: [], total: 0, role_counts: {} },
  })), { tenantId: 7, agentOptions: [], knowledgeBaseOptions: [] })
  await flush()

  assert.ok(!texts(renderFrom(GRANTS_RENDER, vm)).includes(NO_MATCH),
    'C-B3：初始未搜索不得显示“没有匹配成员”')

  vm.keyword = '不存在的人'
  await vm.searchUsers()
  assert.deepEqual([...vm.userResults], [])
  assert.ok(texts(renderFrom(GRANTS_RENDER, vm)).includes(NO_MATCH),
    `C-B3：搜索成功但 0 条必须显示无匹配提示（${NO_MATCH}）`)
})

test('C-B3 搜索网络错误显示错误而不是无匹配', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(GRANTS, grantDeps(async () => {
    throw { status: 500 }
  }), { tenantId: 7, agentOptions: [], knowledgeBaseOptions: [] })
  await flush()

  vm.keyword = '任意'
  await vm.searchUsers()
  assert.equal(vm.searchError, 'resolved:500')
  const nodes = renderFrom(GRANTS_RENDER, vm)
  const alerts = findAll(nodes, 't-alert').map((node) => node.props?.message)
  assert.ok(alerts.includes('resolved:500'), '必须显示搜索错误')
  assert.ok(!texts(nodes).includes(NO_MATCH),
    'C-B3：网络错误不得伪装成“没有匹配成员”')
})

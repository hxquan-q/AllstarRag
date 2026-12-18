/**
 * admin-ui-fixes CP3 R2 修复轮红阶段（fix_round=2，task=cp3_test_double_fix）。
 *
 * 契约口径（06-review-fixes.md「R1 复审结论与 R2 修复范围」「R2 执行口径补充」）：
 *   - R2-M1：绑定保存成功 payload 必带发起保存的 group_id，且只带本次真正 PUT
 *     的类别快照：`{ ok:true, close, remainingDirty, group_id, agent_ids?,
 *     knowledge_base_ids? }`（? 仅 put 该类别时存在，值=本次 PUT 快照）；
 *     无改动分支不带 ids（可带 group_id）；成员保存成功 `{ ok:false, close:false,
 *     group_id, member_ids, member_count }`；失败 `{ ok:false, close:false }`。
 *     Tab 的 mergeSavedGroup 按 payload.group_id 合并，不再按 selectedId；
 *     保存期间新增的未提交勾选/切组草稿不得写进任何组缓存。
 *   - L1：AC-6 行为断言（未选中/关闭后不显示空白编辑器，选中才可见；不锁实现选型）。
 *   - L3：UserTable `.user-table__pager` 不同时保留 flex: 0 0 auto 与 flex-shrink: 0。
 *
 * 只写测试、不改生产实现；当前 HEAD 除「失败契约」与「L1 行为守护」外均预期红。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { parse } from '@vue/compiler-sfc'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, TAB_RENDER,
  deptGroup, find, i18n, makeApi, mountTab, plain, renderFrom,
} from './permissionGroupsTestKit.ts'

const less = createRequire(import.meta.url)('less') as {
  render(source: string): Promise<{ css: string }>
}
const TABLE = new URL('../UserTable.vue', import.meta.url)

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => { resolve = res })
  return { promise, resolve }
}

const NOOP_API = {
  replacePermissionGroupAgents: async () => ({}),
  replacePermissionGroupKnowledgeBases: async () => ({}),
  replacePermissionGroupMembers: async () => ({}),
}

function editorDeps(api: any) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }
}

async function mountEditor(
  t: Parameters<typeof fixture>[0], api: any, saved: any[], group: typeof deptGroup = deptGroup,
) {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }, { id: 'a3', label: 'A3' }],
    knowledgeBaseOptions: [
      { id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' },
      { id: 'kb3', label: 'KB3' }, { id: 'kb-x', label: 'KB X' },
    ],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  return { f, vm: vm as any }
}

/** 用真实编辑器执行一次保存并返回它发出的 saved payload（契约：必带 group_id）。 */
async function savedPayloadFromRealEditor(
  t: Parameters<typeof fixture>[0],
  options: { group?: typeof deptGroup; prepare: (vm: any) => void; save: (vm: any) => Promise<unknown> },
): Promise<any> {
  const saved: any[] = []
  t.mock.timers.reset()
  const { vm } = await mountEditor(t, NOOP_API, saved, options.group ?? deptGroup)
  options.prepare(vm)
  await flush()
  await options.save(vm)
  await flush(); await flush()
  assert.equal(saved.length, 1, '真实编辑器保存必须 emit 一次 saved')
  return saved[0]
}

function editorGroupNode(vm: any) {
  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')
  assert.ok(editor, 'Tab 必须渲染绑定编辑器弹窗')
  return editor!.props!.group as typeof deptGroup
}

const groupB = {
  id: 'g-r2-b', name: '交付部', department_key: 'dept-b', is_all_members: false,
  member_count: 0, member_ids: [], agent_ids: ['b1'], knowledge_base_ids: ['kb-b'],
}

// ---------------------------------------------------------------------------
// R2-M1-1：保存在途再勾选 KB X + PUT 成功 + load 失败 → 关闭放弃草稿 → 重开同组
// ---------------------------------------------------------------------------

test('R2-M1 保存在途再勾选 KB X + PUT 成功 + load 失败 → 关闭放弃草稿 → 重开同组：勾选=服务端 PUT 快照（不含 X）且 dirty 复位', async (t) => {
  const pendingAgents = deferred<any>()
  const calls = { agents: [] as any[], kbs: [] as any[] }
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => {
      calls.agents.push(args)
      return pendingAgents.promise
    },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async () => ({}),
  }
  const saved: any[] = []
  t.mock.timers.reset()
  const { vm: editor } = await mountEditor(t, api, saved)

  // 用户改 agent 并触发保存：发起时的快照是 [a1, a2, a3]。
  editor.localAgentIds = ['a1', 'a2', 'a3']
  await flush()
  const saving = editor.saveBindings()
  await flush()
  assert.deepEqual(plain(calls.agents), [[7, 'g-dept', ['a1', 'a2', 'a3']]], 'PUT 已按发起时快照发出')
  assert.equal(editor.saving, true)
  // PUT 在途期间继续勾选 KB X（尚未提交）。
  editor.localKnowledgeBaseIds = ['kb1', 'kb2', 'kb3', 'kb-x']
  await flush()
  pendingAgents.resolve({})
  await saving
  await flush()

  assert.equal(saved.length, 1)
  const payload = saved[0]
  assert.equal(payload.ok, true, 'PUT 成功 ok=true')
  assert.equal(payload.close, false, '保存期间又勾选未提交项：close=false 保持弹窗')
  assert.equal(payload.remainingDirty, true, '仍有未提交勾选：remainingDirty=true')
  assert.equal(payload.group_id, 'g-dept', 'R2-M1：绑定成功 payload 必须带发起保存的 group_id')
  assert.deepEqual(plain(payload.agent_ids), ['a1', 'a2', 'a3'], 'R2-M1：agent_ids 必须是本次 PUT 的实际快照')
  assert.equal('knowledge_base_ids' in payload, false,
    'R2-M1：本次未提交 KB 类别，payload 不得带 knowledge_base_ids 快照（保存期间新增的 X 未提交）')

  const pendingList = deferred<any[]>()
  let listCalls = 0
  const tabApi = {
    listPermissionGroups: async () => {
      listCalls += 1
      if (listCalls === 1) return [{ ...deptGroup }]
      if (listCalls === 2) throw { status: 500 }
      return pendingList.promise
    },
    ...NOOP_API,
  }
  t.mock.timers.reset()
  const tab = await mountTab(t, tabApi)
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  void find(renderFrom(TAB_RENDER, tab.vm), 'PermissionGroupEditor')!.props!.onSaved(payload)
  await flush(); await flush()
  assert.equal(tab.vm.editorVisible, true, 'close=false：弹窗保持打开')
  assert.equal(tab.vm.loadError, 'resolved:500', 'load() 失败记录错误')
  const cacheAfterSave = tab.vm.groups.find((g: any) => g.id === 'g-dept')!
  assert.deepEqual(plain(cacheAfterSave.agent_ids), ['a1', 'a2', 'a3'],
    'R2-M1：Tab 缓存按 group_id 合并本次提交的 agent_ids 快照')
  assert.deepEqual(plain(cacheAfterSave.knowledge_base_ids), ['kb1', 'kb2', 'kb3'],
    'R2-M1：未提交的 KB 类别缓存保持旧值，绝不能写入保存期间新勾选的 X')

  // 关闭放弃草稿（含未提交的 KB X），重开同组。
  tab.vm.closeEditor()
  await flush()
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  const reopened = editorGroupNode(tab.vm)
  assert.deepEqual(plain(reopened.agent_ids), ['a1', 'a2', 'a3'], 'R2-M1：关闭重开同组勾选=服务端本次 PUT 快照')
  assert.deepEqual(plain(reopened.knowledge_base_ids), ['kb1', 'kb2', 'kb3'],
    'R2-M1：关闭重开同组 KB 不得出现未提交的 X（服务端仍是旧值）')

  // 重开后编辑器本地 dirty 复位：以重开拿到的 props 挂载真实编辑器，本地勾选=快照且 dirty=false。
  const reopenedSaved: any[] = []
  t.mock.timers.reset()
  const reopenedEditor = await mountEditor(t, NOOP_API, reopenedSaved, plain(reopened))
  assert.deepEqual([...reopenedEditor.vm.localAgentIds], ['a1', 'a2', 'a3'], 'R2-M1：重开后本地 agent 勾选=服务端快照')
  assert.deepEqual([...reopenedEditor.vm.localKnowledgeBaseIds], ['kb1', 'kb2', 'kb3'],
    'R2-M1：重开后本地 KB 勾选=服务端快照（X 已随关闭放弃）')
  assert.equal(reopenedEditor.vm.agentDirty, false, 'R2-M1：重开 agentDirty 复位')
  assert.equal(reopenedEditor.vm.kbDirty, false, 'R2-M1：重开 kbDirty 复位')
  pendingList.resolve([])
  await flush()
})

// ---------------------------------------------------------------------------
// R2-M1-2：只提交改动的类别 → payload 只带本次提交类别快照 + group_id
// ---------------------------------------------------------------------------

function bindingApi() {
  const calls = { agents: [] as any[], kbs: [] as any[] }
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async () => ({}),
  }
  return { calls, api }
}

test('R2-M1 仅改 agent（未改 KB）：payload 只带 agent_ids 快照，不带 knowledge_base_ids；只 PUT agent', async (t) => {
  const { calls, api } = bindingApi()
  const saved: any[] = []
  const { vm } = await mountEditor(t, api, saved)
  vm.localAgentIds = ['a1', 'a2', 'a3']
  await flush()
  await vm.saveBindings()
  await flush()

  assert.deepEqual(plain(calls.kbs), [], '未改 KB 不发 PUT KB')
  assert.deepEqual(plain(calls.agents), [[7, 'g-dept', ['a1', 'a2', 'a3']]])
  assert.equal(saved.length, 1)
  assert.deepEqual(plain(saved[0]), {
    ok: true, close: true, remainingDirty: false, group_id: 'g-dept',
    agent_ids: ['a1', 'a2', 'a3'],
  }, 'R2-M1：仅改 agent 时 payload 只带 agent_ids 快照与 group_id，不带 knowledge_base_ids')
})

test('R2-M1 仅改 KB（未改 agent）：payload 只带 knowledge_base_ids 快照，不带 agent_ids；只 PUT KB', async (t) => {
  const { calls, api } = bindingApi()
  const saved: any[] = []
  const { vm } = await mountEditor(t, api, saved)
  vm.localKnowledgeBaseIds = ['kb1', 'kb2']
  await flush()
  await vm.saveBindings()
  await flush()

  assert.deepEqual(plain(calls.agents), [], '未改 agent 不发 PUT agent')
  assert.deepEqual(plain(calls.kbs), [[7, 'g-dept', ['kb1', 'kb2']]])
  assert.equal(saved.length, 1)
  assert.deepEqual(plain(saved[0]), {
    ok: true, close: true, remainingDirty: false, group_id: 'g-dept',
    knowledge_base_ids: ['kb1', 'kb2'],
  }, 'R2-M1：仅改 KB 时 payload 只带 knowledge_base_ids 快照与 group_id，不带 agent_ids')
})

test('R2-M1 成员保存成功 payload 带 group_id 与本次 PUT 的 member_ids/member_count', async (t) => {
  const saved: any[] = []
  const { vm } = await mountEditor(t, NOOP_API, saved)
  await vm.saveMembers(['u1', 'u3'])
  await flush()
  assert.deepEqual(plain(saved), [{
    ok: false, close: false, group_id: 'g-dept', member_ids: ['u1', 'u3'], member_count: 2,
  }], 'R2-M1：成员保存成功 payload 必带 group_id + 成员快照')
})

test('R2-M1 绑定保存失败 payload 仍为 {ok:false, close:false}（不带 ids/group_id）', async (t) => {
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => { throw { status: 500 } },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { vm } = await mountEditor(t, api, saved)
  vm.localAgentIds = ['a1', 'a2', 'a3']
  await flush()
  await vm.saveBindings()
  await flush()
  assert.deepEqual(plain(saved), [{ ok: false, close: false }], 'R2-M1：失败 payload 不变')
})

test('R2-M1 无任何改动点保存：零 PUT、失败仅刷新，payload 不带 ids 快照', async (t) => {
  const { calls, api } = bindingApi()
  const saved: any[] = []
  const { vm } = await mountEditor(t, api, saved)
  await vm.saveBindings()
  await flush()
  assert.deepEqual(plain(calls.agents), [], '无改动不发 PUT agent')
  assert.deepEqual(plain(calls.kbs), [], '无改动不发 PUT KB')
  assert.equal(saved.length, 1)
  const payload = plain(saved[0])
  assert.equal(payload.ok, true, '无改动保存通知父层关闭并刷新')
  assert.equal(payload.close, true)
  assert.equal(payload.remainingDirty, false)
  assert.equal('agent_ids' in payload, false, 'R2-M1：无改动分支不带 agent_ids 快照')
  assert.equal('knowledge_base_ids' in payload, false, 'R2-M1：无改动分支不带 knowledge_base_ids 快照')
})

// ---------------------------------------------------------------------------
// R2-M1-3：仅提交类别合并 → Tab 缓存未提交类别保持原值（真实编辑器 payload + 真实 Tab）
// ---------------------------------------------------------------------------

/** 挂载真实 Tab，选中 A 后把 payload 喂给编辑器 onSaved（列表第二次 GET 挂起）。 */
async function mountTabAndSave(t: Parameters<typeof fixture>[0], payload: any, groups: any[]) {
  const pendingList = deferred<any[]>()
  let listCalls = 0
  const api = {
    listPermissionGroups: async () => {
      listCalls += 1
      if (listCalls === 1) return groups
      return pendingList.promise
    },
    ...NOOP_API,
  }
  t.mock.timers.reset()
  const tab = await mountTab(t, api)
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  const editorNode = find(renderFrom(TAB_RENDER, tab.vm), 'PermissionGroupEditor')!
  return { tab, pendingList, listCalls: () => listCalls, editorNode }
}

test('R2-M1 仅改 agent 保存：Tab 按 payload.group_id 合并，仅更新 agent_ids，KB 缓存保持原值', async (t) => {
  const payload = await savedPayloadFromRealEditor(t, {
    prepare: (vm) => { vm.localAgentIds = ['a1', 'a2', 'a3'] },
    save: (vm) => vm.saveBindings(),
  })
  assert.equal(payload.group_id, 'g-dept', 'R2-M1：payload 必带 group_id')
  assert.equal('knowledge_base_ids' in payload, false,
    'R2-M1：仅提交 agent 类别时 payload 不得带 knowledge_base_ids')

  const { tab, pendingList, listCalls, editorNode } = await mountTabAndSave(t, payload, [{ ...deptGroup }])
  void editorNode.props!.onSaved(payload)
  await flush(); await flush()
  assert.equal(listCalls(), 2, '刷新列表请求已发出且挂起')
  const cached = tab.vm.groups.find((g: any) => g.id === 'g-dept')!
  assert.deepEqual(plain(cached.agent_ids), ['a1', 'a2', 'a3'], '提交的 agent 快照已合并')
  assert.deepEqual(plain(cached.knowledge_base_ids), ['kb1', 'kb2', 'kb3'],
    'R2-M1：未提交 KB 类别缓存保持原值，不被 payload 缺失字段覆盖或串用')
  pendingList.resolve([])
  await flush()
})

test('R2-M1 仅改 KB 保存：Tab 按 payload.group_id 合并，仅更新 knowledge_base_ids，agent 缓存保持原值', async (t) => {
  const payload = await savedPayloadFromRealEditor(t, {
    prepare: (vm) => { vm.localKnowledgeBaseIds = ['kb1', 'kb2'] },
    save: (vm) => vm.saveBindings(),
  })
  assert.equal(payload.group_id, 'g-dept', 'R2-M1：payload 必带 group_id')
  assert.equal('agent_ids' in payload, false,
    'R2-M1：仅提交 KB 类别时 payload 不得带 agent_ids')

  const { tab, pendingList, listCalls, editorNode } = await mountTabAndSave(t, payload, [{ ...deptGroup }])
  void editorNode.props!.onSaved(payload)
  await flush(); await flush()
  assert.equal(listCalls(), 2, '刷新列表请求已发出且挂起')
  const cached = tab.vm.groups.find((g: any) => g.id === 'g-dept')!
  assert.deepEqual(plain(cached.knowledge_base_ids), ['kb1', 'kb2'], '提交的 KB 快照已合并')
  assert.deepEqual(plain(cached.agent_ids), ['a1', 'a2'], 'R2-M1：未提交 agent 类别缓存保持原值')
  pendingList.resolve([])
  await flush()
})

// ---------------------------------------------------------------------------
// R2-M1-3：保存在途切组 → 未提交的新组草稿不写新组缓存；发起保存组按 group_id 合并正确快照
// ---------------------------------------------------------------------------

test('R2-M1 保存在途切组：发起保存组按 group_id 合并正确快照，未提交的新组草稿不写新组缓存', async (t) => {
  const pendingAgents = deferred<any>()
  const calls = { agents: [] as any[] }
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => {
      calls.agents.push(args)
      return pendingAgents.promise
    },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const saved: any[] = []
  t.mock.timers.reset()
  const { vm: editor } = await mountEditor(t, api, saved)

  editor.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = editor.saveBindings()
  await flush()
  assert.deepEqual(plain(calls.agents), [[7, 'g-dept', ['a1', 'a2']]], 'PUT 落在发起保存组')
  // 保存在途切到 B 组并改 B 的 agent/KB 草稿（未保存）。
  editor.$.props.group = groupB
  await flush()
  editor.localKnowledgeBaseIds = ['kb-b', 'kb-x']
  await flush()
  editor.localAgentIds = ['b1', 'b2']
  await flush()
  pendingAgents.resolve({})
  await saving
  await flush()

  assert.equal(saved.length, 1)
  const payload = saved[0]
  assert.equal(payload.group_id, 'g-dept', 'R2-M1：payload.group_id 必须是发起保存组 A 的 id（不是当前组 B）')
  assert.equal(payload.ok, true)
  assert.deepEqual(plain(payload.agent_ids), ['a1', 'a2'],
    'R2-M1：agent_ids 是发起保存时的 PUT 快照，不是切组后 B 的勾选')
  assert.equal('knowledge_base_ids' in payload, false,
    'R2-M1：B 的 KB 草稿未提交，payload 不得带 knowledge_base_ids')

  const { tab, pendingList, editorNode } = await mountTabAndSave(
    t, payload, [{ ...deptGroup }, { ...groupB }],
  )
  // 选中 A 后立即切到 B（selectedId=B），A 的保存事件在 B 选中时才到达。
  tab.vm.selectGroup({ ...groupB })
  await flush()
  const savingTab = editorNode.props!.onSaved(payload)
  await flush(); await flush()

  const cacheA = tab.vm.groups.find((g: any) => g.id === 'g-dept')!
  const cacheB = tab.vm.groups.find((g: any) => g.id === 'g-r2-b')!
  assert.deepEqual(plain(cacheA.agent_ids), ['a1', 'a2'],
    'R2-M1：按 payload.group_id 合并到 A 组缓存（当前 selectedId 是 B 也不得写到 B）')
  assert.deepEqual(plain(cacheA.knowledge_base_ids), ['kb1', 'kb2', 'kb3'], 'A 组 KB 未提交，缓存保持原值')
  assert.deepEqual(plain(cacheB.agent_ids), ['b1'],
    'R2-M1：B 组缓存不得被 A 的保存快照或 B 的未提交草稿写入（保持原值）')
  assert.deepEqual(plain(cacheB.knowledge_base_ids), ['kb-b'], 'R2-M1：B 的未提交 KB 草稿不落 B 组缓存')
  // onEditorSaved 按契约 await load()：先放行挂起的列表 GET 再 await，避免死锁。
  pendingList.resolve([])
  await savingTab
  await flush()
})

// ---------------------------------------------------------------------------
// L1：AC-6 行为断言（未选中/关闭后不显示空白编辑器区域；选中才可见）
// ---------------------------------------------------------------------------

test('L1 AC-6 行为：未选中不渲染可见编辑器区，选中后可见，关闭后不再可见', async (t) => {
  const { api } = makeApi()
  const { vm } = await mountTab(t, api)
  // 未选中：要么不挂载编辑器，要么挂载但 visible=false（不得出现可见的空白编辑器区）。
  const beforeEditors = renderFrom(TAB_RENDER, vm).filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(beforeEditors.filter((node) => node.props?.visible === true).length, 0,
    'AC-6：未选中任何组时不得出现可见编辑器区')
  assert.equal(vm.editorVisible, false)

  vm.selectGroup({ ...deptGroup })
  await flush()
  const openedEditors = renderFrom(TAB_RENDER, vm).filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(openedEditors.length, 1, '选中组后渲染一个编辑器')
  assert.equal(openedEditors[0]!.props!.visible, true, '选中组后编辑器 visible=true')

  // 关闭（emit close）：关闭后不得再出现可见编辑器。
  const closeHandler = openedEditors[0]!.props!.onClose as (() => unknown) | undefined
  assert.equal(typeof closeHandler, 'function', '编辑器 close 事件必须接父层')
  await closeHandler!()
  await flush()
  const closedEditors = renderFrom(TAB_RENDER, vm).filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(closedEditors.filter((node) => node.props?.visible === true).length, 0,
    'AC-6：关闭后不得再显示可见编辑器区')
})

// ---------------------------------------------------------------------------
// L3：UserTable .user-table__pager 不重复写 flex 简写与 flex-shrink
// ---------------------------------------------------------------------------

test('L3 .user-table__pager 不同时保留 flex: 0 0 auto 与 flex-shrink: 0（去重）', async () => {
  const source = readFileSync(TABLE, 'utf8')
  const { descriptor } = parse(source, { filename: 'UserTable.vue' })
  const style = descriptor.styles.find((item) => item.scoped)
  assert.ok(style, 'UserTable 必须有 scoped 样式')
  const css = (await less.render(style!.content.replace(/^\s*@import\b.*$/gm, ''))).css
    .replace(/\/\*[\s\S]*?\*\//g, ' ').replace(/\s+/g, ' ')
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  let match: RegExpExecArray | null
  let pagerBody: string | undefined
  while ((match = ruleRe.exec(css))) {
    const selectors = match[1]!.split(',').map((s) => s.replace(/\s+/g, ' ').trim())
    if (selectors.some((sel) => sel === '.user-table__pager' || sel.endsWith(' .user-table__pager'))) {
      pagerBody = match[2]
      break
    }
  }
  assert.ok(pagerBody, '.user-table__pager 规则必须存在')
  const hasShorthandFlex = /flex:\s*0\s+0\s+auto/.test(pagerBody!)
  const hasFlexShrink = /flex-shrink:\s*0/.test(pagerBody!)
  assert.equal(hasShorthandFlex && hasFlexShrink, false,
    'L3：.user-table__pager 不得同时写 flex: 0 0 auto 与 flex-shrink: 0（重复声明，删其一）')
})

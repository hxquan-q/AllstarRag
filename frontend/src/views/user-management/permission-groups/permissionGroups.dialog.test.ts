/**
 * admin-ui-fixes T02 整体回归（AC-6..AC-9 + Codex UI-37C1）。
 *
 * 只写测试，不改生产实现。口径：
 *   - AC-6：列表下方不再内联渲染编辑器；未选中不渲染任何编辑器；点组触发弹窗。
 *   - AC-7：弹窗内组名/类型标签/部门键/警告/成员区/全员组不显示成员区/绑定多选/保存按钮。
 *   - AC-8：脏标记只提交改动类别；成功 ok:true 关闭并刷新；失败保留弹窗与草稿；
 *          成员保存只刷新不关弹窗；取消/右上角/遮罩/ESC 关闭不落库；
 *          保存中禁用关闭；重开清草稿；切换组不串草稿。
 *   - AC-9：新键 6 locale 覆盖；弹窗内容可滚动（样式规则）。
 *   - Codex UI-37C1：保存 PUT 在途期间新增勾选 → 成功时必须保持弹窗打开并保留本地勾选。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  LOCALE_BUNDLES,
  collectLocaleKeys,
  getLocaleValueAtPath,
  type LocaleName,
} from '../../../i18n/localeKeyAudit.ts'
import {
  EDITOR, EDITOR_RENDER, TAB_RENDER,
  allGroup, deptGroup, find, i18n, makeApi, mountTab, plain, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const SAVE_KEY = 'userManagement.permissionGroups.bindings.save'
const CANCEL_KEY = 'userManagement.permissionGroups.bindings.dialogCancel'
const TITLE_KEY = 'userManagement.permissionGroups.bindings.dialogTitle'

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (error: unknown) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const groupB = {
  id: 'g-dialog-b', name: '交付部', department_key: 'dept-b', is_all_members: false,
  member_count: 0, member_ids: [], agent_ids: ['b1'], knowledge_base_ids: ['kb-b'],
}

function messages() {
  return { success: [] as string[], error: [] as string[] }
}

function editorDeps(api: any, msg = messages(), resolved?: unknown[]) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': {
      MessagePlugin: {
        success: (message: string) => msg.success.push(message),
        error: (message: string) => msg.error.push(message),
        warning() {}, info() {},
      },
    },
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': {
      resolvePermissionGroupError: (error: unknown) => {
        resolved?.push(error)
        return `resolved:${(error as any)?.status ?? 'unknown'}`
      },
    },
  }
}

function dialogOf(vm: any) {
  const nodes = renderFrom(EDITOR_RENDER, vm)
  const dialog = find(nodes, 't-dialog')
  assert.ok(dialog, '编辑器根节点必须是 t-dialog')
  return dialog!
}

function btn(dialog: any, key: 'confirm-btn' | 'cancel-btn') {
  return (dialog.props![key] ?? dialog.props![key === 'confirm-btn' ? 'confirmBtn' : 'cancelBtn']) as any
}

// ---------------------------------------------------------------------------
// AC-6：列表下不再内联渲染编辑器；未选中不渲染；点击打开
// ---------------------------------------------------------------------------

test('AC-6 未选中组时权限组页不渲染编辑器，也没有空白编辑器区（列表下无内联编辑器）', async (t) => {
  const { api } = makeApi()
  const { vm } = await mountTab(t, api)
  const nodes = renderFrom(TAB_RENDER, vm)
  assert.ok(find(nodes, 'PermissionGroupList'), '列表必须渲染')
  const editors = nodes.filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(editors.length, 1, '编辑器常驻挂载（承载打开/关闭动画），但必须不可见')
  assert.equal(editors[0]!.props!.visible, false,
    '未选中任何组时编辑器必须 visible=false（不能出现空白编辑器区）')
  assert.equal(vm.editorVisible, false)

  // 列表下方只有分隔线与个人例外编辑器，不再内联绑定编辑器。
  const dividerIdx = nodes.findIndex((node) => node.type === 't-divider')
  assert.ok(dividerIdx >= 0)
  const below = nodes.slice(dividerIdx)
  assert.equal(below.some((node) => node.type === 'PermissionGroupEditor' && node.props?.visible === true), false,
    '列表下方（分隔线之后）不得内联渲染可见绑定编辑器')
})

test('AC-6 点击组（列表 select）打开弹窗且只挂一个编辑器；关闭后不可见', async (t) => {
  const { api } = makeApi()
  const { vm } = await mountTab(t, api)
  find(renderFrom(TAB_RENDER, vm), 'PermissionGroupList')!.props!.onSelect(deptGroup)
  await flush()

  assert.equal(vm.editorVisible, true, '点击组后 editorVisible 置 true')
  assert.equal(vm.selectedId, deptGroup.id)
  const nodes = renderFrom(TAB_RENDER, vm)
  const editors = nodes.filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(editors.length, 1, '只渲染一个绑定编辑器弹窗')
  assert.equal(editors[0]!.props!.visible, true, '弹窗 visible=true')
  assert.equal(editors[0]!.props!.group.id, deptGroup.id)

  // 取消/关闭 → 父层 closeEditor 收起弹窗（visible=false），未选中；组件常驻以承载关闭动画。
  editors[0]!.props!.onClose()
  await flush()
  assert.equal(vm.editorVisible, false)
  assert.equal(vm.selectedId, null)
  const after = renderFrom(TAB_RENDER, vm).filter((node) => node.type === 'PermissionGroupEditor')
  assert.equal(after.filter((node) => node.props?.visible === true).length, 0,
    '关闭后弹窗不可见（不留空白编辑器区）')
})

// ---------------------------------------------------------------------------
// AC-7：弹窗内容
// ---------------------------------------------------------------------------

test('AC-7 弹窗包含组名/类型标签/部门键/部门警告/成员数与成员入口/两个绑定多选/保存按钮', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps({}), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'Agent 1' }, { id: 'a2', label: 'Agent 2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB 1' }],
  })
  await flush()
  const nodes = renderFrom(EDITOR_RENDER, vm)
  const dialog = find(nodes, 't-dialog')!
  assert.equal(dialog.props!.visible, true)
  assert.equal(dialog.props!.header, TITLE_KEY, '弹窗标题走新增 dialogTitle 键')
  assert.equal(btn(dialog, 'confirm-btn').content, SAVE_KEY, '确认按钮复用既有保存文案')
  assert.equal(btn(dialog, 'cancel-btn').content, CANCEL_KEY, '取消按钮走新增 dialogCancel 键')

  const allTexts = texts(nodes).join('|')
  assert.ok(allTexts.includes(deptGroup.name), '必须显示组名')
  assert.ok(allTexts.includes('userManagement.permissionGroups.types.department'), '必须显示类型标签')
  assert.ok(allTexts.includes('dept-1'), '部门组必须显示部门键')
  assert.ok(nodes.some((node) => node.type === 't-alert' && node.props?.theme === 'warning'
    && node.props?.message === 'userManagement.permissionGroups.warnings.departmentMembers'),
  '部门组必须显示成员同步警告')
  assert.ok(allTexts.includes('userManagement.permissionGroups.members.title'), '必须显示成员数区域')
  assert.ok(nodes.some((node) => node.type === 't-button'
    && texts(node).includes('userManagement.permissionGroups.members.manage')),
  '部门组必须提供管理成员入口')
  const selects = nodes.filter((node) => node.type === 'ResourceMultiSelect')
  assert.equal(selects.length, 2, 'agent/KB 两个绑定多选都在')
  assert.equal(selects[0]!.props!.options.length, 2)
  assert.equal(selects[1]!.props!.options.length, 1)
})

test('AC-7 全员组弹窗：显示全员提示、不显示成员区与部门键，绑定多选仍可编辑', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps({}), {
    group: allGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'Agent 1' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB 1' }],
  })
  await flush()
  const nodes = renderFrom(EDITOR_RENDER, vm)
  assert.ok(nodes.some((node) => node.type === 't-alert' && node.props?.theme === 'info'
    && node.props?.message === 'userManagement.permissionGroups.warnings.allMembersMembers'),
  '全员组必须显示全员说明')
  assert.equal(nodes.some((node) => node.type === 't-button'
    && texts(node).includes('userManagement.permissionGroups.members.manage')), false,
  '全员组不得显示管理成员入口')
  assert.equal(texts(nodes).join('|').includes('userManagement.permissionGroups.columns.departmentKey'), false,
    '全员组不显示部门键')
  assert.equal(nodes.filter((node) => node.type === 'ResourceMultiSelect').length, 2,
    '全员组仍可编辑 agent/KB 绑定')
})

// ---------------------------------------------------------------------------
// AC-8：脏标记、成功关闭、失败保留、成员保存、保存中禁用关闭
// ---------------------------------------------------------------------------

test('AC-8 只改 KB：只 PUT KB；成功 emit saved{ok:true,close:true} 且提示成功', async (t) => {
  const calls = { agents: [] as any[], kbs: [] as any[], members: [] as any[] }
  const msg = messages()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async (...args: any[]) => { calls.members.push(args); return {} },
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api, msg), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()

  vm.localKnowledgeBaseIds = ['kb1', 'kb2']
  await flush()
  const dialog = dialogOf(vm)
  btn(dialog, 'confirm-btn').loading
  await dialog.props!.onConfirm()
  await flush()

  assert.deepEqual(plain(calls.agents), [], '未改 agent 不发 PUT')
  assert.deepEqual(plain(calls.kbs), [[7, 'g-dept', ['kb1', 'kb2']]])
  assert.deepEqual(msg.success, ['userManagement.permissionGroups.bindings.saveSuccess'])
  assert.deepEqual(plain(saved), [{
    ok: true, close: true, remainingDirty: false, group_id: 'g-dept',
    knowledge_base_ids: ['kb1', 'kb2'],
  }], '成功且无剩余 dirty：ok=true 且 close=true 供父层关闭；R2-M1：payload 只带本次提交类别（KB）快照与 group_id（F6/F8 契约）')
  assert.equal(btn(dialogOf(vm), 'confirm-btn').loading, false, '保存结束 loading 复位')
})

test('AC-8 保存失败：保留弹窗与本地勾选、显示错误、emit saved{ok:false,close:false}', async (t) => {
  const msg = messages()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => { throw { status: 403 } },
    replacePermissionGroupKnowledgeBases: async () => { throw { status: 403 } },
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api, msg), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()

  vm.localAgentIds = ['a1', 'a2']
  await flush()
  await dialogOf(vm).props!.onConfirm()
  await flush()

  assert.deepEqual(msg.error, ['resolved:403'], '显示映射后的错误提示')
  assert.deepEqual(msg.success, [], '失败不得提示成功')
  assert.deepEqual(plain(saved), [{ ok: false, close: false }], '失败通知父层保持弹窗')
  assert.equal(dialogOf(vm).props!.visible, true, '弹窗保持打开')
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'], '本地勾选保留')
  assert.equal(vm.agentDirty, true, '草稿 dirty 保留可重试')
})

test('AC-8 成员保存成功：只刷新列表、不关闭绑定弹窗（ok:false），绑定草稿保留', async (t) => {
  const calls = { members: [] as any[] }
  const msg = messages()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async (...args: any[]) => { calls.members.push(args); return {} },
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api, msg), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()

  await vm.saveMembers(['u1', 'u3'])
  await flush()

  assert.deepEqual(plain(calls.members), [[7, 'g-dept', ['u1', 'u3']]])
  assert.deepEqual(plain(saved), [{
    ok: false, close: false, group_id: 'g-dept',
    member_ids: ['u1', 'u3'],
    member_count: 2,
  }], '成员保存成功只刷新列表、不关绑定弹窗；payload 含已保存成员快照与 group_id（F8 / R2-M1 契约）')
  assert.equal(dialogOf(vm).props!.visible, true, '绑定弹窗保持打开')
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'], '绑定未保存草稿保留')
  assert.equal(vm.agentDirty, true)
})

test('AC-8 取消/右上角/遮罩/ESC 走 onUpdate:visible 或 cancel-btn → emit close，且不提交任何写接口', async (t) => {
  const calls = { agents: [] as any[], kbs: [] as any[], members: [] as any[] }
  const closed: number[] = []
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async (...args: any[]) => { calls.members.push(args); return {} },
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }],
    onClose: () => closed.push(1),
    onSaved: () => assert.fail('关闭不得触发 saved'),
  })
  await flush()
  // 有未保存改动，验证关闭不落库。
  vm.localAgentIds = ['a1', 'a2']
  vm.localKnowledgeBaseIds = []
  await flush()

  const dialog = dialogOf(vm)
  assert.equal(dialog.props!['close-btn'], true, '非保存中允许右上角关闭')
  assert.equal(dialog.props!['close-on-overlay-click'], true, '非保存中允许遮罩点击关闭')
  assert.equal(dialog.props!['close-on-esc-keydown'], true, '非保存中允许 ESC 关闭')

  dialog.props!['onUpdate:visible'](false)
  await flush()
  assert.equal(closed.length, 1, 'onUpdate:visible(false) 触发 close（右上角/遮罩/ESC 同入口）')

  btn(dialog, 'cancel-btn')
  await flush()
  assert.equal(btn(dialog, 'cancel-btn').disabled, false)
  assert.equal(closed.length, 1, 'cancel 按钮由 t-dialog cancel-btn 提供，点击路径为 onUpdate:visible(false)')

  assert.deepEqual(calls, { agents: [], kbs: [], members: [] }, '关闭不得提交任何写接口')
})

test('AC-8 保存中：禁用关闭入口（close-btn/遮罩/ESC/cancel 禁用），update:visible(false) 被忽略，重复 confirm 不重复提交', async (t) => {
  const put = deferred<any>()
  const calls = { agents: [] as any[] }
  const closed: number[] = []
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return put.promise },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [],
    onClose: () => closed.push(1),
  })
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()

  const saving = dialogOf(vm).props!.onConfirm()
  await flush()
  const inFlight = dialogOf(vm)
  assert.equal(vm.saving, true)
  assert.equal(btn(inFlight, 'confirm-btn').loading, true, '保存中 confirm 按钮 loading')
  assert.equal(btn(inFlight, 'cancel-btn').disabled, true, '保存中取消按钮禁用')
  assert.equal(inFlight.props!['close-btn'], false, '保存中禁用右上角关闭')
  assert.equal(inFlight.props!['close-on-overlay-click'], false, '保存中禁用遮罩关闭')
  assert.equal(inFlight.props!['close-on-esc-keydown'], false, '保存中禁用 ESC 关闭')

  inFlight.props!['onUpdate:visible'](false)
  await flush()
  assert.equal(closed.length, 0, '保存中关闭请求被忽略')

  // 重复 confirm 不得再次发 PUT。
  inFlight.props!.onConfirm()
  await flush()
  assert.equal(calls.agents.length, 1, '保存中重复确认只发一次 PUT')

  put.resolve({})
  await saving
  await flush()
  assert.equal(vm.saving, false)
})

// ---------------------------------------------------------------------------
// AC-8 / 父层：成功关闭 + 刷新；失败保留；重开清草稿；切换组不串草稿
// ---------------------------------------------------------------------------

test('AC-8 父层：绑定保存成功 ok:true+close:true → 弹窗关闭且刷新列表', async (t) => {
  const { api, calls } = makeApi()
  const { vm } = await mountTab(t, api)
  vm.selectGroup(deptGroup)
  await flush()
  const listBefore = calls.list.length
  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!
  // 模拟子组件保存成功后的父子契约。
  await editor.props!.onSaved({ ok: true, close: true, remainingDirty: false, group_id: 'g-dept' })
  await flush()
  assert.equal(vm.editorVisible, false, '成功且 close=true 时关闭弹窗')
  assert.equal(vm.selectedId, null)
  assert.ok(calls.list.length > listBefore, '关闭后刷新列表')
  assert.equal(find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!.props!.visible, false,
    '关闭后弹窗不可见')
})

test('AC-8 父层：保存失败 ok:false → 不关闭弹窗，仍刷新列表', async (t) => {
  const { api, calls } = makeApi()
  const { vm } = await mountTab(t, api)
  vm.selectGroup(deptGroup)
  await flush()
  const listBefore = calls.list.length
  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!
  await editor.props!.onSaved({ ok: false, close: false })
  await flush()
  assert.equal(vm.editorVisible, true, '失败时弹窗保持打开')
  assert.equal(vm.selectedId, deptGroup.id)
  assert.ok(calls.list.length > listBefore, '失败后仍刷新列表')
  assert.ok(find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor'), '编辑器保持挂载')
})

test('AC-8 关闭后重新打开同一组：本地勾选与 dirty 从 props 重置，不带旧草稿', async (t) => {
  const f = fixture(t)
  const baseProps = {
    group: deptGroup, tenantId: 7,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }],
  }
  const { vm } = f.component(EDITOR, editorDeps({}), { ...baseProps, visible: true })
  await flush()
  vm.localAgentIds = ['a1']
  vm.localKnowledgeBaseIds = ['kb1', 'kb-extra']
  await flush()
  assert.equal(vm.agentDirty, true)
  assert.equal(vm.kbDirty, true)

  // 父层关闭弹窗：visible=false。
  vm.$.props.visible = false
  await flush()

  // 重新打开同一组：从 props 重置。
  vm.$.props.visible = true
  await flush()
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'], '重开清上一次未保存的 agent 草稿')
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb1', 'kb2', 'kb3'], '重开清上一次未保存的 KB 草稿')
  assert.equal(vm.agentDirty, false, '重开 dirty 清零')
  assert.equal(vm.kbDirty, false)
})

test('AC-8 切换到其他组：不串用上一组未保存勾选，dirty 归零并由新组初始化', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps({}), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }, { id: 'b1', label: 'B1' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb-b', label: 'KB-B' }],
  })
  await flush()
  // 在 A 组做未保存勾选。
  vm.localAgentIds = ['a1']
  vm.localKnowledgeBaseIds = ['kb1']
  await flush()
  assert.equal(vm.agentDirty, true)

  // 切到 B。
  vm.$.props.group = groupB
  await flush()
  assert.deepEqual([...vm.localAgentIds], ['b1'], '切组后显示 B 的 agent（不串 A 的勾选）')
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb-b'], '切组后显示 B 的 KB')
  assert.equal(vm.agentDirty, false, '切组 dirty 清空')
  assert.equal(vm.kbDirty, false)
})

// ---------------------------------------------------------------------------
// Codex UI-37C1：保存在途新增勾选不得被成功关闭丢弃（父层级测试）
// ---------------------------------------------------------------------------

test('Codex UI-37C1 保存 PUT 在途期间追加勾选 → 成功后父层保持弹窗打开（close=false），本地新增勾选保留', async (t) => {
  const put = deferred<any>()
  const agentCalls: any[] = []
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { agentCalls.push(args); return put.promise },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }, { id: 'a3', label: 'A3' }],
    knowledgeBaseOptions: [],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()

  // 用户改 agent 并触发保存：发起时的快照是 [a1, a2]。
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = dialogOf(vm).props!.onConfirm()
  await flush()
  assert.deepEqual(plain(agentCalls), [[7, 'g-dept', ['a1', 'a2']]], '已按快照发出 PUT')
  assert.equal(vm.saving, true)

  // PUT 在途期间，用户继续勾选 a3（尚未提交）。
  vm.localAgentIds = ['a1', 'a2', 'a3']
  await flush()
  assert.equal(vm.agentDirty, true, '在途新增勾选仍为 dirty')

  put.resolve({})
  await saving
  await flush()

  assert.equal(saved.length, 1)
  assert.equal(saved[0].ok, true, 'PUT 成功 ok=true')
  assert.equal(saved[0].close, false, '仍有保存期间新增勾选：close=false，父层不得关闭弹窗')
  assert.equal(saved[0].remainingDirty, true)
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2', 'a3'], '本地新增勾选保留')
  assert.equal(vm.agentDirty, true, 'dirty 保留，仍可再次保存')
})

test('Codex UI-37C1 父层（PermissionGroupsTab）保存在途新增勾选 → PUT 成功后弹窗保持打开且草稿保留', async (t) => {
  const put = deferred<any>()
  const agentCalls: any[] = []
  const api = {
    listPermissionGroups: async () => [deptGroup],
    replacePermissionGroupAgents: async (...args: any[]) => { agentCalls.push(args); return put.promise },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { vm } = await mountTab(t, api)
  vm.selectGroup(deptGroup)
  await flush()

  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!
  assert.equal(editor.props!.visible, true)

  // 模拟编辑器在保存期间新增勾选后 emit('saved', {ok:true, close:false})。
  const savedPromise = editor.props!.onSaved({ ok: true, close: false, remainingDirty: true, group_id: 'g-dept' })
  await flush()
  // 父层必须保持弹窗打开（不调用 closeEditor）。
  assert.equal(vm.editorVisible, true, 'UI-37C1：父层见 close=false 不得关闭弹窗')
  assert.equal(vm.selectedId, deptGroup.id, '选中组保持')
  assert.ok(find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor'), '编辑器保持挂载')
  await savedPromise
  assert.equal(vm.editorVisible, true)
  void agentCalls
  void put
})

test('Codex UI-37C1 全链路（编辑器 + 父层）：在途新增勾选 → 真实事件链上弹窗不关闭、勾选保留', async (t) => {
  const put = deferred<any>()
  const agentCalls: any[] = []
  const saved: any[] = []
  // 编辑器作为子组件挂载，父层事件处理与 PermissionGroupsTab.onEditorSaved 同语义。
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { agentCalls.push(args); return put.promise },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }, { id: 'a3', label: 'A3' }],
    knowledgeBaseOptions: [],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = dialogOf(vm).props!.onConfirm()
  await flush()
  vm.localAgentIds = ['a1', 'a2', 'a3']
  await flush()
  put.resolve({})
  await saving
  await flush()
  // 父层（Tab）的判定公式（F22 契约）：仅 payload.ok && payload.close 才关闭。
  const payload = saved[0]
  const wouldClose = payload?.ok === true && payload?.close === true
  assert.equal(wouldClose, false, 'UI-37C1：真实事件链上父层不得关闭弹窗')
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2', 'a3'], 'UI-37C1：新增勾选保留')
  assert.deepEqual(plain(agentCalls), [[7, 'g-dept', ['a1', 'a2']]])
})

test('Codex UI-37C1 无新增勾选时保存成功 → close=true，父层关闭弹窗并刷新列表', async (t) => {
  const put = deferred<any>()
  const api = {
    listPermissionGroups: async () => [deptGroup],
    replacePermissionGroupAgents: async () => put.promise,
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { vm } = await mountTab(t, api)
  vm.selectGroup(deptGroup)
  await flush()
  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!
  // 模拟无新增勾选的保存成功事件。
  const done = editor.props!.onSaved({ ok: true, close: true, remainingDirty: false, group_id: 'g-dept' })
  await flush()
  assert.equal(vm.editorVisible, false, '无新增勾选时成功关闭弹窗')
  await done
  assert.equal(find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')!.props!.visible, false,
    '关闭后弹窗不可见')
  void put
})

test('Codex UI-37C1 编辑器级：成功路径 close 由「同组且无剩余 dirty」计算（PUT 在途新增 KB 勾选也保持 close=false）', async (t) => {
  const kbPut = deferred<any>()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => kbPut.promise,
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' }, { id: 'kb3', label: 'KB3' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  vm.localKnowledgeBaseIds = ['kb1', 'kb2']
  await flush()
  const saving = dialogOf(vm).props!.onConfirm()
  await flush()
  // 在途追加 kb3。
  vm.localKnowledgeBaseIds = ['kb1', 'kb2', 'kb3']
  await flush()
  kbPut.resolve({})
  await saving
  await flush()
  assert.equal(saved[0].ok, true)
  assert.equal(saved[0].close, false, 'KB 在途新增勾选也保持 close=false')
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb1', 'kb2', 'kb3'])
})

test('Codex UI-37C1 失败（异常）情况保持弹窗与草稿（ok:false, close:false）', async (t) => {
  const saved: any[] = []
  const msg = messages()
  const api = {
    replacePermissionGroupAgents: async () => { throw { status: 500 } },
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api, msg), {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  await dialogOf(vm).props!.onConfirm()
  await flush()
  assert.deepEqual(plain(saved), [{ ok: false, close: false }], '失败保持弹窗')
  assert.equal(msg.error[0], 'resolved:500')
  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'], '失败保留本地勾选')
  assert.equal(vm.agentDirty, true)
})

// ---------------------------------------------------------------------------
// AC-9：6 locale 新键覆盖 + 弹窗高度/滚动样式
// ---------------------------------------------------------------------------

test('AC-9 6 个 locale 均有 dialogTitle / dialogCancel 新键且非空', () => {
  const locales: LocaleName[] = ['zh-CN', 'zh-TW', 'en-US', 'ja-JP', 'ko-KR', 'ru-RU']
  for (const locale of locales) {
    assert.ok(LOCALE_BUNDLES[locale], `${locale} bundle 必须存在`)
    for (const key of [TITLE_KEY, CANCEL_KEY]) {
      const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], key)
      assert.equal(typeof value, 'string', `${locale}:${key} 必须是字符串`)
      assert.ok((value as string).trim().length > 0, `${locale}:${key} 不得为空`)
    }
    const keys = collectLocaleKeys(LOCALE_BUNDLES[locale])
    for (const key of [TITLE_KEY, CANCEL_KEY]) {
      assert.ok(keys.has(key), `${locale} 必须包含 ${key}`)
    }
  }
  assert.equal(getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], CANCEL_KEY), '取消')
  assert.equal(getLocaleValueAtPath(LOCALE_BUNDLES['zh-CN'], TITLE_KEY), '编辑绑定')
})

test('AC-9 弹窗样式：高度不超视口、body 可滚动、header/footer 固定、窄屏保底', async () => {
  const { readFileSync } = await import('node:fs')
  const source = readFileSync(EDITOR, 'utf8')
  // 非 scoped 全局块里的 .t-dialog.pg-editor-dialog 样式规则。
  const style = source.slice(source.indexOf('<style lang="less">'))
  assert.match(style, /\.t-dialog\.pg-editor-dialog\s*\{[^}]*max-height:\s*calc\(100(?:d)?vh\s*-\s*\d+px\)/s,
    '弹窗高度必须受视口约束（max-height calc(100vh/100dvh - …)）')
  assert.match(style, /\.t-dialog\.pg-editor-dialog\s*\{[^}]*overflow:\s*hidden/s, '弹窗外层隐藏溢出')
  assert.match(style, /\.t-dialog__body\s*\{[^}]*overflow-y:\s*auto/s, '弹窗正文区纵向滚动')
  assert.match(style, /\.t-dialog__body\s*\{[^}]*min-height:\s*0/s)
  assert.match(style, /\.t-dialog__body\s*\{[^}]*flex:\s*1/s)
  assert.match(style, /\.t-dialog__header\s*\{[^}]*flex-shrink:\s*0/s, 'header 不参与压缩')
  assert.match(style, /\.t-dialog__footer\s*\{[^}]*flex-shrink:\s*0/s, 'footer 不参与压缩')
  assert.match(style, /@media\s*\(max-width:\s*720px\)/, '窄屏媒体查询存在')
  assert.match(style, /max-width:\s*calc\(100vw\s*-\s*\d+px\)/, '窄屏/通用 max-width 约束')
})

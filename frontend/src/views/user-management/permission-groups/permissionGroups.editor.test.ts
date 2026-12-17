/**
 * T12 / AC-9：权限组列表、建组/改名弹窗、成员与 agent/KB 绑定。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, FORM, FORM_RENDER, LIST, LIST_RENDER, MEMBERS, MEMBERS_RENDER,
  allGroup, deptGroup, findAll, find, flatten, i18n, makeApi, plain, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

test('列表展示组名、部门键、全员标识、成员数、agent 数与 KB 数（AC-9）', (t) => {
  const f = fixture(t)
  const selected: unknown[] = []
  const renamed: unknown[] = []
  const removed: unknown[] = []
  const { vm } = f.component(LIST, {
    'vue-i18n': i18n(),
    '@/api/system/permissionGroups': {},
  }, {
    groups: [deptGroup, allGroup],
    selectedId: 'g-dept',
    onSelect: (group: unknown) => selected.push(group),
    onRename: (group: unknown) => renamed.push(group),
    onDelete: (group: unknown) => removed.push(group),
  })

  assert.deepEqual([...vm.columns].map((column: any) => column.colKey), [
    'name', 'type', 'departmentKey', 'members', 'agents', 'knowledgeBases', 'actions',
  ])
  assert.equal(vm.rowClassName({ row: deptGroup }), 'pg-list__row--active')
  assert.equal(vm.rowClassName({ row: allGroup }), '')

  const nodes = renderFrom(LIST_RENDER, vm)
  const table = find(nodes, 't-table')!
  assert.deepEqual((table.props!.data as any[]).map((group) => group.id), ['g-dept', 'g-all'])
  const slots = table.children as Record<string, (slotProps: any) => unknown>

  const deptRow = {
    name: texts(slots.name!({ row: deptGroup })).join(''),
    type: texts(slots.type!({ row: deptGroup })).join(''),
    departmentKey: texts(slots.departmentKey!({ row: deptGroup })).join(''),
    members: texts(slots.members!({ row: deptGroup })).join(''),
    agents: texts(slots.agents!({ row: deptGroup })).join(''),
    knowledgeBases: texts(slots.knowledgeBases!({ row: deptGroup })).join(''),
  }
  assert.equal(deptRow.name, '研发部')
  assert.equal(deptRow.type, 'userManagement.permissionGroups.types.department')
  assert.equal(deptRow.departmentKey, 'dept-1')
  assert.equal(deptRow.members, '7')
  assert.equal(deptRow.agents, '2')
  assert.equal(deptRow.knowledgeBases, '3')

  const deptActions = flatten(slots.actions!({ row: deptGroup }))
  assert.ok(find(deptActions, 't-popconfirm'), '部门组必须有删除入口')
  assert.ok(texts(slots.actions!({ row: deptGroup })).includes('userManagement.permissionGroups.actions.delete'))

  const allRow = {
    type: texts(slots.type!({ row: allGroup })).join(''),
    departmentKey: texts(slots.departmentKey!({ row: allGroup })).join(''),
    members: texts(slots.members!({ row: allGroup })).join(''),
  }
  assert.equal(allRow.type, 'userManagement.permissionGroups.types.allMembers')
  assert.equal(allRow.departmentKey, '—', '全员组不显示部门键')
  assert.equal(allRow.members, 'userManagement.permissionGroups.allMembersDynamic')
  const allActions = flatten(slots.actions!({ row: allGroup }))
  assert.equal(find(allActions, 't-popconfirm'), undefined,
    '全员组不提供删除入口（D54）')
  assert.equal(
    allActions.filter((node) => node.type === 't-button')
      .some((node) => texts(node).includes('userManagement.permissionGroups.actions.rename')),
    false,
    '全员组不提供改名入口（A1：只能编辑 agent/KB 绑定，D54）',
  )

  // 行内动作事件接线。
  const nameButton = flatten(slots.name!({ row: deptGroup }))[0]!
  nameButton.props!.onClick()
  assert.deepEqual(selected, [deptGroup])
  find(flatten(slots.actions!({ row: deptGroup })), 't-popconfirm')!.props!.onConfirm()
  assert.deepEqual(removed, [deptGroup])
  const renameButton = flatten(slots.actions!({ row: deptGroup }))
    .filter((node) => node.type === 't-button')
    .find((node) => texts(node).includes('userManagement.permissionGroups.actions.rename'))!
  renameButton.props!.onClick()
  assert.deepEqual(renamed, [deptGroup])
})

test('建组：部门组缺 department_key 不允许提交；全员组不带部门键（AC-9）', async (t) => {
  const { api, calls } = makeApi()
  const f = fixture(t)
  const completed: number[] = []
  const closed: number[] = []
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'create', tenantId: 7, group: null, allMembersExists: false,
    onCompleted: () => completed.push(1), onClose: () => closed.push(1),
  })

  vm.$.props.visible = true
  await flush()
  assert.equal(vm.form.type, 'department')
  assert.equal(vm.rules.departmentKey[0].required, true, '部门组必须填写部门键')
  vm.form.type = 'all'
  assert.equal(vm.rules.departmentKey.length, 0, '全员组不要求部门键')

  // 校验不通过（例如缺部门键）时不得调用创建接口。
  vm.form.type = 'department'
  vm.form.name = '研发部'
  vm.formRef = { validate: async () => false }
  await vm.submit()
  assert.equal(calls.create.length, 0)

  vm.formRef = { validate: async () => true }
  vm.form.departmentKey = ' dept-9 '
  vm.form.name = ' 研发部 '
  await vm.submit()
  assert.deepEqual(plain(calls.create), [[7, { name: '研发部', department_key: 'dept-9', is_all_members: false }]])
  assert.equal(completed.length, 1)
  assert.equal(closed.length, 1)

  vm.form.type = 'all'
  await vm.submit()
  assert.deepEqual(plain(calls.create[1]), [7, { name: '研发部', is_all_members: true }], '全员组不带 department_key')
})

test('已存在全员组时全员单选禁用并提示，不能重复创建（AC-9）', async (t) => {
  const { api } = makeApi()
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'create', tenantId: 7, group: null, allMembersExists: true,
  })

  vm.$.props.visible = true
  await flush()
  const nodes = renderFrom(FORM_RENDER, vm)
  const allRadio = findAll(nodes, 't-radio').find((node) => node.props?.value === 'all')!
  assert.equal(allRadio.props!.disabled, true, '已存在全员组时不能再建')
  assert.ok(nodes.some((node) => texts(node).includes('userManagement.permissionGroups.createDialog.allMembersDisabled')))
})

test('部门组改名提交 PATCH 载荷（AC-9；全员组改名入口由 A1 关闭）', async (t) => {
  const { api, calls } = makeApi()
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'rename', tenantId: 7, group: deptGroup, allMembersExists: true,
  })

  vm.$.props.visible = true
  await flush()
  assert.equal(vm.form.name, '研发部')
  vm.form.name = ' 研发组 '
  vm.formRef = { validate: async () => true }
  await vm.submit()
  assert.deepEqual(calls.rename, [[7, 'g-dept', '研发组']])
})

test('部门组成员编辑显示同步覆盖警告；全员组隐藏成员编辑入口（AC-9 / F12）', (t) => {
  const f = fixture(t)
  const agentOptions = [{ id: 'a1', label: 'Agent 1' }]
  const kbOptions = [{ id: 'kb1', label: 'KB 1' }]
  const baseDeps = {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {},
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }

  const dept = f.component(EDITOR, baseDeps, {
    group: deptGroup, tenantId: 7, visible: true, agentOptions, knowledgeBaseOptions: kbOptions,
  }).vm as any
  const deptNodes = renderFrom(EDITOR_RENDER, dept)
  assert.ok(deptNodes.some((node) => node.type === 't-alert' && node.props?.theme === 'warning'
    && node.props?.message === 'userManagement.permissionGroups.warnings.departmentMembers'),
  '部门组必须提示以云之家同步为准、手工增删会被覆盖、个别人用个人例外')
  assert.ok(deptNodes.some((node) => node.type === 't-button'
    && texts(node).includes('userManagement.permissionGroups.members.manage')))

  const all = f.component(EDITOR, baseDeps, {
    group: allGroup, tenantId: 7, visible: true, agentOptions, knowledgeBaseOptions: kbOptions,
  }).vm as any
  const allNodes = renderFrom(EDITOR_RENDER, all)
  assert.ok(allNodes.some((node) => node.type === 't-alert' && node.props?.theme === 'info'
    && node.props?.message === 'userManagement.permissionGroups.warnings.allMembersMembers'))
  assert.equal(allNodes.some((node) => node.type === 't-button'
    && texts(node).includes('userManagement.permissionGroups.members.manage')), false,
  '全员组不得提供成员增删入口')
})

test('成员确认提交完整 member_ids（原成员 + 新增 − 移除）（AC-9）', async (t) => {
  const f = fixture(t)
  const listCalls: any[] = []
  const confirmed: string[][] = []
  const { vm } = f.component(MEMBERS, {
    'vue-i18n': i18n(),
    '@/api/user-management': {
      listUsers: async (...args: any[]) => {
        listCalls.push(args)
        return { success: true, data: { items: [
          { user_id: 'u1', email: 'u1@example.com', username: 'u1' },
          { user_id: 'u2', email: 'u2@example.com', username: 'u2' },
          { user_id: 'u3', email: 'u3@example.com', username: 'u3' },
        ], total: 3, role_counts: { viewer: 0, contributor: 0, admin: 0, owner: 0 } } }
      },
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, tenantId: 7, memberIds: ['u1', 'u2'],
    onConfirm: (ids: string[]) => confirmed.push(ids),
    onClose() {},
  })

  vm.$.props.visible = true
  await flush(); await flush()
  assert.deepEqual(plain(listCalls[0]), [7, { page: 1, page_size: 20 }])
  assert.deepEqual([...vm.selectedIds], ['u1', 'u2'], '打开时必须预选当前成员')

  // 新增 u3、移除 u2：模板 checkbox-group 的 change 事件更新选择集。
  const group = findAll(renderFrom(MEMBERS_RENDER, vm), 't-checkbox-group')[0]!
  assert.deepEqual(plain(group.props!.value), ['u1', 'u2'])
  group.props!.onChange(['u1', 'u3'])
  await flush()
  assert.deepEqual([...vm.selectedIds], ['u1', 'u3'])

  vm.confirm()
  assert.deepEqual(plain(confirmed), [['u1', 'u3']], '确认时提交完整成员集合')

  vm.keyword = 'bob'
  vm.onSearch()
  await flush()
  assert.deepEqual(plain(listCalls.at(-1)![1]), { page: 1, page_size: 20, q: 'bob' })
})

test('成员弹窗错误态显示提示并可重试（AC-9）', async (t) => {
  let fail = true
  const f = fixture(t)
  const { vm } = f.component(MEMBERS, {
    'vue-i18n': i18n(),
    '@/api/user-management': {
      listUsers: async () => {
        if (fail) throw { status: 403 }
        return { success: true, data: { items: [], total: 0, role_counts: { viewer: 0, contributor: 0, admin: 0, owner: 0 } } }
      },
    },
    './permissionGroupErrors': { resolvePermissionGroupError: (error: any) => `resolved:${error.status}` },
  }, { visible: false, tenantId: 7, memberIds: [], onConfirm() {}, onClose() {} })

  vm.$.props.visible = true
  await flush(); await flush()
  assert.equal(vm.loadError, 'resolved:403')
  const nodes = renderFrom(MEMBERS_RENDER, vm)
  const retry = nodes.filter((node) => node.type === 't-button')
    .find((node) => texts(node).includes('userManagement.permissionGroups.retry'))!
  fail = false
  retry.props!.onClick()
  await flush()
  assert.equal(vm.loadError, '')
})

test('agent/KB 绑定保存 PUT 改动类别；全员组同样可编辑绑定（AC-9 / F12）', async (t) => {
  const f = fixture(t)
  const calls: Record<string, any[]> = { agents: [], kbs: [] }
  const saved: number[] = []
  const api = {
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return {} },
    replacePermissionGroupMembers: async (...args: any[]) => args,
  }
  const agentOptions = [{ id: 'a1', label: 'Agent 1' }, { id: 'a2', label: 'Agent 2' }]
  const kbOptions = [{ id: 'kb1', label: 'KB 1' }]

  for (const group of [deptGroup, allGroup]) {
    calls.agents = []; calls.kbs = []
    const { vm } = f.component(EDITOR, {
      'vue-i18n': i18n(),
      'tdesign-vue-next': simpleMessage(),
      '@/api/system/permissionGroups': api,
      './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
    }, {
      group, tenantId: 7, visible: true, agentOptions, knowledgeBaseOptions: kbOptions,
      onSaved: () => saved.push(1),
    })

    const nodes = renderFrom(EDITOR_RENDER, vm)
    const selects = findAll(nodes, 'ResourceMultiSelect')
    assert.equal(selects.length, 2)
    // 勾选新 agent（保留原有 a1）→ 全量数组；同时改动 KB。
    // C-L2 起只提交改动过的类别，本用例两类都改，验证两类都能落库。
    selects[0]!.props!['onUpdate:modelValue'](['a1', 'a2'])
    vm.localKnowledgeBaseIds = ['kb1', 'kb-new']
    await flush()
    assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'])

    // 新弹窗把保存按钮改为 t-dialog 的 confirm-btn 属性，确认入口是 onConfirm。
    const dialog = find(nodes, 't-dialog')
    assert.ok(dialog, '编辑器根节点必须是 t-dialog 弹窗')
    const confirmBtn = (dialog!.props!.confirmBtn ?? dialog!.props!['confirm-btn']) as any
    assert.equal(confirmBtn?.content, 'userManagement.permissionGroups.bindings.save',
      '保存按钮文案走 t-dialog confirm-btn')
    assert.ok(dialog!.props!.onConfirm, '保存必须挂到 t-dialog onConfirm')
    dialog!.props!.onConfirm()
    await flush(); await flush()
    assert.deepEqual(plain(calls.agents), [[7, group.id, ['a1', 'a2']]], `${group.id} 保存 agent 全量`)
    assert.deepEqual(plain(calls.kbs), [[7, group.id, ['kb1', 'kb-new']]], `${group.id} 保存 KB 全量`)
  }
  assert.ok(saved.length >= 2)
})

test('部门组成员保存调用成员覆盖接口；无改动保存不提交任何绑定（AC-9 / C-L2）', async (t) => {
  const f = fixture(t)
  const memberCalls: any[] = []
  const agentCalls: any[] = []
  const kbCalls: any[] = []
  const savedPayloads: any[] = []
  const api = {
    replacePermissionGroupMembers: async (...args: any[]) => { memberCalls.push(args); return {} },
    replacePermissionGroupAgents: async (...args: any[]) => { agentCalls.push(args); return {} },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { kbCalls.push(args); return {} },
  }
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: deptGroup, tenantId: 7, visible: true, agentOptions: [], knowledgeBaseOptions: [],
    onSaved: (payload: any) => savedPayloads.push(payload),
  })

  await vm.saveMembers(['u1', 'u3'])
  assert.deepEqual(memberCalls, [[7, 'g-dept', ['u1', 'u3']]])

  // C-L2：没有任何用户改动时点击保存，不得对 agent / KB 发任何 PUT。
  // 实现提示成功或静默 no-op 均可，这里只锁“零 PUT”，不锁 toast 文案。
  // 新弹窗的保存入口是 t-dialog 的 confirm-btn / onConfirm。
  const nodes = renderFrom(EDITOR_RENDER, vm)
  const dialog = find(nodes, 't-dialog')
  assert.ok(dialog, '编辑器根节点必须是 t-dialog 弹窗')
  const confirmBtn = (dialog!.props!.confirmBtn ?? dialog!.props!['confirm-btn']) as any
  assert.equal(confirmBtn?.content, 'userManagement.permissionGroups.bindings.save',
    '保存按钮文案走 t-dialog confirm-btn')
  assert.ok(dialog!.props!.onConfirm, '保存必须挂到 t-dialog onConfirm')
  dialog!.props!.onConfirm()
  await flush(); await flush()
  assert.deepEqual(agentCalls, [], '无改动保存不得 PUT agent')
  assert.deepEqual(kbCalls, [], '无改动保存不得 PUT KB')
  assert.deepEqual(plain(savedPayloads), [
    { ok: false, close: false, member_ids: ['u1', 'u3'], member_count: 2 },
    {
      ok: true, close: true, remainingDirty: false,
      agent_ids: ['a1', 'a2'],
      knowledge_base_ids: ['kb1', 'kb2', 'kb3'],
    },
  ], '成员保存只刷新不关窗（ok:false）；无改动点保存通知父层可关闭并刷新（零 PUT）；payload 含已保存快照（F6/F8 契约）')
})

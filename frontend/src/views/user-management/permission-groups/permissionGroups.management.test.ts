/**
 * T12 / AC-9：权限组 Tab 的列表、CRUD、成员与 agent/KB 绑定。
 *
 * 用仓库既有 vueFixture 挂载真实 SFC 的 script setup，并单独编译模板，
 * 从渲染出的 VNode 断言门控、空态/错误态/警告文案与事件接线；API 全部打桩。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import * as vue from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'

const TAB = new URL('./PermissionGroupsTab.vue', import.meta.url)
const LIST = new URL('./PermissionGroupList.vue', import.meta.url)
const EDITOR = new URL('./PermissionGroupEditor.vue', import.meta.url)
const FORM = new URL('./PermissionGroupFormDialog.vue', import.meta.url)
const MEMBERS = new URL('./MemberSelectDialog.vue', import.meta.url)
const USER_MANAGEMENT = new URL('../UserManagement.vue', import.meta.url)

type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

function compileTemplate(file: URL) {
  const filename = file.pathname.split('/').pop()!
  const { descriptor } = parseSfc(readFileSync(file, 'utf8'), { filename })
  assert.ok(descriptor.template, `${filename} 必须有模板`)
  const { code } = compile(descriptor.template.content, {
    mode: 'function', prefixIdentifiers: true, filename,
  })
  return new Function('Vue', code)(vue) as (ctx: any, cache: unknown[]) => unknown
}

const TAB_RENDER = compileTemplate(TAB)
const LIST_RENDER = compileTemplate(LIST)
const EDITOR_RENDER = compileTemplate(EDITOR)
const FORM_RENDER = compileTemplate(FORM)
const MEMBERS_RENDER = compileTemplate(MEMBERS)
const USER_MANAGEMENT_RENDER = compileTemplate(USER_MANAGEMENT)

function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean' || typeof vnode === 'string') return out
  if (Array.isArray(vnode)) { for (const item of vnode) flatten(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  const children: unknown = node.children
  if (typeof children === 'function') {
    if (children.length === 0) flatten((children as () => unknown)(), out)
  } else if (Array.isArray(children)) {
    flatten(children, out)
  } else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      // 行插槽按 { row } 解构，这里只展开无参插槽。
      if (typeof slot === 'function' && slot.length === 0) flatten(slot(), out)
    }
  }
  return out
}

function renderFrom(render: (ctx: any, cache: unknown[]) => unknown, vm: any): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      const props = target.props
      if (props && key in props) return props[key]
      return target[key]
    },
    set(target, key: string, value) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(render(ctx, [])) } finally { console.warn = originalWarn }
}

function texts(vnode: unknown, out: string[] = []): string[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (typeof vnode === 'string') { out.push(vnode); return out }
  if (Array.isArray(vnode)) { for (const item of vnode) texts(item, out); return out }
  const node = vnode as VNode
  if (typeof node.children === 'string') out.push(node.children)
  else if (Array.isArray(node.children)) texts(node.children, out)
  else if (node.children && typeof node.children === 'object') {
    for (const slot of Object.values(node.children as Record<string, unknown>)) {
      if (typeof slot === 'function' && slot.length === 0) texts(slot(), out)
    }
  }
  return out
}

const find = (nodes: VNode[], type: string) => nodes.find((node) => node.type === type)
const findAll = (nodes: VNode[], type: string) => nodes.filter((node) => node.type === type)
/** 组件脚本在 vm 新上下文里创建的对象/数组原型不同，比较前转成普通 JSON。 */
const plain = (value: unknown) => JSON.parse(JSON.stringify(value))

/** 用最小上下文渲染 UserManagement 模板，只观察 Tab 与面板门控。 */
function renderUserManagement(overrides: Record<string, unknown>): VNode[] {
  const target: Record<string, unknown> = {
    t: (key: string) => key,
    capabilitiesPending: false,
    canView: true,
    activeTab: 'members',
    canSeeInvites: false,
    canSeeOperations: false,
    isSystemAdmin: false,
    singleTenant: true,
    tenantId: 7,
    ...overrides,
  }
  const ctx = new Proxy(target, {
    get(source, key: string) { return source[key] },
    set(source, key: string, value) { source[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(USER_MANAGEMENT_RENDER(ctx, [])) } finally { console.warn = originalWarn }
}

test('权限组 Tab 与面板仅系统管理员渲染（AC-9 / C4）', () => {
  const isGrantsTab = (node: VNode) => node.type === 't-tab-panel'
    && node.props?.value === 'permission-groups'
  const isGrantsPanel = (node: VNode) => node.type === 'PermissionGroupsTab'

  const adminNodes = renderUserManagement({ isSystemAdmin: true })
  assert.equal(adminNodes.filter(isGrantsTab).length, 1, '系统管理员应看到权限组 Tab')
  assert.equal(adminNodes.filter(isGrantsPanel).length, 0, '未选中权限组 Tab 时不挂载面板')

  const adminSelected = renderUserManagement({ isSystemAdmin: true, activeTab: 'permission-groups' })
  assert.equal(adminSelected.filter(isGrantsPanel).length, 1, '选中后挂载权限组面板')

  const viewerNodes = renderUserManagement({ isSystemAdmin: false })
  assert.equal(viewerNodes.filter(isGrantsTab).length, 0, '非系统管理员不渲染权限组 Tab')
  const viewerSelected = renderUserManagement({ isSystemAdmin: false, activeTab: 'permission-groups' })
  assert.equal(viewerSelected.filter(isGrantsPanel).length, 0, '非系统管理员即使伪造 Tab 也不挂载面板')
})


const deptGroup = {
  id: 'g-dept', name: '研发部', department_key: 'dept-1', is_all_members: false,
  member_count: 7, member_ids: ['u1', 'u2'], agent_ids: ['a1', 'a2'], knowledge_base_ids: ['kb1', 'kb2', 'kb3'],
}
const allGroup = {
  id: 'g-all', name: '全员', department_key: '', is_all_members: true,
  member_count: 120, member_ids: [], agent_ids: ['a1'], knowledge_base_ids: ['kb1'],
}

const i18n = () => ({ useI18n: () => ({ t: (key: string) => key }) })
const messages = () => ({ success: [] as string[], error: [] as string[] })

function tabDeps(api: any, errors: (e: unknown) => string, msg: ReturnType<typeof messages>) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': {
      MessagePlugin: {
        success: (m: string) => msg.success.push(m),
        error: (m: string) => msg.error.push(m),
        warning() {}, info() {},
      },
    },
    '@/api/system/permissionGroups': api,
    '@/api/agent': { listAgents: async () => ({ data: [{ id: 'a1', name: 'Agent 1' }] }) },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [{ id: 'kb1', name: 'KB 1' }] }) },
    './permissionGroupErrors': { resolvePermissionGroupError: errors },
    'tdesign-vue-next/types': {},
  }
}

function makeApi(overrides: Record<string, any> = {}) {
  const calls: Record<string, any[]> = {
    list: [], create: [], rename: [], remove: [], members: [], agents: [], kbs: [],
  }
  const api = {
    listPermissionGroups: async (...args: any[]) => { calls.list.push(args); return [deptGroup, allGroup] },
    createPermissionGroup: async (...args: any[]) => { calls.create.push(args); return deptGroup },
    renamePermissionGroup: async (...args: any[]) => { calls.rename.push(args); return deptGroup },
    deletePermissionGroup: async (...args: any[]) => { calls.remove.push(args) },
    replacePermissionGroupMembers: async (...args: any[]) => { calls.members.push(args); return deptGroup },
    replacePermissionGroupAgents: async (...args: any[]) => { calls.agents.push(args); return deptGroup },
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => { calls.kbs.push(args); return deptGroup },
    ...overrides,
  }
  return { api, calls }
}

async function mountTab(t: TestContext, api: any) {  const f = fixture(t)
  const msg = messages()
  const resolved: unknown[] = []
  const { vm } = f.component(
    TAB,
    tabDeps(api, (e: unknown) => { resolved.push(e); return `resolved:${(e as any)?.status ?? 'unknown'}` }, msg),
    { tenantId: 7 },
  )
  await flush(); await flush()
  return { vm: vm as any, msg, resolved }
}

test('权限组 Tab 拉取列表与资源选项，并展示组名/部门键/成员数/agent/KB 数（AC-9）', async (t) => {
  const { api, calls } = makeApi()
  const { vm } = await mountTab(t, api)

  assert.deepEqual(calls.list[0], [7], '列表按当前 tenantId 拉取')
  assert.deepEqual([...vm.groups].map((group: any) => group.name), ['研发部', '全员'])
  assert.deepEqual(plain([...vm.agentOptions]), [{ id: 'a1', label: 'Agent 1' }])
  assert.deepEqual(plain([...vm.knowledgeBaseOptions]), [{ id: 'kb1', label: 'KB 1' }])
  assert.equal(vm.hasAllMembersGroup, true)

  const nodes = renderFrom(TAB_RENDER, vm)
  const list = find(nodes, 'PermissionGroupList')
  assert.ok(list, '非空列表必须渲染 PermissionGroupList')
  assert.deepEqual((list!.props!.groups as any[]).map((group) => group.name), ['研发部', '全员'])
  // 已存在全员组时展示提示，避免重复创建。
  assert.ok(nodes.some((node) => node.type === 't-alert'
    && node.props?.message === 'userManagement.permissionGroups.allMembersExistsHint'))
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
  assert.equal(find(flatten(slots.actions!({ row: allGroup })), 't-popconfirm'), undefined,
    '全员组不提供删除入口（D54）')

  // 行内动作事件接线。
  const nameButton = flatten(slots.name!({ row: deptGroup }))[0] as VNode
  nameButton.props!.onClick()
  assert.deepEqual(selected, [deptGroup])
  const popconfirm = find(flatten(slots.actions!({ row: deptGroup })), 't-popconfirm')!
  popconfirm.props!.onConfirm()
  assert.deepEqual(removed, [deptGroup])
  const renameButton = flatten(slots.actions!({ row: deptGroup }))
    .filter((node) => node.type === 't-button')
    .find((node) => texts(node).includes('userManagement.permissionGroups.actions.rename'))!
  renameButton.props!.onClick()
  assert.deepEqual(renamed, [deptGroup])
})

test('空列表显示明确空态；加载中显示加载文案（AC-9）', async (t) => {
  const { api } = makeApi({ listPermissionGroups: async () => [] })
  const { vm } = await mountTab(t, api)
  assert.equal(vm.loading, false)
  const nodes = renderFrom(TAB_RENDER, vm)
  const empty = find(nodes, 't-empty')
  assert.ok(empty, '空列表必须渲染空态')
  assert.equal(empty!.props!.description, 'userManagement.permissionGroups.empty')

  vm.loading = true
  const loadingNodes = renderFrom(TAB_RENDER, vm)
  assert.ok(loadingNodes.some((node) => node.type === 't-loading'))
  assert.ok(loadingNodes.some((node) => texts(node).includes('userManagement.permissionGroups.loading')))
})

test('接口失败显示中文错误态并可点击重试（AC-9）', async (t) => {
  let fail = true
  const { api, calls } = makeApi({
    listPermissionGroups: async (...args: any[]) => {
      calls.list.push(args)
      if (fail) throw { status: 403 }
      return [deptGroup]
    },
  })
  const { vm } = await mountTab(t, api)
  assert.equal(vm.loadError, 'resolved:403')

  const nodes = renderFrom(TAB_RENDER, vm)
  const alert = nodes.find((node) => node.type === 't-alert' && node.props?.message === 'resolved:403')
  assert.ok(alert, '错误态必须展示映射后的提示')
  const retry = nodes.filter((node) => node.type === 't-button')
    .find((node) => texts(node).includes('userManagement.permissionGroups.retry'))
  assert.ok(retry, '错误态必须提供重试入口')

  fail = false
  retry!.props!.onClick()
  await flush(); await flush()
  assert.equal(vm.loadError, '')
  assert.deepEqual([...vm.groups].map((group: any) => group.id), ['g-dept'])
  assert.ok(calls.list.length >= 2, '重试必须重新拉取列表')
})

test('新建/改名/删除编排：打开弹窗、成功刷新列表、全员组无删除入口（AC-9）', async (t) => {
  const { api, calls } = makeApi()
  const { vm, msg } = await mountTab(t, api)
  const nodesBefore = renderFrom(TAB_RENDER, vm)

  vm.openCreate()
  assert.equal(vm.formVisible, true)
  assert.equal(vm.formMode, 'create')
  let form = find(nodesBefore, 'PermissionGroupFormDialog')!
  // 表单弹窗的 completed 事件接到列表刷新。
  const listCallsBefore = calls.list.length
  await form.props!.onCompleted()
  await flush()
  assert.ok(calls.list.length > listCallsBefore, '新建成功后必须重新拉取列表')

  // 列表行「编辑」事件接到选中组，选中后挂载编辑器。
  const listNode = find(nodesBefore, 'PermissionGroupList')!
  listNode.props!.onSelect(deptGroup)
  await flush()
  const nodesSelected = renderFrom(TAB_RENDER, vm)
  const editor = find(nodesSelected, 'PermissionGroupEditor')!
  assert.equal(editor.props!.group.id, 'g-dept')
  // 编辑器保存（成员/绑定）后通知 Tab 重新拉取列表。
  const listCallsBeforeSaved = calls.list.length
  await editor.props!.onSaved()
  await flush()
  assert.ok(calls.list.length > listCallsBeforeSaved, '成员/绑定保存后必须重新拉取列表')

  // 列表行「改名」事件接到改名弹窗。
  find(nodesSelected, 'PermissionGroupList')!.props!.onRename(allGroup)
  form = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupFormDialog')!
  assert.equal(form.props!.mode, 'rename')
  assert.equal(form.props!.group.id, 'g-all')

  // 列表行「删除」确认后调用 DELETE 并刷新列表。
  const listBeforeDelete = calls.list.length
  await find(nodesSelected, 'PermissionGroupList')!.props!.onDelete(deptGroup)
  assert.deepEqual(calls.remove, [[7, 'g-dept']])
  assert.ok(calls.list.length > listBeforeDelete, '删除后必须刷新列表')
  assert.ok(msg.success.includes('userManagement.permissionGroups.toasts.deleted'))
})

test('建组：部门组缺 department_key 不允许提交；已存在全员组时全员选项禁用（AC-9）', async (t) => {
  const { api, calls } = makeApi()
  const f = fixture(t)
  const completed: number[] = []
  const closed: number[] = []
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': {
      MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
    },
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
    'tdesign-vue-next': {
      MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
    },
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

test('改名提交 PATCH 载荷（AC-9）', async (t) => {
  const { api, calls } = makeApi()
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': {
      MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
    },
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'rename', tenantId: 7, group: allGroup, allMembersExists: true,
  })

  vm.$.props.visible = true
  await flush()
  assert.equal(vm.form.name, '全员')
  vm.form.name = ' 全员组 '
  vm.formRef = { validate: async () => true }
  await vm.submit()
  assert.deepEqual(calls.rename, [[7, 'g-all', '全员组']])
})

test('部门组成员编辑显示同步覆盖警告；全员组隐藏成员编辑入口（AC-9 / F12）', (t) => {
  const f = fixture(t)
  const agentOptions = [{ id: 'a1', label: 'Agent 1' }]
  const kbOptions = [{ id: 'kb1', label: 'KB 1' }]
  const baseDeps = {
    'vue-i18n': i18n(),
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {}, warning() {}, info() {} } },
    '@/api/system/permissionGroups': {},
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }

  const dept = f.component(EDITOR, baseDeps, {
    group: deptGroup, tenantId: 7, agentOptions, knowledgeBaseOptions: kbOptions,
  }).vm as any
  const deptNodes = renderFrom(EDITOR_RENDER, dept)
  assert.ok(deptNodes.some((node) => node.type === 't-alert' && node.props?.theme === 'warning'
    && node.props?.message === 'userManagement.permissionGroups.warnings.departmentMembers'),
  '部门组必须提示以云之家同步为准、手工增删会被覆盖、个别人用个人例外')
  assert.ok(deptNodes.some((node) => node.type === 't-button'
    && texts(node).includes('userManagement.permissionGroups.members.manage')))

  const all = f.component(EDITOR, baseDeps, {
    group: allGroup, tenantId: 7, agentOptions, knowledgeBaseOptions: kbOptions,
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

test('agent/KB 绑定保存 PUT 全量数组；全员组同样可编辑绑定（AC-9 / F12）', async (t) => {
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
      'tdesign-vue-next': { MessagePlugin: { success() {}, error() {}, warning() {}, info() {} } },
      '@/api/system/permissionGroups': api,
      './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
    }, {
      group, tenantId: 7, agentOptions, knowledgeBaseOptions: kbOptions,
      onSaved: () => saved.push(1),
    })

    const nodes = renderFrom(EDITOR_RENDER, vm)
    const selects = findAll(nodes, 'ResourceMultiSelect')
    assert.equal(selects.length, 2)
    // 勾选新 agent（保留原有 a1）→ 全量数组。
    selects[0]!.props!['onUpdate:modelValue'](['a1', 'a2'])
    await flush()
    assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'])

    const save = nodes.filter((node) => node.type === 't-button')
      .find((node) => texts(node).includes('userManagement.permissionGroups.bindings.save'))!
    save.props!.onClick()
    await flush(); await flush()
    assert.deepEqual(plain(calls.agents), [[7, group.id, ['a1', 'a2']]], `${group.id} 保存 agent 全量`)
    assert.deepEqual(plain(calls.kbs), [[7, group.id, group.knowledge_base_ids]], `${group.id} 保存 KB 全量`)
  }
  assert.ok(saved.length >= 2)
})

test('部门组成员保存调用成员覆盖接口；失败映射为提示（AC-9）', async (t) => {
  const f = fixture(t)
  const memberCalls: any[] = []
  const errors: string[] = []
  const api = {
    replacePermissionGroupMembers: async (...args: any[]) => { memberCalls.push(args); return {} },
    replacePermissionGroupAgents: async () => { throw { status: 403 } },
    replacePermissionGroupKnowledgeBases: async () => ({}),
  }
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': {
      MessagePlugin: {
        success() {}, warning() {}, info() {},
        error: (message: string) => errors.push(message),
      },
    },
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: (error: any) => `resolved:${error.status}` },
  }, {
    group: deptGroup, tenantId: 7, agentOptions: [], knowledgeBaseOptions: [],
  })

  await vm.saveMembers(['u1', 'u3'])
  assert.deepEqual(memberCalls, [[7, 'g-dept', ['u1', 'u3']]])

  await vm.saveBindings()
  assert.ok(errors.includes('resolved:403'), '绑定失败必须映射为中文提示')
})

/**
 * P3 CP3 修复轮 2（外部全量审查）红阶段：M1 / L3 / L4 / L5 / L6 / L9。
 *
 * 验收口径见 docs/devflow/single-tenant/06-review-fixes.md「R2 外部全量审查」：
 * - M1：保存绑定中切组，两个 PUT 都必须用 A 的 group id 与 A 的勾选快照。
 * - L3：成员保存成功后、列表重拉未完成时重开弹窗，初值为刚保存的新成员。
 * - L4：父层传入同 id、新数组的 group，未保存勾选不得被清空。
 * - L5：列表加载失败只显示错误，不同时显示「暂无权限组」空态。
 * - L6：成员弹窗分页关闭每页条数选择器。
 * - L9：注释日期/描述修正（静态断言）。
 *
 * 当前预期：M1/L3/L4/L5/L6 行为红，L9 静态红。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, MEMBERS, MEMBERS_RENDER, TAB, TAB_RENDER,
  deptGroup, find, i18n, makeApi, mountTab, plain, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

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
  id: 'g-b', name: '交付部', department_key: 'dept-b', is_all_members: false,
  member_count: 0, member_ids: [], agent_ids: ['b1'], knowledge_base_ids: ['kb-b'],
}

function editorDeps(api: any) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }
}

// ---------------------------------------------------------------------------
// M1：保存绑定中切组
// ---------------------------------------------------------------------------

test('M1 保存绑定中切组：两个 PUT 都用 A 的 group id 与 A 的勾选快照', async (t) => {
  const agents = deferred<any>()
  const agentCalls: any[] = []
  const kbCalls: any[] = []
  const api = {
    replacePermissionGroupAgents: (...args: any[]) => {
      agentCalls.push(args)
      return agents.promise
    },
    replacePermissionGroupKnowledgeBases: (...args: any[]) => {
      kbCalls.push(args)
      return Promise.resolve({})
    },
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup,
    tenantId: 7,
    visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb-b', label: 'KB-B' }],
  })

  // A 的未保存勾选：agent 留 a1、KB 只留 kb1。C-L2 起只提交改动类别，
  // 这里两类都改，确保 M1 仍能观察两个 PUT 的快照。
  vm.localAgentIds = ['a1']
  vm.localKnowledgeBaseIds = ['kb1']
  await flush()

  // 新弹窗把保存按钮改为 t-dialog 的 confirm-btn 属性，确认入口是 onConfirm。
  const dialog = find(renderFrom(EDITOR_RENDER, vm), 't-dialog')
  assert.ok(dialog, '编辑器根节点必须是 t-dialog 弹窗')
  const confirmBtn = (dialog!.props!.confirmBtn ?? dialog!.props!['confirm-btn']) as any
  assert.equal(confirmBtn?.content, 'userManagement.permissionGroups.bindings.save',
    '保存按钮文案走 t-dialog confirm-btn')
  dialog!.props!.onConfirm()
  await flush()
  assert.equal(vm.saving, true, '第一个 PUT 挂起时 saving=true')

  // 保存中切到 B（不同 id、不同 KB 勾选）。
  vm.$.props.group = groupB
  await flush()

  agents.resolve({})
  await flush(); await flush()

  assert.deepEqual(plain(agentCalls), [[7, 'g-dept', ['a1']]],
    '第一个 PUT 用 A 的 group id 与 A 的 agent 快照')
  assert.deepEqual(plain(kbCalls), [[7, 'g-dept', ['kb1']]],
    '第二个 PUT 必须用 A 的 group id 与 A 的 KB 快照，而不是切换后的 B（M1）')
})

// ---------------------------------------------------------------------------
// L3：成员保存后、列表重拉前重开弹窗
// ---------------------------------------------------------------------------

test('L3 成员保存成功后、列表重拉前重开弹窗：初值为刚保存的新成员', async (t) => {
  const saved = deferred<any>()
  const api = {
    replacePermissionGroupMembers: (...args: any[]) => {
      void args
      return saved.promise
    },
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps(api), {
    group: deptGroup, tenantId: 7, visible: true, agentOptions: [], knowledgeBaseOptions: [],
  })
  const dialogProps = () => find(renderFrom(EDITOR_RENDER, vm), 'MemberSelectDialog')!.props!
  // 模板用 kebab 属性 `:member-ids`，编译后 vnode props 键为 `member-ids`。
  const dialogMemberIds = () => dialogProps().memberIds ?? dialogProps()['member-ids']

  vm.memberDialogVisible = true
  await flush()
  assert.deepEqual(plain(dialogMemberIds()), ['u1', 'u2'], '初始为当前组成员')

  dialogProps().onConfirm(['u1', 'u3'])
  await flush()
  assert.equal(dialogProps().visible, true, '保存期间弹窗保持打开')
  saved.resolve({ ...deptGroup, member_ids: ['u1', 'u3'] })
  await flush(); await flush()
  assert.equal(dialogProps().visible, false, '保存成功由父层关闭弹窗')

  // 父层列表尚未重拉：props.group 仍是旧成员。此时重开必须显示刚保存的新成员。
  vm.memberDialogVisible = true
  await flush()
  assert.deepEqual(plain(dialogMemberIds()), ['u1', 'u3'],
    '重开初值必须是刚保存的新成员，而不是 props.group 的旧成员（L3）')
})

// ---------------------------------------------------------------------------
// L4：同 id、新数组的 group 不得清空未保存勾选
// ---------------------------------------------------------------------------

test('L4 列表重拉传入同 id 新数组 group：未保存勾选保留', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, editorDeps({}), {
    group: deptGroup, tenantId: 7, visible: true, agentOptions: [], knowledgeBaseOptions: [],
  })

  vm.localAgentIds = ['a1', 'a2', 'new-agent']
  vm.localKnowledgeBaseIds = ['kb1']
  await flush()

  // 父层重拉：同 id、新数组、后端旧数据。
  vm.$.props.group = { ...deptGroup, agent_ids: ['a1'], knowledge_base_ids: ['kb2', 'kb3'] }
  await flush()

  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2', 'new-agent'],
    '未保存的 agent 勾选必须保留（L4）')
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb1'],
    '未保存的 KB 勾选必须保留（L4）')
})

// ---------------------------------------------------------------------------
// L5：加载失败不同时显示空态
// ---------------------------------------------------------------------------

test('L5 列表加载失败只显示错误，不显示「暂无权限组」空态', async (t) => {
  const { api } = makeApi({
    listPermissionGroups: async () => { throw { status: 500 } },
  })
  const { vm } = await mountTab(t, api)
  assert.notEqual(vm.loadError, '', '加载失败必须设置错误')

  const nodes = renderFrom(TAB_RENDER, vm)
  assert.ok(nodes.some((node) => node.type === 't-alert' && node.props?.message === vm.loadError),
    '必须显示错误提示')
  assert.equal(find(nodes, 'PermissionGroupList'), undefined,
    '加载失败时不得渲染列表：t-table 内置空态会与错误提示同屏（L5）')
  assert.equal(find(nodes, 't-table'), undefined,
    '加载失败时不得渲染表格（L5）')
  assert.equal(find(nodes, 't-empty'), undefined,
    '加载失败时不得同时显示空态（L5）')
})

// ---------------------------------------------------------------------------
// L6：成员弹窗分页关闭每页条数选择器
// ---------------------------------------------------------------------------

test('L6 成员弹窗分页不渲染每页条数选择器', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(MEMBERS, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/user-management': {
      listUsers: async () => ({
        success: true,
        data: {
          items: [{ user_id: 'u1', email: 'u1@example.com', username: 'u1' }],
          total: 50,
        },
      }),
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, { visible: false, tenantId: 7, memberIds: [], onConfirm() {}, onClose() {} })

  vm.$.props.visible = true
  await flush(); await flush()

  const pagination = find(renderFrom(MEMBERS_RENDER, vm), 't-pagination')
  assert.ok(pagination, '总数超过一页时必须渲染分页')
  assert.equal(pagination!.props!.showPageSize, false,
    '每页条数写死为 20，必须关闭条数选择器（L6）')
})

// ---------------------------------------------------------------------------
// L9：静态注释修正
// ---------------------------------------------------------------------------

test('L9 静态：部门组注释日期为 12-08，Tab 注释不再写「页码/筛选」', () => {
  const goSource = readFileSync(
    new URL('../../../../../internal/application/service/yunzhijia_department_groups.go', import.meta.url),
    'utf8',
  )
  assert.ok(goSource.includes('2026-12-08'), '部门组定稿日期应为 2026-12-08（L9）')
  assert.equal(goSource.includes('2026-12-03'), false, '不得保留旧日期 2026-12-03（L9）')

  const tabSource = readFileSync(TAB, 'utf8')
  assert.equal(tabSource.includes('页码/筛选'), false,
    '权限组列表 load 无页码/筛选，注释不得再写「页码/筛选」（L9）')
})

/**
 * T12 / AC-9：权限组 Tab 门控、列表状态与 CRUD 编排。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { flush } from '../../../test-utils/vueFixture.ts'
import {
  TAB_RENDER, allGroup, deptGroup, find, makeApi, mountTab, plain, renderFrom,
  renderUserManagement, texts,
} from './permissionGroupsTestKit.ts'

test('权限组 Tab 与面板仅系统管理员渲染（AC-9 / C4）', () => {
  const isGrantsTab = (node: any) => node.type === 't-tab-panel'
    && node.props?.value === 'permission-groups'
  const isGrantsPanel = (node: any) => node.type === 'PermissionGroupsTab'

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
  find(nodesBefore, 'PermissionGroupList')!.props!.onSelect(deptGroup)
  await flush()
  const nodesSelected = renderFrom(TAB_RENDER, vm)
  const editor = find(nodesSelected, 'PermissionGroupEditor')!
  assert.equal(editor.props!.group.id, 'g-dept')
  // 编辑器保存（成员/绑定）后通知 Tab 重新拉取列表。
  const listCallsBeforeSaved = calls.list.length
  await editor.props!.onSaved({ ok: true, close: true, remainingDirty: false, group_id: 'g-dept' })
  await flush()
  assert.ok(calls.list.length > listCallsBeforeSaved, '成员/绑定保存后必须重新拉取列表')

  // 列表行「改名」事件接到改名弹窗（部门组可用）。
  find(nodesSelected, 'PermissionGroupList')!.props!.onRename(deptGroup)
  form = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupFormDialog')!
  assert.equal(form.props!.mode, 'rename')
  assert.equal(form.props!.group.id, 'g-dept')

  // A1：全员组没有改名入口，openRename 对全员组不打开弹窗。
  vm.closeForm()
  assert.equal(vm.formVisible, false)
  find(nodesSelected, 'PermissionGroupList')!.props!.onRename(allGroup)
  assert.equal(vm.formVisible, false, '全员组不得打开改名弹窗（D54）')
  assert.equal(vm.formTarget, null)

  // 列表行「删除」确认后调用 DELETE 并刷新列表。
  const listBeforeDelete = calls.list.length
  await find(nodesSelected, 'PermissionGroupList')!.props!.onDelete(deptGroup)
  assert.deepEqual(calls.remove, [[7, 'g-dept']])
  assert.ok(calls.list.length > listBeforeDelete, '删除后必须刷新列表')
  assert.ok(msg.success.includes('userManagement.permissionGroups.toasts.deleted'))
})

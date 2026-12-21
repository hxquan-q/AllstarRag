/**
 * admin-ui-fixes CP3 修复轮红阶段（fix_round=1）：F6 / F7 / F8。
 * 只写测试、不改生产实现；当前按缺陷现状预期红，待 ② 修复后转绿。
 *
 * 契约口径（06-review-fixes.md）：
 *   - F6：绑定保存成功关闭后、GET 列表返回前重开同组，编辑器拿到的
 *         agent_ids/kb_ids 必须是刚保存的快照（Tab 缓存合并），不得回到旧值。
 *   - F7：close=false（保存成功但有在途新增勾选）时 load() 失败，
 *         刷新错误与重试入口必须呈现在打开的弹窗内（不只在弹窗背后的 Tab）。
 *   - F8：成员保存成功后取消关闭、GET 返回前重开同组，缓存 member_ids/member_count
 *         已合并刚保存成员，MemberSelectDialog 初值为刚保存的 member_ids。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, MEMBERS, RESOURCE, TAB,
  deptGroup, find, i18n, makeApi, mountTab, plain, renderFrom, TAB_RENDER,
} from './permissionGroupsTestKit.ts'
import { defineComponent, h } from 'vue'
import {
  findByTag, mountRendered, settle, textOf, type T46Node,
} from '../t46SfcMount.ts'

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

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

/**
 * 用真实 PermissionGroupEditor 执行一次保存并返回它发出的 saved payload。
 * 测试不猜 payload 字段名：Tab 侧的合并由实现决定用同一 payload / 机制，
 * 本 helper 只保证喂给 Tab 的是真实编辑器产出的事件载荷。
 */
async function savedPayloadFromRealEditor(
  t: Parameters<typeof fixture>[0],
  options: {
    group?: typeof deptGroup
    prepare: (vm: any) => void
    save: (vm: any) => Promise<unknown>
  },
): Promise<any> {
  const saved: any[] = []
  const noop = async () => ({})
  const api = {
    replacePermissionGroupAgents: noop,
    replacePermissionGroupKnowledgeBases: noop,
    replacePermissionGroupMembers: noop,
  }
  t.mock.timers.reset()
  const f = fixture(t)
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: options.group ?? deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a3', label: 'A3' }, { id: 'kb-new', label: 'KB New' }],
    knowledgeBaseOptions: [{ id: 'kb-new', label: 'KB New' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  await flush()
  options.prepare(vm as any)
  await flush()
  await options.save(vm as any)
  await flush(); await flush()
  assert.equal(saved.length, 1, '真实编辑器保存成功必须 emit 一次 saved')
  return saved[0]
}

/** 记录 Tab 侧给新建编辑器的 props.group 快照（重开后可见是否合并）。 */
function editorGroupNode(vm: any) {
  const editor = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupEditor')
  assert.ok(editor, 'Tab 必须渲染绑定编辑器弹窗')
  return editor!.props!.group as typeof deptGroup
}

// ---------------------------------------------------------------------------
// F6：关闭后 GET 返回前重开同组看到已保存快照
// ---------------------------------------------------------------------------

test('F6 绑定保存成功关闭后、列表 GET 返回前重开同组：编辑器拿到已保存的 agent_ids/kb_ids 快照', async (t) => {
  const payload = await savedPayloadFromRealEditor(t, {
    prepare: (vm) => {
      vm.localAgentIds = ['a1', 'a2', 'a3']
      vm.localKnowledgeBaseIds = ['kb1', 'kb-new']
    },
    save: (vm) => vm.saveBindings(),
  })

  const pendingList = deferred<any[]>()
  let listCalls = 0
  const api = {
    listPermissionGroups: async () => {
      listCalls += 1
      if (listCalls === 1) return [{ ...deptGroup }]
      return pendingList.promise
    },
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  t.mock.timers.reset()
  t.mock.timers.reset()
  const tab = await mountTab(t, api)
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  const editor = find(renderFrom(TAB_RENDER, tab.vm), 'PermissionGroupEditor')!
  void editor.props!.onSaved(payload)
  await flush(); await flush()

  assert.equal(tab.vm.editorVisible, false, '保存成功 close=true 后先关闭弹窗')
  // 列表 GET 仍挂起：此时重开同组不得用旧列表缓存的 agent/kb 初始化。
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  const reopened = editorGroupNode(tab.vm)
  assert.equal(listCalls, 2, '刷新列表请求已发出且仍挂起')
  assert.deepEqual(plain(reopened.agent_ids), ['a1', 'a2', 'a3'],
    'GET 返回前重开同组：agent_ids 必须是刚保存的勾选快照')
  assert.deepEqual(plain(reopened.knowledge_base_ids), ['kb1', 'kb-new'],
    'GET 返回前重开同组：knowledge_base_ids 必须是刚保存的勾选快照')

  pendingList.resolve([])
  await flush()
})

// ---------------------------------------------------------------------------
// F7：close=false 刷新失败时弹窗内可见错误与重试
// ---------------------------------------------------------------------------

function stub(name: string) {
  return defineComponent({
    name: `stub-${name}`,
    inheritAttrs: false,
    setup(_, { attrs, slots }) {
      return () => {
        const children: any[] = []
        const message = attrs.message ?? attrs.description
        if (typeof message === 'string' && message.length > 0) children.push(message)
        if (slots.operation) children.push(slots.operation())
        if (slots.default) children.push(slots.default())
        return h(`stub-${name}`, { ...attrs }, children)
      }
    },
  })
}

const TDESIGN_STUBS = Object.fromEntries([
  't-dialog', 't-button', 't-alert', 't-input', 't-divider', 't-empty', 't-loading',
  't-tag', 't-popconfirm', 't-select', 't-table', 't-pagination', 't-form',
  't-form-item', 't-radio-group', 't-radio', 't-checkbox-group', 't-checkbox',
  't-tooltip', 't-icon', 't-switch',
].map((name) => [name, stub(name)]))

const EMPTY_CHILD = defineComponent({ name: 'empty-child', render: () => null })

function mountTabRendered(t: Parameters<typeof mountRendered>[0], api: any, errors: (e: unknown) => string) {
  return mountRendered(t, {
    component: TAB,
    componentFiles: {
      './ResourceMultiSelect.vue': RESOURCE,
      './MemberSelectDialog.vue': MEMBERS,
      './PermissionGroupEditor.vue': EDITOR,
    },
    components: TDESIGN_STUBS,
    props: { tenantId: 7 },
    dependencies: {
      'vue-i18n': i18n(),
      'tdesign-vue-next': simpleMessage(),
      '@/api/system/permissionGroups': api,
      '@/api/agent': { listAgents: async () => ({ data: [] }) },
      '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [] }) },
      '@/api/user-management': { listUsers: async () => ({ data: { items: [], total: 0 } }) },
      './PermissionGroupList.vue': EMPTY_CHILD,
      './PermissionGroupFormDialog.vue': EMPTY_CHILD,
      './UserGrantEditor.vue': EMPTY_CHILD,
      './permissionGroupErrors': { resolvePermissionGroupError: errors },
    },
  })
}

/** 某个弹窗（stub-t-dialog）子树文本。 */
function dialogTexts(root: T46Node): string[] {
  return findByTag(root, 'stub-t-dialog').map((node) => textOf(node))
}

test('F7 close=false 时刷新列表失败：弹窗内必须出现刷新错误与重试入口，点击重试可恢复', async (t) => {
  let fail = false
  let listCalls = 0
  const api = {
    listPermissionGroups: async () => {
      listCalls += 1
      if (fail) throw { status: 500 }
      return [{ ...deptGroup }]
    },
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { root, vm } = mountTabRendered(t, api, (error: any) => `resolved:${error?.status ?? 'unknown'}`)
  await settle()
  vm.selectGroup({ ...deptGroup })
  await settle(3)

  fail = true
  await vm.onEditorSaved({ ok: true, close: false, remainingDirty: true, group_id: 'g-dept' })
  await settle(3)
  assert.equal(vm.editorVisible, true, 'close=false 必须保持弹窗打开')
  assert.equal(vm.loadError, 'resolved:500', '刷新列表失败记录 loadError')

  const texts = dialogTexts(root)
  assert.ok(texts.length > 0, '必须渲染至少一个弹窗')
  const inside = texts.join(' | ')
  assert.ok(inside.includes('resolved:500'),
    'F7：close=false 刷新失败时，错误提示必须出现在打开的弹窗内（弹窗背后不可见）')
  assert.ok(inside.includes('userManagement.permissionGroups.retry'),
    'F7：弹窗内必须提供重试入口')

  const retry = findByTag(root, 'stub-t-dialog')
    .flatMap((dialog) => findByTag(dialog, 'stub-t-button'))
    .find((node) => textOf(node).includes('userManagement.permissionGroups.retry'))
  assert.ok(retry, '必须能找到弹窗内的重试按钮')
  fail = false
  const beforeRetry = listCalls
  const handler = retry!.props.onClick as (() => unknown) | undefined
  assert.equal(typeof handler, 'function', '弹窗内重试按钮必须绑定点击处理器')
  await handler!()
  await settle(3)
  assert.ok(listCalls > beforeRetry, '点击弹窗内重试必须重新拉取列表')
  assert.equal(vm.loadError, '', '重试成功后清除刷新错误')
})

// ---------------------------------------------------------------------------
// F8：成员保存成功取消关闭后、GET 返回前重开同组看到新 member_ids
// ---------------------------------------------------------------------------

test('F8 成员保存成功后取消关闭、列表返回前重开同组：缓存 merge 新 member_ids/member_count，成员弹窗初值正确', async (t) => {
  const payload = await savedPayloadFromRealEditor(t, {
    prepare: () => {},
    save: (vm) => vm.saveMembers(['u1', 'u3']),
  })

  const pendingList = deferred<any[]>()
  let listCalls = 0
  const api = {
    listPermissionGroups: async () => {
      listCalls += 1
      if (listCalls === 1) return [{ ...deptGroup }]
      return pendingList.promise
    },
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  t.mock.timers.reset()
  const tab = await mountTab(t, api)
  tab.vm.selectGroup({ ...deptGroup })
  await flush()
  const editor = find(renderFrom(TAB_RENDER, tab.vm), 'PermissionGroupEditor')!
  void editor.props!.onSaved(payload)
  await flush(); await flush()
  assert.equal(listCalls, 2, '成员保存后刷新列表请求已发出且挂起')

  // 用户在刷新返回前点取消关闭弹窗（编辑器实例卸载）。
  tab.vm.closeEditor()
  await flush()
  tab.vm.selectGroup({ ...deptGroup })
  await flush()

  const reopened = editorGroupNode(tab.vm)
  assert.deepEqual(plain(reopened.member_ids), ['u1', 'u3'],
    'F8：成员保存成功后 Tab 缓存必须合并新 member_ids（不依赖编辑器实例存活/等 GET 返回）')
  assert.equal(reopened.member_count, 2,
    'F8：member_count 必须与已保存成员数一致')

  // 重开后编辑器的成员弹窗初值（member_ids prop → MemberSelectDialog）必须是刚保存的新成员。
  const reopenedGroup = editorGroupNode(tab.vm)
  assert.deepEqual(plain(reopenedGroup.member_ids), ['u1', 'u3'],
    'F8：重开后成员弹窗初值必须来自合并后的新 member_ids')
  assert.equal(reopenedGroup.member_count, 2, 'F8：重开后 member_count 同步为 2')

  pendingList.resolve([])
  await flush()
})


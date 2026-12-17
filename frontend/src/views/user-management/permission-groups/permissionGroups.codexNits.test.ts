/**
 * P3 C3-FIX 复审 nit 红阶段：Codex 复审提出的两条前端并发问题。
 *
 * 本轮只写测试、不改生产实现。
 *
 *   - N1（PermissionGroupEditor）：保存组 A 的 PUT 返回后，若无条件清掉
 *     kbDirty，会误清保存期间已切到的组 B 的未保存改动；随后父层重拉
 *     （emit('saved')）会用服务端值覆盖 B 的草稿。PUT 返回后必须按组 id
 *     守卫，只有仍是发起保存的组才清脏标记。
 *   - N2（PermissionGroupFormDialog）：回车（t-form onSubmit）与点击确认
 *     （t-dialog confirm）都会进入 submit()；submitting 在校验完成后才置真，
 *     同一 tick 内两次提交会重复创建/改名。必须在校验前就挡住并发提交。
 */

import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, FORM, FORM_RENDER,
  deptGroup, find, i18n, plain, renderFrom,
} from './permissionGroupsTestKit.ts'

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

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
// N1：A 的保存返回不得清掉保存期间切到的 B 的脏标记
// ---------------------------------------------------------------------------

const groupA = {
  id: 'g-nit-a', name: 'A 组', department_key: 'dept-a', is_all_members: false,
  member_count: 1, member_ids: ['u1'], agent_ids: [], knowledge_base_ids: ['kb1'],
}
const groupB = {
  id: 'g-nit-b', name: 'B 组', department_key: 'dept-b', is_all_members: false,
  member_count: 1, member_ids: ['u2'], agent_ids: [], knowledge_base_ids: ['b1'],
}

test('N1 A 保存返回不得清掉保存期间切到 B 的未保存 KB 草稿', async (t) => {
  const put = deferred<any>()
  const calls = { kbs: [] as any[] }
  const api = {
    replacePermissionGroupAgents: async () => ({}),
    replacePermissionGroupKnowledgeBases: async (...args: any[]) => {
      calls.kbs.push(args)
      return put.promise
    },
    replacePermissionGroupMembers: async () => ({}),
  }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: groupA, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'b1', label: 'B1' }, { id: 'b2', label: 'B2' }],
  })

  // 用户改动 A 的 KB，保存 A；PUT 挂起。
  vm.localKnowledgeBaseIds = ['kb1', 'kb-a2']
  await flush()
  const savingA = vm.saveBindings()
  await flush()
  assert.deepEqual(plain(calls.kbs), [[7, 'g-nit-a', ['kb1', 'kb-a2']]], 'A 已发出 PUT')

  // A 的 PUT 未返回时，父层切到组 B，用户把 B 的 KB 改为 [b1, b2]。
  vm.$.props.group = { ...groupB }
  await flush()
  assert.deepEqual([...vm.localKnowledgeBaseIds], ['b1'], '切组后本地跟随 B 的服务端值')
  vm.localKnowledgeBaseIds = ['b1', 'b2']
  await flush()

  // A 的 PUT 这时才返回。
  put.resolve({})
  await savingA
  await flush()

  // 父层重拉 B（emit('saved') 的等价模拟），服务端 KB 仍是 [b1]。
  vm.$.props.group = { ...groupB, knowledge_base_ids: ['b1'] }
  await flush()

  assert.deepEqual([...vm.localKnowledgeBaseIds], ['b1', 'b2'],
    'N1：A 的保存返回后，B 的未保存 KB 草稿不得被服务端值覆盖')
  assert.equal(vm.kbDirty, true, 'N1：B 的 KB 脏标记必须保留，仍可再次保存')

  // 可再保存：再次保存落 B 的组 id 与草稿值。
  await vm.saveBindings()
  assert.deepEqual(plain(calls.kbs.at(-1)), [7, 'g-nit-b', ['b1', 'b2']],
    'N1：B 的草稿仍可保存')
})

// ---------------------------------------------------------------------------
// N2：回车与点击确认同时触发时只允许一次提交
// ---------------------------------------------------------------------------

test('N2 同一 tick 内回车与确认同时提交只创建一次', async (t) => {
  const validateGate = deferred<boolean>()
  const calls = { create: [] as any[], rename: [] as any[] }
  const api = {
    createPermissionGroup: async (...args: any[]) => { calls.create.push(args); return deptGroup },
    renamePermissionGroup: async (...args: any[]) => { calls.rename.push(args); return deptGroup },
  }
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'create', tenantId: 7, group: null, allMembersExists: false,
  })

  vm.$.props.visible = true
  await flush()
  vm.form.name = '研发部'
  vm.form.departmentKey = 'dept-nit'
  // 校验挂起，模拟真实表单的异步校验窗口。
  vm.formRef = { validate: () => validateGate.promise }

  const nodes = renderFrom(FORM_RENDER, vm)
  const form = find(nodes, 't-form')!
  const dialog = find(nodes, 't-dialog')!
  assert.ok(form.props?.onSubmit, 't-form 必须有 submit 处理器')
  assert.ok(dialog.props?.onConfirm, 't-dialog 必须有 confirm 处理器')

  // 同一 tick：回车提交 + 点击确认。
  form.props!.onSubmit({ validateResult: true, firstError: null, e: {} })
  dialog.props!.onConfirm()
  await flush()

  validateGate.resolve(true)
  await flush(); await flush(); await flush()

  assert.equal(calls.create.length, 1,
    'N2：并发回车+确认只能调用一次创建接口')
  assert.equal(calls.rename.length, 0)
})

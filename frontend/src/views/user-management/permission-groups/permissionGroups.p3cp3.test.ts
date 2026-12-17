/**
 * P3 CP3 修复红阶段 A4/A5/A6/A7（测试契约先行）。
 *
 * - A4：资源选择框搜索实际筛选（清空恢复、无匹配空提示）。
 * - A5：权限组列表 / 成员弹窗的迟到响应丢弃。
 * - A6：成员弹窗异步保存契约（父层传 submitting；弹窗 confirm 不自行关闭）。
 * - A7：formRef 桩提供 validate；校验 false 不提交；生产不得用 validate?.()。
 *
 * 当前预期：A4/A5/A6 红（业务行为未修），A7 静态红（可选链仍在）、
 * A7 校验守卫绿（现有实现走 validate 时桩有方法即生效）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, FORM, MEMBERS, MEMBERS_RENDER, RESOURCE, RESOURCE_RENDER,
  allGroup, deptGroup, findAll, find, i18n, makeApi, mountTab, plain, renderFrom, texts,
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

// ---------------------------------------------------------------------------
// A4：资源选择框搜索实际筛选
// ---------------------------------------------------------------------------

test('A4 资源选择框：输入关键词只显示匹配项，清空恢复全部，无匹配显示空提示', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(RESOURCE, {}, {
    modelValue: [],
    options: [
      { id: 'a1', label: 'Agent 1' },
      { id: 'kb1', label: 'KB 1' },
    ],
    searchPlaceholder: 'ph',
    emptyText: 'EMPTY',
  })
  const optionIds = () => findAll(renderFrom(RESOURCE_RENDER, vm), 't-checkbox')
    .map((node) => node.props!.value)

  assert.deepEqual(optionIds(), ['a1', 'kb1'], '未搜索时显示全部选项')

  vm.keyword = 'agent'
  await flush()
  assert.deepEqual(optionIds(), ['a1'], '输入关键词后只显示匹配项')

  vm.keyword = 'zzz'
  await flush()
  assert.deepEqual(optionIds(), [], '无匹配时不得渲染任何选项')
  assert.ok(texts(renderFrom(RESOURCE_RENDER, vm)).includes('EMPTY'), '无匹配显示空提示')

  vm.keyword = ''
  await flush()
  assert.deepEqual(optionIds(), ['a1', 'kb1'], '清空关键词恢复全部')
})

// ---------------------------------------------------------------------------
// A5：迟到响应丢弃
// ---------------------------------------------------------------------------

test('A5 权限组列表：先发后到的旧响应不得覆盖新列表', async (t) => {
  const pending: Array<Deferred<any>> = []
  const api = {
    listPermissionGroups: () => {
      const d = deferred<any>()
      pending.push(d)
      return d.promise
    },
  }
  const { vm } = await mountTab(t, api)
  assert.equal(pending.length, 1, '挂载触发第一次 load')

  const second = vm.load()
  await flush()
  assert.equal(pending.length, 2, '再次 load 发出第二次请求')

  pending[1]!.resolve([deptGroup])
  await flush()
  assert.deepEqual([...vm.groups].map((group: any) => group.id), ['g-dept'])

  // 旧请求（第一次）迟到：必须被丢弃，不能覆盖新列表。
  pending[0]!.resolve([allGroup])
  await second
  await flush()
  assert.deepEqual([...vm.groups].map((group: any) => group.id), ['g-dept'],
    '旧响应不得覆盖新数据（A5）')
})

test('A5 成员弹窗：切页/搜索后旧响应不得覆盖新列表', async (t) => {
  const pending: Array<Deferred<any>> = []
  const f = fixture(t)
  const { vm } = f.component(MEMBERS, {
    'vue-i18n': i18n(),
    '@/api/user-management': {
      listUsers: () => {
        const d = deferred<any>()
        pending.push(d)
        return d.promise
      },
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, { visible: false, tenantId: 7, memberIds: [], onConfirm() {}, onClose() {} })

  vm.$.props.visible = true
  await flush()
  assert.equal(pending.length, 1, '打开弹窗触发第一次 load')

  vm.keyword = 'bob'
  vm.onSearch()
  await flush()
  assert.equal(pending.length, 2, '搜索发出第二次请求')

  pending[1]!.resolve({ success: true, data: { items: [
    { user_id: 'u-bob', email: 'bob@example.com', username: 'bob' },
  ], total: 1 } })
  await flush()
  assert.deepEqual([...vm.users].map((user: any) => user.user_id), ['u-bob'])

  pending[0]!.resolve({ success: true, data: { items: [
    { user_id: 'u-old', email: 'old@example.com', username: 'old' },
  ], total: 1 } })
  await flush()
  assert.deepEqual([...vm.users].map((user: any) => user.user_id), ['u-bob'],
    '旧响应不得覆盖新搜索结果（A5）')
})

// ---------------------------------------------------------------------------
// A6：成员弹窗异步保存契约
// ---------------------------------------------------------------------------

function memberDialogDeps(listUsers: () => Promise<any>) {
  return {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/user-management': { listUsers },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }
}

test('A6 弹窗：父层 submitting 期间不可提交、不可关闭，confirm 不自行关闭', async (t) => {
  const f = fixture(t)
  const confirmed: string[][] = []
  const closed: number[] = []
  const { vm } = f.component(MEMBERS, memberDialogDeps(async () => ({
    success: true,
    data: {
      items: [{ user_id: 'u1', email: 'u1@example.com', username: 'u1' }],
      total: 1,
    },
  })), {
    visible: false, tenantId: 7, memberIds: ['u1'], submitting: false,
    onConfirm: (ids: string[]) => confirmed.push(ids),
    onClose: () => closed.push(1),
  })

  vm.$.props.submitting = true
  vm.$.props.visible = true
  await flush(); await flush()

  const dialog = find(renderFrom(MEMBERS_RENDER, vm), 't-dialog')!
  const confirmBtn = (dialog.props!.confirmBtn ?? dialog.props!['confirm-btn']) as any
  assert.equal(confirmBtn?.loading, true,
    '父层保存中确认按钮必须显示 loading')

  vm.confirm()
  await flush()
  assert.deepEqual(confirmed, [], '保存中不得重复提交')
  assert.deepEqual(closed, [], '保存中不得关闭弹窗')

  vm.onVisibleUpdate(false)
  assert.deepEqual(closed, [], '保存中遮罩/ESC 不得关闭弹窗（A6）')

  // 保存完成后由父层关闭；弹窗自身 confirm 不发出 close。
  vm.$.props.submitting = false
  vm.confirm()
  await flush()
  assert.deepEqual(plain(confirmed), [['u1']], '确认提交完整成员集合')
  assert.deepEqual(closed, [], '弹窗 confirm 不自行关闭，关闭由父层决定（A6）')
})

test('A6 父层：保存期间弹窗保持、成功关闭、失败保留并提示', async (t) => {
  const f = fixture(t)
  const save = deferred<any>()
  const memberCalls: any[] = []
  const errors: string[] = []
  const api = {
    replacePermissionGroupMembers: (...args: any[]) => {
      memberCalls.push(args)
      return save.promise
    },
    replacePermissionGroupAgents: async () => ({}),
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
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved:403' },
  }, { group: deptGroup, tenantId: 7, visible: true, agentOptions: [], knowledgeBaseOptions: [] })

  vm.memberDialogVisible = true
  await flush()
  const dialogProps = () => find(renderFrom(EDITOR_RENDER, vm), 'MemberSelectDialog')!.props!
  assert.equal(dialogProps().visible, true)
  assert.equal(dialogProps().submitting, false, '空闲时 submitting=false')

  // 第一次确认：进入异步保存。
  dialogProps().onConfirm(['u1'])
  await flush()
  assert.deepEqual(memberCalls, [[7, 'g-dept', ['u1']]])
  assert.equal(dialogProps().visible, true, '保存期间弹窗必须保持打开（A6）')
  assert.equal(dialogProps().submitting, true, '保存期间父层必须传 submitting=true')

  // 第二次确认：保存中必须忽略。
  dialogProps().onConfirm(['u1', 'u2'])
  await flush()
  assert.equal(memberCalls.length, 1, '保存中不得重复提交（A6）')

  save.resolve({})
  await flush(); await flush()
  assert.equal(dialogProps().visible, false, '成功后由父层关闭弹窗')
  assert.equal(dialogProps().submitting, false)

  // 失败：保留弹窗并提示。
  const failing = deferred<any>()
  api.replacePermissionGroupMembers = (...args: any[]) => {
    memberCalls.push(args)
    return failing.promise
  }
  vm.memberDialogVisible = true
  await flush()
  dialogProps().onConfirm(['u2'])
  await flush()
  failing.reject({ status: 403 })
  await flush(); await flush()
  assert.equal(dialogProps().visible, true, '失败后必须保留弹窗让用户重试（A6）')
  assert.equal(dialogProps().submitting, false)
  assert.ok(errors.includes('resolved:403'), '失败必须提示错误')
})

// ---------------------------------------------------------------------------
// A7：表单校验契约与静态断言
// ---------------------------------------------------------------------------

test('A7 静态：生产 PermissionGroupFormDialog 不得使用 validate?.() 可选链', () => {
  const source = readFileSync(FORM, 'utf8')
  assert.equal(/validate\s*\?\.\s*\(/.test(source), false,
    'formRef 为空应提前 return，不得用可选链静默跳过校验（A7）')
})

test('A7 守卫：formRef 桩有 validate；校验 false 不提交；formRef 为空不提交', async (t) => {
  const { api, calls } = makeApi()
  const f = fixture(t)
  const completed: number[] = []
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'create', tenantId: 7, group: null, allMembersExists: false,
    onCompleted: () => completed.push(1),
  })

  vm.$.props.visible = true
  await flush()
  vm.form.name = '研发部'
  vm.form.departmentKey = 'dept-9'

  // 桩显式提供 validate 并返回 false：不得调用创建/改名接口。
  vm.formRef = { validate: async () => false }
  await vm.submit()
  assert.equal(calls.create.length, 0, '校验不通过不得提交')
  assert.equal(calls.rename.length, 0)
  assert.deepEqual(completed, [])

  // formRef 为空：提前返回，不提交也不抛错。
  vm.formRef = null
  await vm.submit()
  assert.equal(calls.create.length, 0, 'formRef 为空不得提交（A7 修复后守卫）')
})

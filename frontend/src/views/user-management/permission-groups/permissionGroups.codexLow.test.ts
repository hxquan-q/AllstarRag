/**
 * P3 C3-FIX 双轴复审 4 条 low（codex_low_red，2026-12-09）。
 *
 * 来源与口径：docs/devflow/single-tenant/06-review-fixes.md「R3 双轴增量复审结果」
 * 逻辑轴 F1/F2/F4 与 OQ2。本轮只写测试，不改生产实现。
 *
 *   - F1（RED）：保存某类别的 PUT 在途时用户又改动同一类别，PUT 返回后不得
 *     无条件清 dirty；否则父层同 id 重拉（emit('saved')）会用服务端保存快照
 *     覆盖保存期间新增的勾选。
 *   - F2（RED）：搜索成功且 0 条后只改输入、不点搜索，不得继续显示上一轮的
 *     “没有匹配成员”；仅当最近一次搜索词与当前输入一致时才显示。
 *   - F4（GUARD）：绑定保存失败显示 permissionGroupErrors 映射的中文提示，
 *     dirty 保留，可直接重试。
 *   - rename 并发（GUARD）：改名弹窗同一 tick 回车 + 点击确认只发起一次改名。
 */

import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, FORM, FORM_RENDER, GRANTS, GRANTS_RENDER,
  deptGroup, find, i18n, plain, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

const NO_MATCH = 'userManagement.permissionGroups.grants.noMatch'
const FORBIDDEN_ZH = '只有系统管理员可以管理权限组。'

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
// F1：保存在途的新勾选不得被同 id 重拉覆盖
// ---------------------------------------------------------------------------

const f1Group = {
  id: 'g-low-f1', name: '研发部', department_key: 'dept-f1', is_all_members: false,
  member_count: 1, member_ids: ['u1'], agent_ids: ['a1'], knowledge_base_ids: [],
}

test('F1 保存在途时新增的 agent 不被同 id 重拉覆盖，dirty 保留', async (t) => {
  const put = deferred<any>()
  const calls = { agents: [] as any[] }
  const f = fixture(t)
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      replacePermissionGroupAgents: async (...args: any[]) => {
        calls.agents.push(args)
        return put.promise
      },
      replacePermissionGroupKnowledgeBases: async () => ({}),
      replacePermissionGroupMembers: async () => ({}),
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: f1Group, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [],
  })

  // 用户重选了同一组 agent（内容不变也算改过），使 dirty 为真。
  vm.localAgentIds = ['a1']
  await flush()
  assert.equal(vm.agentDirty, true)

  const saving = vm.saveBindings()
  await flush()
  assert.deepEqual(plain(calls.agents), [[7, 'g-low-f1', ['a1']]], '保存快照为 [a1]')

  // 保存的 PUT 在途时，用户再加 a2。
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  assert.equal(vm.agentDirty, true)

  put.resolve({})
  await saving
  await flush()

  // 父层收到 emit('saved') 后同 id 重拉，服务端仍是保存快照 [a1]。
  vm.$.props.group = { ...f1Group, agent_ids: ['a1'] }
  await flush()

  assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'],
    'F1：保存期间新增的 a2 不得被同 id 重拉的服务端快照覆盖')
  assert.equal(vm.agentDirty, true,
    'F1：本地数组已不同于保存快照，dirty 必须保留，仍可再次保存')

  // 可再保存：第二次 PUT 落保存期间的新勾选。
  await vm.saveBindings()
  assert.deepEqual(plain(calls.agents.at(-1)), [7, 'g-low-f1', ['a1', 'a2']],
    'F1：保存期间新增的勾选仍可保存')
})

// ---------------------------------------------------------------------------
// F2：改输入后不得残留上一轮的无匹配提示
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
    './permissionGroupErrors': {
      resolvePermissionGroupError: (error: any) => `resolved:${error?.status ?? 'unknown'}`,
    },
  }
}

test('F2 无匹配提示在输入变化后消失，重新搜索后再出现', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(GRANTS, grantDeps(async () => ({
    success: true, data: { items: [], total: 0, role_counts: {} },
  })), { tenantId: 7, agentOptions: [], knowledgeBaseOptions: [] })
  await flush()

  vm.keyword = 'abc'
  await vm.searchUsers()
  assert.ok(texts(renderFrom(GRANTS_RENDER, vm)).includes(NO_MATCH),
    '搜索成功但 0 条必须显示无匹配')

  // 只改输入，不点搜索。
  vm.keyword = 'abcd'
  await flush()
  assert.ok(!texts(renderFrom(GRANTS_RENDER, vm)).includes(NO_MATCH),
    'F2：输入已变且尚未再次搜索，不得显示上一轮的无匹配提示')

  // 重新搜索同一个新词仍 0 条，提示应再次出现。
  await vm.searchUsers()
  assert.ok(texts(renderFrom(GRANTS_RENDER, vm)).includes(NO_MATCH),
    '重新搜索 0 条后应再次显示无匹配')
})

// ---------------------------------------------------------------------------
// F4：绑定保存失败的中文提示与可重试
// ---------------------------------------------------------------------------

const f4Group = {
  id: 'g-low-f4', name: '研发部', department_key: 'dept-f4', is_all_members: false,
  member_count: 1, member_ids: ['u1'], agent_ids: ['a1'], knowledge_base_ids: ['kb1'],
}

test('F4 绑定保存失败显示中文错误提示且 dirty 保留可重试', async (t) => {
  const f = fixture(t)
  for (const category of ['agent', 'kb'] as const) {
    let fail = true
    const msg = { success: [] as string[], error: [] as string[] }
    const api = {
      replacePermissionGroupAgents: async () => {
        if (fail) throw { status: 403 }
        return {}
      },
      replacePermissionGroupKnowledgeBases: async () => {
        if (fail) throw { status: 403 }
        return {}
      },
      replacePermissionGroupMembers: async () => ({}),
    }
    const { vm } = f.component(EDITOR, {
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
        resolvePermissionGroupError: (error: any) => (
          error?.status === 403 ? FORBIDDEN_ZH : `resolved:${error?.status ?? 'unknown'}`
        ),
      },
    }, {
      group: f4Group, tenantId: 7, visible: true,
      agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
      knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }, { id: 'kb2', label: 'KB2' }],
    })

    if (category === 'agent') vm.localAgentIds = ['a1', 'a2']
    else vm.localKnowledgeBaseIds = ['kb1', 'kb2']
    await flush()

    await vm.saveBindings()
    await flush()

    assert.deepEqual(msg.error, [FORBIDDEN_ZH], `F4：${category} 保存失败必须提示映射后的中文错误`)
    assert.deepEqual(msg.success, [], `F4：${category} 保存失败不得提示成功`)
    if (category === 'agent') {
      assert.equal(vm.agentDirty, true, 'F4：agent 失败后 dirty 保留')
      assert.deepEqual([...vm.localAgentIds], ['a1', 'a2'], 'F4：agent 失败后本地勾选保留')
    } else {
      assert.equal(vm.kbDirty, true, 'F4：KB 失败后 dirty 保留')
      assert.deepEqual([...vm.localKnowledgeBaseIds], ['kb1', 'kb2'], 'F4：KB 失败后本地勾选保留')
    }

    // 失败后直接重试（不重新勾选）应成功。
    fail = false
    await vm.saveBindings()
    await flush()
    assert.equal(msg.error.length, 1, `F4：${category} 重试成功不得再报错`)
    assert.equal(msg.success.length, 1, `F4：${category} 重试成功必须有成功提示`)
    if (category === 'agent') assert.equal(vm.agentDirty, false)
    else assert.equal(vm.kbDirty, false)
  }
})

// ---------------------------------------------------------------------------
// rename 并发：与 N2 同一 tick 双击场景，覆盖改名路径
// ---------------------------------------------------------------------------

test('rename 并发守卫：同一 tick 回车 + 确认只改名一次', async (t) => {
  const validateGate = deferred<boolean>()
  const calls = { create: [] as any[], rename: [] as any[] }
  const f = fixture(t)
  const { vm } = f.component(FORM, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {
      createPermissionGroup: async (...args: any[]) => { calls.create.push(args); return deptGroup },
      renamePermissionGroup: async (...args: any[]) => { calls.rename.push(args); return deptGroup },
    },
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    visible: false, mode: 'rename', tenantId: 7, group: deptGroup, allMembersExists: true,
  })

  vm.$.props.visible = true
  await flush()
  assert.equal(vm.form.name, '研发部')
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

  assert.equal(calls.rename.length, 1, 'rename 并发：同一 tick 回车+确认只能改名一次')
  assert.deepEqual(plain(calls.rename), [[7, 'g-dept', '研发部']])
  assert.equal(calls.create.length, 0)
})

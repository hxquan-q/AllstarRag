/**
 * T12 / AC-9：个人例外（UserGrantEditor）与权限组错误映射。
 *
 * 搜索用户 → GET user-grants → 勾选 agent/KB → PUT 全量 grants；
 * 覆盖空态、搜索失败、保存失败与 400/403 中文映射。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import * as vue from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'

const GRANTS = new URL('./UserGrantEditor.vue', import.meta.url)
const ERRORS = new URL('./permissionGroupErrors.ts', import.meta.url)

type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

const { descriptor } = parseSfc(readFileSync(GRANTS, 'utf8'), { filename: 'UserGrantEditor.vue' })
assert.ok(descriptor.template)
const { code } = compile(descriptor.template.content, {
  mode: 'function', prefixIdentifiers: true, filename: 'UserGrantEditor.vue',
})
const renderGrants = new Function('Vue', code)(vue) as (ctx: any, cache: unknown[]) => unknown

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
      if (typeof slot === 'function' && slot.length === 0) flatten(slot(), out)
    }
  }
  return out
}

function renderFrom(vm: any): VNode[] {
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
  try { return flatten(renderGrants(ctx, [])) } finally { console.warn = originalWarn }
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
const plain = (value: unknown) => JSON.parse(JSON.stringify(value))

const USER = { user_id: 'u1', email: 'u1@example.com', username: '张三', role: 'viewer', status: 'active', is_active: true, created_at: '' }
const agentOptions = [{ id: 'a1', label: 'Agent 1' }, { id: 'a2', label: 'Agent 2' }]
const kbOptions = [{ id: 'kb1', label: 'KB 1' }]

function makeDeps(overrides: Record<string, any> = {}) {
  const calls = {
    listUsers: [] as any[],
    getUserGrants: [] as any[],
    replaceUserGrants: [] as any[],
  }
  const errors: string[] = []
  const deps = {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': {
      MessagePlugin: {
        success() {}, warning() {}, info() {},
        error: (message: string) => errors.push(message),
      },
    },
    '@/api/system/permissionGroups': {
      getUserGrants: async (...args: any[]) => {
        calls.getUserGrants.push(args)
        return { user_id: 'u1', grants: [
          { resource_type: 'agent', resource_id: 'a1' },
          { resource_type: 'kb', resource_id: 'kb1' },
        ] }
      },
      replaceUserGrants: async (...args: any[]) => {
        calls.replaceUserGrants.push(args)
        return { user_id: 'u1', grants: [] }
      },
      ...(overrides.api ?? {}),
    },
    '@/api/user-management': {
      listUsers: async (...args: any[]) => {
        calls.listUsers.push(args)
        return { success: true, data: { items: [USER], total: 1, role_counts: { viewer: 1, contributor: 0, admin: 0, owner: 0 } } }
      },
      ...(overrides.userApi ?? {}),
    },
    './permissionGroupErrors': {
      resolvePermissionGroupError: (error: any) => `resolved:${error?.status ?? 'unknown'}`,
    },
  }
  return { deps, calls, errors }
}

async function mountGrants(t: TestContext, deps: ReturnType<typeof makeDeps>['deps']) {
  const f = fixture(t)
  const { vm } = f.component(GRANTS, deps, {
    tenantId: 7, agentOptions, knowledgeBaseOptions: kbOptions,
  })
  await flush()
  return vm as any
}

test('未选用户时显示选择提示（AC-9）', async (t) => {
  const { deps } = makeDeps()
  const vm = await mountGrants(t, deps)
  const nodes = renderFrom(vm)
  assert.ok(nodes.some((node) => texts(node).includes('userManagement.permissionGroups.grants.selectUserHint')))
  assert.equal(find(nodes, 'ResourceMultiSelect'), undefined)
})

test('搜索用户 → GET user-grants → 勾选后 PUT 全量 grants（AC-9）', async (t) => {
  const { deps, calls } = makeDeps()
  const vm = await mountGrants(t, deps)

  vm.keyword = '张'
  await vm.searchUsers()
  assert.deepEqual(plain(calls.listUsers[0]), [7, { page: 1, page_size: 20, q: '张' }])
  assert.deepEqual([...vm.userResults].map((user: any) => user.user_id), ['u1'])
  assert.ok(texts(renderFrom(vm)).includes('张三'), '搜索结果展示用户')

  await vm.selectUser(USER)
  assert.deepEqual(calls.getUserGrants[0], [7, 'u1'])
  assert.deepEqual([...vm.agentIds], ['a1'])
  assert.deepEqual([...vm.knowledgeBaseIds], ['kb1'])

  // 通过模板的 v-model 接线新增 a2（保留 a1、kb1），保存为全量集合。
  const selects = renderFrom(vm).filter((node) => node.type === 'ResourceMultiSelect')
  assert.equal(selects.length, 2)
  selects[0]!.props!['onUpdate:modelValue'](['a1', 'a2'])
  await flush()
  assert.deepEqual([...vm.agentIds], ['a1', 'a2'])

  const save = renderFrom(vm).filter((node) => node.type === 't-button')
    .find((node) => texts(node).includes('userManagement.permissionGroups.grants.save'))!
  save.props!.onClick()
  await flush(); await flush()
  assert.deepEqual(plain(calls.replaceUserGrants), [[7, 'u1', [
    { resource_type: 'agent', resource_id: 'a1' },
    { resource_type: 'agent', resource_id: 'a2' },
    { resource_type: 'kb', resource_id: 'kb1' },
  ]]])
  assert.equal(calls.getUserGrants.length, 2, '保存后必须重新载入该用户 grants')
})

/**
 * T12 红用例：连续选择用户 A → B 时，A 的迟到响应不得覆盖 B。
 * 期望：界面与保存提交的都是 B 的 grants；A 的结果必须丢弃。
 */
test('T12 红用例：A 的迟到 grants 不得覆盖后选的 B（AC-9）', async (t) => {
  const pending = new Map<string, (value: unknown) => void>()
  // 每个用户首次载入（uA、uB）用可控 pending 模拟迟到响应；保存后的同用户
  // 回读（后续调用）立即返回当前界面的 grants，使 await loadGrants() 能自然完成。
  const loadedUsers = new Set<string>()
  const USER_A = { ...USER, user_id: 'uA', email: 'a@example.com', username: '甲' }
  const USER_B = { ...USER, user_id: 'uB', email: 'b@example.com', username: '乙' }
  const { deps, calls } = makeDeps({
    api: {
      getUserGrants: (_tenantId: number | null, userId: string) => {
        if (loadedUsers.has(userId)) {
          return Promise.resolve({ user_id: userId, grants: [
            { resource_type: 'agent', resource_id: 'b-agent' },
            { resource_type: 'kb', resource_id: 'b-kb' },
          ] })
        }
        loadedUsers.add(userId)
        return new Promise((resolve) => pending.set(userId, resolve))
      },
    },
  })
  const vm = await mountGrants(t, deps)

  const pendingA = vm.selectUser(USER_A)
  await flush()
  const pendingB = vm.selectUser(USER_B)
  await flush()

  // B 先返回：界面应为 B 的授权。
  pending.get('uB')!({ user_id: 'uB', grants: [
    { resource_type: 'agent', resource_id: 'b-agent' },
    { resource_type: 'kb', resource_id: 'b-kb' },
  ] })
  await pendingB
  await flush()
  assert.deepEqual([...vm.agentIds], ['b-agent'])
  assert.deepEqual([...vm.knowledgeBaseIds], ['b-kb'])

  // A 后返回：必须丢弃，不能覆盖当前选中的 B。
  pending.get('uA')!({ user_id: 'uA', grants: [
    { resource_type: 'agent', resource_id: 'a-agent' },
    { resource_type: 'kb', resource_id: 'a-kb' },
  ] })
  await pendingA
  await flush()
  assert.deepEqual([...vm.agentIds], ['b-agent'], 'A 的迟到响应不得写进界面')
  assert.deepEqual([...vm.knowledgeBaseIds], ['b-kb'], 'A 的迟到响应不得写进界面')

  // 保存时提交的也必须是当前用户 B 的 grants。
  await vm.saveGrants()
  assert.deepEqual(plain(calls.replaceUserGrants.at(-1)), [7, 'uB', [
    { resource_type: 'agent', resource_id: 'b-agent' },
    { resource_type: 'kb', resource_id: 'b-kb' },
  ]])
})

test('移除全部例外后提交空 grants 并显示空态文案（AC-9）', async (t) => {
  const { deps, calls } = makeDeps({
    api: {
      getUserGrants: async () => ({ user_id: 'u1', grants: [] }),
    },
  })
  const vm = await mountGrants(t, deps)
  await vm.selectUser(USER)
  assert.equal(vm.agentIds.length, 0)
  assert.equal(vm.knowledgeBaseIds.length, 0)
  assert.ok(texts(renderFrom(vm)).includes('userManagement.permissionGroups.grants.empty'))

  await vm.saveGrants()
  assert.deepEqual(plain(calls.replaceUserGrants), [[7, 'u1', []]])
})

test('搜索失败与保存失败都映射为提示，不抛出（AC-9）', async (t) => {
  const { deps, errors } = makeDeps({
    userApi: { listUsers: async () => { throw { status: 403 } } },
    api: { replaceUserGrants: async () => { throw { status: 403 } } },
  })
  const vm = await mountGrants(t, deps)
  await vm.searchUsers()
  assert.equal(vm.searchError, 'resolved:403')
  assert.equal(vm.userResults.length, 0)

  // 选用户与载入走正常桩，保存走失败桩。
  await vm.selectUser(USER)
  await vm.saveGrants()
  assert.ok(errors.includes('resolved:403'))
})

test('权限组错误按 400/403 映射键，不直出后端英文（AC-9 / C4）', (t) => {
  const f = fixture(t)
  const resolver = f.evaluate(readFileSync(ERRORS, 'utf8'), {
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
  })
  assert.equal(resolver.resolvePermissionGroupError({ status: 400 }), 'userManagement.permissionGroups.errors.invalidRequest')
  assert.equal(resolver.resolvePermissionGroupError({ status: 403 }), 'userManagement.permissionGroups.errors.forbidden')
  assert.equal(resolver.resolvePermissionGroupError({ status: 409 }), 'userManagement.permissionGroups.errors.exists')
  assert.equal(resolver.resolvePermissionGroupError({ status: 500 }), 'userManagement.permissionGroups.errors.unknown')
  assert.equal(resolver.resolvePermissionGroupError(new Error('后端英文原文')), 'userManagement.permissionGroups.errors.unknown')
})

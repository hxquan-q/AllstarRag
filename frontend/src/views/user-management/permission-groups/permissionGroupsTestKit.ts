/**
 * T12 权限组前端测试共用工具：编译 SFC 模板、渲染 VNode、API 打桩与夹具。
 * 只被 `.test.ts` 引用，不进入生产构建。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import type { TestContext } from 'node:test'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import * as vue from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'

export const TAB = new URL('./PermissionGroupsTab.vue', import.meta.url)
export const LIST = new URL('./PermissionGroupList.vue', import.meta.url)
export const EDITOR = new URL('./PermissionGroupEditor.vue', import.meta.url)
export const FORM = new URL('./PermissionGroupFormDialog.vue', import.meta.url)
export const MEMBERS = new URL('./MemberSelectDialog.vue', import.meta.url)
export const RESOURCE = new URL('./ResourceMultiSelect.vue', import.meta.url)
export const GRANTS = new URL('./UserGrantEditor.vue', import.meta.url)
export const USER_MANAGEMENT = new URL('../UserManagement.vue', import.meta.url)

export type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

function compileTemplate(file: URL) {
  const filename = file.pathname.split('/').pop()!
  const { descriptor } = parseSfc(readFileSync(file, 'utf8'), { filename })
  assert.ok(descriptor.template, `${filename} 必须有模板`)
  const { code } = compile(descriptor.template.content, {
    mode: 'function', prefixIdentifiers: true, filename,
  })
  return new Function('Vue', code)(vue) as (ctx: any, cache: unknown[]) => unknown
}

export const TAB_RENDER = compileTemplate(TAB)
export const LIST_RENDER = compileTemplate(LIST)
export const EDITOR_RENDER = compileTemplate(EDITOR)
export const FORM_RENDER = compileTemplate(FORM)
export const MEMBERS_RENDER = compileTemplate(MEMBERS)
export const RESOURCE_RENDER = compileTemplate(RESOURCE)
export const GRANTS_RENDER = compileTemplate(GRANTS)
export const USER_MANAGEMENT_RENDER = compileTemplate(USER_MANAGEMENT)

export function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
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

export function renderFrom(render: (ctx: any, cache: unknown[]) => unknown, vm: any): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      const props = target.props
      if (props && key in props) return props[key]
      return target[key]
    },
    set(target, key: string, value: any) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(render(ctx, [])) } finally { console.warn = originalWarn }
}

export function texts(vnode: unknown, out: string[] = []): string[] {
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

export const find = (nodes: VNode[], type: string) => nodes.find((node) => node.type === type)
export const findAll = (nodes: VNode[], type: string) => nodes.filter((node) => node.type === type)

/** 组件脚本在 vm 新上下文里创建的对象/数组原型不同，比较前转成普通 JSON。 */
export const plain = (value: unknown) => JSON.parse(JSON.stringify(value))

/** 用最小上下文渲染 UserManagement 模板，只观察 Tab 与面板门控。 */
export function renderUserManagement(overrides: Record<string, unknown>): VNode[] {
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

export const deptGroup = {
  id: 'g-dept', name: '研发部', department_key: 'dept-1', is_all_members: false,
  member_count: 7, member_ids: ['u1', 'u2'], agent_ids: ['a1', 'a2'], knowledge_base_ids: ['kb1', 'kb2', 'kb3'],
}
export const allGroup = {
  id: 'g-all', name: '全员', department_key: '', is_all_members: true,
  member_count: 120, member_ids: [], agent_ids: ['a1'], knowledge_base_ids: ['kb1'],
}

export const i18n = () => ({ useI18n: () => ({ t: (key: string) => key }) })
export const messages = () => ({ success: [] as string[], error: [] as string[] })

export function tabDeps(api: any, errors: (e: unknown) => string, msg: ReturnType<typeof messages>) {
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
    '@/api/agent': { listAgents: async () => ({ data: [{ id: 'a1', name: 'Agent 1' }] }) },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [{ id: 'kb1', name: 'KB 1' }] }) },
    './permissionGroupErrors': { resolvePermissionGroupError: errors },
  }
}

export function makeApi(overrides: Record<string, any> = {}) {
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

export async function mountTab(t: TestContext, api: any) {
  const f = fixture(t)
  const msg = messages()
  const resolved: unknown[] = []
  const { vm } = f.component(
    TAB,
    tabDeps(api, (error: unknown) => {
      resolved.push(error)
      return `resolved:${(error as any)?.status ?? 'unknown'}`
    }, msg),
    { tenantId: 7 },
  )
  await flush(); await flush()
  return { vm: vm as any, msg, resolved }
}

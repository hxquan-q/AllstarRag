/**
 * P2 fix_round 12 CP3 修复红阶段（R12-R5 / B5，BIZ-L3）。
 *
 * 来源：06-review-fixes.md「P2 R12-R5」B5；REVIEW-ALLSTARRAG-FULL-FEATURE
 * ★ low（BIZ-L3）。WorkspaceOnboarding 的单租户分支把 surfaces 写死为
 * `showAccessRevoked:false`，被移出所有空间的用户在 single_tenant=true 时
 * 看到「正在为你开通访问…请稍候」，而不是「已无访问权限，请联系管理员」。
 *
 * 期望：单租户下 accessRevoked=true 仍渲染撤销提示，并保留「查看邀请」入口。
 * 红阶段预期：surfaces.showAccessRevoked 当前为 false、渲染出单租户开通标题
 * → RED；正常单租户/多空间守卫绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

const SFC = new URL('./WorkspaceOnboarding.vue', import.meta.url)
const REVOKED_KEY = 'auth.workspaceOnboarding.accessRevoked'
const SINGLE_TITLE_KEY = 'auth.workspaceOnboarding.singleTenantTitle'
const INVITATIONS_KEY = 'auth.workspaceOnboarding.invitations'

type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

const { descriptor } = parseSfc(readFileSync(SFC, 'utf8'), { filename: 'WorkspaceOnboarding.vue' })
assert.ok(descriptor.template, 'WorkspaceOnboarding.vue 应包含模板')
const { code } = compile(descriptor.template.content, {
  mode: 'function', prefixIdentifiers: true, filename: 'WorkspaceOnboarding.vue',
})
const renderTemplate = new Function('Vue', code)(vue) as (ctx: any, cache: unknown[]) => VNode

async function setup(
  t: TestContext,
  auth: {
    singleTenant: boolean
    singleTenantProjected: boolean
    accessRevoked: boolean
  },
) {
  const f = fixture(t)
  const store = vue.reactive({
    singleTenant: auth.singleTenant,
    singleTenantProjected: auth.singleTenantProjected,
    accessRevoked: auth.accessRevoked,
    canCreateTenant: false,
    hasValidTenant: false,
    pendingInvitationCount: 1,
    refreshFromAuthMe: async () => true,
    fetchPendingInvitationCount: async () => {},
  })
  const { vm } = f.component(SFC, {
    'vue-router': { useRouter: () => ({ replace: async () => {} }) },
    '@/stores/auth': { useAuthStore: () => store },
    '@/api/auth': { logout: async () => {} },
  })
  await flush()
  return vm as any
}

function renderFrom(vm: any): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      return target[key]
    },
    set(target, key: string, value: string) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try {
    return flatten(renderTemplate(ctx, []))
  } finally {
    console.warn = originalWarn
  }
}

function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (typeof vnode === 'string') {
    out.push({ type: vue.Text, children: vnode, props: null })
    return out
  }
  if (Array.isArray(vnode)) { for (const item of vnode) flatten(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  let children: unknown = node.children
  if (typeof children === 'function') children = children()
  if (Array.isArray(children)) flatten(children, out)
  else if (typeof children === 'string') {
    // 元素节点的直接字符串子节点（{{ $t(...) }} 编译产物）也要计入文案。
    out.push({ type: vue.Text, children, props: null })
  } else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      if (typeof slot === 'function') flatten(slot(), out)
    }
  }
  return out
}

function textOf(nodes: VNode[]): string {
  return nodes
    .filter(node => node.type === vue.Text && typeof node.children === 'string')
    .map(node => node.children)
    .join(' ')
}

// B5-5（预期红）：单租户撤销态仍渲染「已无访问权限」提示与邀请入口。
test('B5-R5 单租户撤销态显示访问撤销提示而非开通中', async t => {
  const vm = await setup(t, { singleTenant: true, singleTenantProjected: true, accessRevoked: true })
  assert.equal(vm.surfaces.showAccessRevoked, true,
    '单租户下 accessRevoked=true 必须保留撤销态')
  const text = textOf(renderFrom(vm))
  assert.ok(text.includes(REVOKED_KEY),
    `应渲染「已无访问权限」提示（key=${REVOKED_KEY}），实际渲染=${text}`)
  assert.equal(text.includes(SINGLE_TITLE_KEY), false,
    `被移除用户不得看到「正在开通」标题（key=${SINGLE_TITLE_KEY}）`)
  assert.ok(text.includes(INVITATIONS_KEY), '撤销态应保留「查看邀请」入口')
})

// B5 守卫（预期绿）：单租户正常受限会话仍显示开通提示（原行为不变）。
test('B5-R5 守卫：单租户非撤销态仍显示开通提示', async t => {
  const vm = await setup(t, { singleTenant: true, singleTenantProjected: true, accessRevoked: false })
  assert.equal(vm.surfaces.showAccessRevoked, false)
  const text = textOf(renderFrom(vm))
  assert.ok(text.includes(SINGLE_TITLE_KEY),
    `正常单租户受限会话应保留原开通提示，实际渲染=${text}`)
})

/**
 * P2 CP3 R2 红阶段（A11 前端「引导接受邀请」）。
 *
 * R1 业务轴 high：受限会话（invited 行登录后 tenant=nil）被送到
 * /onboarding/workspace，但 WorkspaceOnboarding 在 singleTenant 下把
 * showInvitations 强制 false，并用 v-if="!authStore.singleTenant" 不挂载
 * MyInvitationsDialog；即便能打开，收件箱又按 effectiveTenantId（受限会话
 * 为 null）过滤，10024 邀请被全部滤掉。结果 invited 用户拿不到接受入口。
 *
 * 本文件断言修复后的行为：
 *   1. singleTenant + 无有效租户的引导页渲染「查看邀请」入口并挂载收件箱；
 *   2. 收件箱在 effectiveTenantId 为空时仍保留后端返回的默认空间（10024）
 *      邀请；单租户下按 L-R10-5 显示本地化系统标签、不显示后端存储空间名。
 *      后端已按默认空间收窄，跨空间不出现由后端 handler 用例
 *      TestP2R2A11InvitationScopeOnlyDefaultSpace 覆盖。
 *
 * 当前实现两项都失败（入口隐藏 / 列表被滤空）→ 红。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { compileTemplate, renderWith, texts } from '../../views/singleTenantSurfaces.helpers.ts'

const ONBOARDING = new URL('./WorkspaceOnboarding.vue', import.meta.url)
const DIALOG = new URL('../../components/MyInvitationsDialog.vue', import.meta.url)

const INVITATIONS_KEY = 'auth.workspaceOnboarding.invitations'

type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

const { descriptor } = parseSfc(readFileSync(ONBOARDING, 'utf8'), { filename: 'WorkspaceOnboarding.vue' })
assert.ok(descriptor.template, 'WorkspaceOnboarding.vue 应包含模板')
const { code } = compile(descriptor.template.content, {
  mode: 'function', prefixIdentifiers: true, filename: 'WorkspaceOnboarding.vue',
})
const renderOnboarding = new Function('Vue', code)(vue) as (ctx: any, cache: unknown[]) => VNode

function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (Array.isArray(vnode)) { for (const item of vnode) flatten(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  let children: unknown = node.children
  if (typeof children === 'function') children = children()
  if (Array.isArray(children)) flatten(children, out)
  else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      if (typeof slot === 'function') flatten(slot(), out)
    }
  }
  return out
}

function renderFrom(vm: any): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) { return key === '$t' ? (k: string) => k : target[key] },
    set(target, key: string, value: unknown) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(renderOnboarding(ctx, [])) } finally { console.warn = originalWarn }
}

function textOf(nodes: VNode[]): string {
  return nodes.filter(n => n.type === vue.Text && typeof n.children === 'string')
    .map(n => n.children as string).join(' ')
}

function findButton(nodes: VNode[], key: string): VNode | undefined {
  return nodes.find(n => n.type === 't-button' && textOf(flatten([n])).includes(key))
}

function findComponent(nodes: VNode[], name: string): VNode | undefined {
  return nodes.find(n => n.type === name)
}

async function setupRestricted(t: TestContext) {
  const f = fixture(t)
  const store = vue.reactive({
    singleTenant: true,
    // 受限会话：后端 tenant_id=0，前端没有有效租户。
    effectiveTenantId: null as number | null,
    hasValidTenant: false,
    canCreateTenant: false,
    accessRevoked: false,
    pendingInvitationCount: 1,
    refreshFromAuthMe: async () => true,
    fetchPendingInvitationCount: async () => {},
  })
  const replaces: string[] = []
  const { vm } = f.component(ONBOARDING, {
    'vue-router': { useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }) },
    '@/stores/auth': { useAuthStore: () => store },
    '@/api/auth': { logout: async () => {} },
  })
  await flush()
  return { vm, store, replaces, f }
}

test('A11 单租户受限会话：引导页渲染邀请入口并挂载收件箱', async t => {
  const { vm } = await setupRestricted(t)

  assert.equal(vm.surfaces.showInvitations, true,
    'singleTenant 且无有效租户时，引导页必须放行邀请入口（当前强制隐藏）')
  assert.equal(vm.surfaces.showCreate, false, '单租户仍不得出现建空间入口')

  const nodes = renderFrom(vm)
  const entry = findButton(nodes, INVITATIONS_KEY)
  assert.ok(entry, '引导页应渲染「查看邀请」按钮（当前隐藏）')

  entry.props!.onClick()
  assert.equal(vm.invitationsVisible, true, '点击邀请入口应打开收件箱')

  const reopened = renderFrom(vm)
  const dialog = findComponent(reopened, 'MyInvitationsDialog')
  assert.ok(dialog, '单租户引导页必须挂载 MyInvitationsDialog（当前 v-if="!singleTenant" 不挂载）')
  assert.equal(dialog.props!.visible, true)
})

test('A11 受限会话收件箱：effectiveTenantId 为空时仍保留默认空间邀请', async t => {
  const f = fixture(t)
  const DIALOG_SOURCE = readFileSync(DIALOG, 'utf8')
  const renderDialog = compileTemplate(DIALOG, DIALOG_SOURCE)
  const invitation = (id: number, tenantID: number, tenantName: string) => ({
    id, tenant_id: tenantID, tenant_name: tenantName, role: 'admin', status: 'pending',
    expires_at: '2030-01-01T00:00:00Z', invited_by: 'inviter', inviter_name: '邀请人',
  })
  const authStore = {
    singleTenant: true,
    effectiveTenantId: null as number | null,
    user: { id: 'p2-r2-invitee' },
    setPendingInvitationCount() {},
  }
  const { vm } = f.component(DIALOG, {
    '@/stores/auth': { useAuthStore: () => authStore },
    '@/api/tenant/invitations': {
      // 新口径：后端在单租户下已按默认空间收窄，只返回默认空间行；
      // 前端直用 API 行，不再本地过滤跨空间。
      listMyInvitations: async () => ({
        success: true,
        data: {
          invitations: [invitation(1, 10024, '默认空间')],
        },
      }),
      acceptInvitation: async () => ({ success: true }),
      declineInvitation: async () => ({ success: true }),
    },
    'vue-i18n': { useI18n: () => ({ t: (k: string) => k, locale: { value: 'zh-CN' } }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
  }, { visible: false })
  await vm.reload()
  await flush()

  const rendered = texts(renderWith(vm, renderDialog))
  // L-R10-5：单租户收件箱不显示后端存储的空间名；用本地化系统标签 +
  // 可接受按钮证明 10024 邀请仍在（未被本地过滤清空）。
  assert.equal(vm.invitations.length, 1,
    '受限会话（effectiveTenantId=null）仍必须保留后端返回的 10024 邀请（不得被过滤为空）')
  assert.equal(vm.invitations[0].tenant_id, 10024, '默认空间 10024 邀请必须保留')
  assert.equal(rendered.includes('singleTenant.invitationInbox.tenantLabel'), true,
    '10024 邀请必须以本地化系统标签可见')
  assert.equal(rendered.includes('tenantInvitation.myInbox.acceptButton'), true,
    '10024 邀请必须可接受')
  assert.equal(rendered.includes('默认空间'), false,
    '单租户收件箱不得显示后端存储的空间名「默认空间」')
})

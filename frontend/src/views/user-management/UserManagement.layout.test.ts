/**
 * admin-ui-fixes T01 整体回归 round=1（AC-1..AC-5，真实入口 UserManagement.vue / UserTable.vue）。
 *
 * 只写测试，不改生产实现。口径（01-spec §2 A 修订版）：
 *   - 布局守卫：.user-management 不再整页滚动（overflow:hidden + flex 列）；
 *     成员区/内容区 flex:1 min-height:0；UserTable 根 flex 列；
 *     .user-table__scroll 是唯一内容纵向滚动区（overflow-y:auto）；
 *     .user-table__pager flex-shrink:0 固定在卡片底部。
 *   - 其余 Tab（邀请管理/操作记录/云之家同步/权限组）仍各自可滚动，不回归。
 *   - 行为：useUserManagement 只在「已接受成功响应」后更新 acceptedListKey
 *     （键=租户|目录|视图|页码|每页条数|搜索词），旧响应/失败响应/同键重载不更新；
 *     UserTable 仅在其 listKey prop 变化时把 scrollTop 归 0。
 *   - 既有行为保持：搜索防抖 300ms、请求序号丢旧响应、切目录/切视图/切租户回第 1 页。
 *   - 回退核对：TenantMembers.vue 已回退且旧 ?section=members 归一化到 user-management。
 *   - 说明：jsdom 无布局，布局真伪由真实浏览器 DOM 度量证据另证；本文件守卫结构/规则/行为。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test, { type TestContext } from 'node:test'
import { reactive, ref } from 'vue'
import { parse } from '@vue/compiler-sfc'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import type { ListMembersResponse } from '../../api/tenant/members'
import type { UserManagementListResponse } from '../../api/user-management'
import * as types from './types.ts'
import { normalizeSettingsSection } from '../../config/settingsRoute.ts'

const less = createRequire(import.meta.url)('less') as {
  render(source: string): Promise<{ css: string }>
}

const SFC = new URL('./UserManagement.vue', import.meta.url)
const TABLE = new URL('./UserTable.vue', import.meta.url)
const COMPOSABLE = readFileSync(new URL('./useUserManagement.ts', import.meta.url), 'utf8')
const SEARCH_DEBOUNCE_MS = 300

// ---------------------------------------------------------------------------
// 静态结构 / less 规则守卫
// ---------------------------------------------------------------------------

function scopedAndTemplate(file: URL) {
  const source = readFileSync(file, 'utf8')
  const { descriptor } = parse(source, { filename: file.pathname })
  const style = descriptor.styles.find((item) => item.scoped)
  assert.ok(style, `${file.pathname} 必须有 scoped 样式`)
  return { template: descriptor.template!.content, scopedStyle: style.content }
}

async function compiledScopedCss(file: URL) {
  const { scopedStyle } = scopedAndTemplate(file)
  const body = scopedStyle.replace(/^\s*@import\b.*$/gm, '')
  return (await less.render(body)).css.replace(/\/\*[\s\S]*?\*\//g, ' ').replace(/\s+/g, ' ')
}

/** 取单个选择器的声明块（多选择器组逐项匹配；跳过 @media 外层，取首个匹配）。 */
function ruleBody(css: string, selector: string): string | undefined {
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  const norm = (text: string) => text.replace(/\s+/g, ' ').trim()
  let match: RegExpExecArray | null
  while ((match = ruleRe.exec(css))) {
    const selectors = match[1]!.split(',').map(norm)
    if (selectors.includes(norm(selector))) return match[2]!.trim()
  }
  return undefined
}

function assertDecl(body: string | undefined, pattern: RegExp, message: string) {
  assert.ok(body, `${message}（规则缺失）`)
  assert.match(body!, pattern, message)
}

function templateElements(file: URL) {
  const { descriptor } = parse(readFileSync(file, 'utf8'), { filename: file.pathname })
  const all: any[] = []
  const walk = (node: any) => {
    if (!node || typeof node !== 'object') return
    all.push(node)
    for (const child of node.children ?? []) walk(child)
  }
  walk(descriptor.template!.ast)
  const elements = all.filter((node) => node.type === 1)
  const attr = (node: any, name: string) => node.props?.find(
    (prop: any) => prop.type === 6 && prop.name === name,
  )
  const directive = (node: any, name: string) => node.props?.find(
    (prop: any) => prop.type === 7 && prop.name === name,
  )
  const classNames = (node: any) => String(attr(node, 'class')?.value?.content ?? '').split(/\s+/).filter(Boolean)
  return { elements, attr, directive, classNames, tag: (node: any) => String(node.tag ?? '') }
}

test('AC-1/AC-2 .user-management 不再整页滚动：flex 列 + overflow:hidden + min-height:0', async () => {
  const css = await compiledScopedCss(SFC)
  const um = ruleBody(css, '.user-management')
  assertDecl(um, /display:\s*flex/, '.user-management 必须 flex')
  assertDecl(um, /flex-direction:\s*column/, '.user-management 必须纵向排列')
  assertDecl(um, /height:\s*100%/, '.user-management 占满父级高度')
  assertDecl(um, /min-height:\s*0/, '.user-management 必须允许收缩')
  assertDecl(um, /box-sizing:\s*border-box/, 'padding 不把高度顶出父级')
  assertDecl(um, /overflow:\s*hidden/, '.user-management 不得整页滚动（overflow:hidden）')
  assert.doesNotMatch(um!, /overflow-y:\s*(auto|scroll)/, '.user-management 不得做纵向滚动')
  assert.doesNotMatch(um!, /overflow:\s*(auto|scroll)/, '.user-management 不得做页面级滚动')
  assertDecl(um, /padding:\s*16px 20px/, '保留原边距')

  const topbar = ruleBody(css, '.user-management__topbar')
  assertDecl(topbar, /flex:\s*0 0 auto/, '顶栏不参与剩余高度分配')
  assertDecl(topbar, /min-width:\s*0/, '顶栏可收缩')
  assertDecl(topbar, /flex-wrap:\s*wrap/, '顶栏可折行')

  const body = ruleBody(css, '.user-management__body')
  assertDecl(body, /display:\s*flex/, '成员区为 flex 行')
  assertDecl(body, /flex:\s*1/, '成员区占满剩余高度')
  assertDecl(body, /min-height:\s*0/, '成员区允许收缩')
  assertDecl(body, /min-width:\s*0/, '成员区允许横向收缩')
  assertDecl(body, /overflow:\s*hidden/, '成员区不形成第二层滚动')

  const content = ruleBody(css, '.user-management__content')
  assertDecl(content, /flex-direction:\s*column/, '内容列纵向排列')
  assertDecl(content, /flex:\s*1/, '内容列占满剩余高度')
  assertDecl(content, /min-height:\s*0/, '内容列允许收缩')
  assertDecl(content, /overflow:\s*hidden/, '内容列不形成第二层滚动')
})

test('AC-4 其余 Tab 滚动规则保留/新增：操作记录、云之家同步、权限组、邀请管理仍可滚动', async () => {
  const css = await compiledScopedCss(SFC)
  const operations = ruleBody(css, '.user-management__operations')
  assertDecl(operations, /flex:\s*1/, '操作记录面板占满剩余高度')
  assertDecl(operations, /min-height:\s*0/, '操作记录允许收缩')
  assertDecl(operations, /overflow-y:\s*auto/, '操作记录面板内部纵向滚动')

  const sync = ruleBody(css, '.user-management__sync')
  assertDecl(sync, /flex:\s*1/, '云之家同步面板占满剩余高度')
  assertDecl(sync, /min-height:\s*0/, '云之家同步允许收缩')
  assertDecl(sync, /overflow-y:\s*auto/, '云之家同步面板内部纵向滚动')

  const permissionGroups = ruleBody(css, '.user-management .user-management__permission-groups.pg-tab')
  assertDecl(permissionGroups, /flex:\s*1/, '权限组面板占满剩余高度')
  assertDecl(permissionGroups, /min-height:\s*0/, '权限组允许收缩')
  assertDecl(permissionGroups, /overflow-y:\s*auto/, '权限组面板内部纵向滚动')

  // 邀请管理组件自身滚动规则未改（本票未触碰 InviteManagement.vue）。
  const inviteCss = await compiledScopedCss(new URL('./InviteManagement.vue', import.meta.url))
  const invite = ruleBody(inviteCss, '.invite-management')
  assertDecl(invite, /flex:\s*1/, '邀请管理占满剩余高度')
  assertDecl(invite, /min-height:\s*0/, '邀请管理允许收缩')
  assertDecl(invite, /overflow:\s*auto/, '邀请管理内部滚动')

  // 不新增服务端分页：邀请管理仍走既有列表组件，不引入分页条。
  const inviteTemplate = scopedAndTemplate(new URL('./InviteManagement.vue', import.meta.url)).template
  assert.doesNotMatch(inviteTemplate, /t-pagination/, '邀请管理不新增服务端分页条')
})

test('AC-5 窄容器（.user-management--narrow 窄类 + 保留 @media 兼容）：边距收紧、成员区列向、目录不限高滚动', async () => {
  const css = await compiledScopedCss(SFC)

  // F19/F20 新口径：窄布局以容器宽度判定（ResizeObserver 加根类 .user-management--narrow），
  // @media (max-width: 720px) 保留作兼容；窄类与 @media 都必须应用同一套窄布局规则。
  const narrowSelector = '.user-management--narrow'
  const narrowBlock = ruleBody(css, narrowSelector)
  assertDecl(narrowBlock, /padding:\s*12px/, '窄类边距收紧')
  assert.match(css, /\.user-management--narrow\s+\.user-management__body\s*\{[^}]*flex-direction:\s*column/,
    '窄类成员区改列向')
  const narrowDirectory = css.match(/\.user-management--narrow\s+\.user-management__body\s+:deep\(\.role-directory\)\s*\{([^}]*)\}/)
  assert.ok(narrowDirectory, '窄类角色目录规则必须存在')
  assert.match(narrowDirectory![1]!, /width:\s*100%/, '窄类角色目录整行（避免表格 0 宽）')
  assert.match(narrowDirectory![1]!, /flex:\s*0 0 auto/, '窄类角色目录不被压扁')
  assert.match(narrowDirectory![1]!, /max-height:\s*none/, '窄类角色目录不设限高（F20：不得形成第二条纵向滚动条）')
  assert.match(narrowDirectory![1]!, /overflow:\s*visible/, '窄类角色目录不自身滚动（F20）')
  assert.doesNotMatch(narrowDirectory![1]!, /max-height:\s*40%/, '窄类角色目录不得再设 max-height:40%')
  assert.match(css, /\.user-management--narrow\s+\.user-management__body\s+:deep\(\.role-directory__list\)\s*\{[^}]*flex-wrap:\s*wrap/,
    '窄类目录项紧凑折行横向排列')
  assert.match(css, /\.user-management--narrow\s+\.user-management__body\s+:deep\(\.role-directory__item\)\s*\{[^}]*max-width:\s*100%/,
    '窄类目录项不溢出容器')

  const index = css.indexOf('@media (max-width: 720px)')
  assert.ok(index >= 0, '必须保留 @media (max-width: 720px) 兼容规则')
  const block = css.slice(index)
  const bodyBlock = block.match(/\.user-management__body\s*\{([^}]*)\}/)
  assert.ok(bodyBlock, '@media 块必须含成员区规则')
  assert.match(bodyBlock![1]!, /flex-direction:\s*column/, '@media 兼容：成员区改列向')
  const directoryBlock = block.match(/\.role-directory[^{]*\{([^}]*)\}/)
  assert.ok(directoryBlock, '@media 块必须含角色目录规则')
  assert.match(directoryBlock![1]!, /width:\s*100%/, '@media 兼容：角色目录整行（避免表格 0 宽）')
  assert.match(directoryBlock![1]!, /flex:\s*0 0 auto/, '@media 兼容：角色目录不被压扁')
  assert.doesNotMatch(block, /max-height:\s*40%/, '@media 兼容：不得再设 max-height:40%')
  assert.match(block, /max-height:\s*none/, '@media 兼容：目录不限高')
  assert.match(block, /overflow:\s*visible/, '@media 兼容：目录不自身滚动')

  const toolbar = ruleBody(css, '.user-management__toolbar')
  assertDecl(toolbar, /flex-wrap:\s*wrap/, '工具条可折行')
  assertDecl(toolbar, /max-width:\s*100%/, '工具条不超出容器宽度')
})

test('AC-1/AC-2 UserTable 布局规则：根 flex 列、__scroll 唯一纵向滚动、__pager flex-shrink:0', async () => {
  const css = await compiledScopedCss(TABLE)
  const root = ruleBody(css, '.user-table')
  assertDecl(root, /display:\s*flex/, '表格根 flex')
  assertDecl(root, /flex-direction:\s*column/, '表格根纵向排列')
  assertDecl(root, /flex:\s*1/, '表格根占满剩余高度')
  assertDecl(root, /min-height:\s*0/, '表格根允许收缩')
  assertDecl(root, /min-width:\s*0/, '表格根允许横向收缩')

  const scroll = ruleBody(css, '.user-table__scroll')
  assertDecl(scroll, /flex:\s*1/, '滚动区占满分页条之外的剩余高度')
  assertDecl(scroll, /min-height:\s*0/, '滚动区允许收缩')
  assertDecl(scroll, /overflow-y:\s*auto/, '表头与表体在 __scroll 内纵向滚动')
  assertDecl(scroll, /overflow-x:\s*auto/, '窄屏表格横向滚动，不撑破卡片')
  assert.doesNotMatch(scroll!, /overflow:\s*visible/, '滚动区不得仍是 overflow:visible')
  // 表头吸顶保留。
  assert.match(css, /\.user-table__scroll\s+:deep\(\.t-table thead th\)\s*\{[^}]*position:\s*sticky/, '表头 sticky 保留')

  const pager = ruleBody(css, '.user-table__pager')
  assertDecl(pager, /flex-shrink:\s*0/, '分页条不得被压缩，固定在卡片底部')
  // R2-L3：重复的 flex: 0 0 auto 已删除，仅保留等价的 flex-shrink: 0（grow 默认 0、basis 默认 auto）。
  assert.doesNotMatch(pager!, /flex\s*:\s*0\s+0\s+auto/, '分页条不得同时重复写 flex: 0 0 auto')
  assertDecl(pager, /overflow-x:\s*auto/, '窄屏分页条自身横向滚动')
})

test('AC-1..AC-4 UserManagement 模板：真实入口传 listKey、各 Tab 挂滚动类', () => {
  const { elements, attr, directive, classNames, tag } = templateElements(SFC)
  const root = elements.find((node) => tag(node) === 'div' && classNames(node).includes('user-management'))
  assert.ok(root, '根节点必须是 .user-management')

  const table = elements.find((node) => tag(node) === 'UserTable')
  assert.ok(table, '成员列表 Tab 使用 UserTable')
  assert.equal(directive(table, 'bind')?.arg?.content === undefined ? undefined : table.props
    .filter((p: any) => p.type === 7 && p.name === 'bind' && String(p.arg?.content).includes('list-key'))
    .map((p: any) => p.exp?.content)[0], 'acceptedListKey', 'UserTable 必须传 :list-key="acceptedListKey"')
  assert.ok(table.props.some((p: any) => p.type === 7 && p.name === 'on'
    && p.arg?.content === 'change' && p.exp?.content === 'onPageChange'), '翻页仍绑定 @change="onPageChange"')

  const operations = elements.find((node) => tag(node) === 'OperationLog')
  assert.ok(operations, 'OperationLog 仍在模板中')
  assert.ok(classNames(operations).includes('user-management__operations'), 'OperationLog 带滚动类')
  const sync = elements.find((node) => tag(node) === 'YunzhijiaSyncPanel')
  assert.ok(classNames(sync).includes('user-management__sync'), '同步面板带滚动类')
  const pg = elements.find((node) => tag(node) === 'PermissionGroupsTab')
  assert.ok(classNames(pg).includes('user-management__permission-groups'), '权限组面板带滚动类')
  const invites = elements.find((node) => tag(node) === 'InviteManagement')
  assert.ok(invites, '邀请管理面板仍在模板中')

  // 各面板仍在 KeepAlive/各自 v-if 下按 Tab 挂载。
  for (const [component, flag] of [
    ['InviteManagement', 'canSeeInvites'],
    ['OperationLog', 'canSeeOperations'],
  ] as const) {
    const node = elements.find((item) => tag(item) === component)
    const condition = directive(node, 'if')?.exp?.content ?? ''
    assert.ok(condition.includes(flag), `${component} 仍按 ${flag} 门控`)
  }
})

test('AC-1/AC-2 UserTable 模板：__scroll 绑 scrollRef 且在 __pager 之前（同一 v-else 分支）', () => {
  const { elements, attr, classNames, tag } = templateElements(TABLE)
  const root = elements.find((node) => tag(node) === 'div' && classNames(node).includes('user-table'))
  assert.ok(root, '根节点必须是 .user-table')
  const scroll = elements.find((node) => classNames(node).includes('user-table__scroll'))
  const pager = elements.find((node) => classNames(node).includes('user-table__pager'))
  assert.ok(scroll && pager, '模板必须含 __scroll 与 __pager')
  assert.equal(String(attr(scroll, 'ref')?.value?.content ?? ''), 'scrollRef', '__scroll 必须绑定 scrollRef')
  const all = elements
  assert.ok(all.indexOf(scroll) < all.indexOf(pager), '__scroll 必须在 __pager 之前')
  // 两者都在同一 v-else 分支内（同一父节点下），分页条在滚动区之后。
  assert.equal(scroll.parent, pager.parent, '__scroll 与 __pager 必须同父级')
  assert.ok(all.indexOf(pager) > all.indexOf(scroll), '__pager 位于 __scroll 之后')
})

test('回退核对：TenantMembers.vue 已恢复基线（无上一版滚动容器/复位逻辑），旧入口归一化到 user-management', () => {
  const tenantMembers = readFileSync(new URL('../settings/TenantMembers.vue', import.meta.url), 'utf8')
  assert.equal(tenantMembers.includes('membersScrollRef'), false, '上一版成员表滚动 ref 必须回退')
  assert.equal(tenantMembers.includes('invitationsScrollRef'), false, '上一版邀请表滚动 ref 必须回退')
  assert.equal(tenantMembers.includes('resetTableScrollTop'), false, '上一版滚动复位逻辑必须回退')
  // 注：members-tab-layout 等类在 Q31 前的旧基线中本就存在；这里只核对上一版新增的 ref 与复位逻辑已回退。
  assert.equal(normalizeSettingsSection('members'), 'user-management', '旧 ?section=members 仍归一化到用户管理')

  // TenantMembers.vue 回退不牵动权限组绑定弹窗（两者无导入/组合关系）。
  assert.equal(tenantMembers.includes('permission-groups'), false, 'TenantMembers 不引用权限组弹窗模块')
  assert.equal(tenantMembers.includes('PermissionGroupEditor'), false, 'TenantMembers 不含权限组编辑器')
  const tabSource = readFileSync(new URL('./permission-groups/PermissionGroupsTab.vue', import.meta.url), 'utf8')
  assert.ok(tabSource.includes('PermissionGroupEditor'), '权限组 Tab 仍编排 PermissionGroupEditor 弹窗')
  assert.ok(tabSource.includes('editorVisible'), '权限组 Tab 仍以 editorVisible 控制弹窗')
})

// ---------------------------------------------------------------------------
// AC-3 行为：useUserManagement 的 acceptedListKey 只在已接受成功响应后变化
// ---------------------------------------------------------------------------

type ListReq = {
  tenantId: number | string
  params: any
  resolve: (value: UserManagementListResponse) => void
  reject: (reason: unknown) => void
}

function listResponse(ids: string[] = ['u1'], total = 40): UserManagementListResponse {
  return {
    success: true,
    data: {
      items: ids.map((id) => ({
        user_id: id, email: `${id}@example.test`, username: id,
        role: 'owner', status: 'active', created_at: '2026-11-05T10:00:00Z',
      })),
      total,
      role_counts: { viewer: 5, contributor: 4, admin: 3, owner: 2 },
    },
  } as unknown as UserManagementListResponse
}

async function mountPage(t: TestContext, options: { isSystemAdmin?: boolean } = {}) {
  const f = fixture(t)
  const reqs: ListReq[] = []
  const auth = reactive({ effectiveTenantId: 7, currentUserId: 'u-owner' })
  const capabilities = {
    role: 'owner',
    isSystemAdmin: options.isSystemAdmin ?? false,
    loaded: true,
    loading: false,
    can: () => true,
    refresh: async () => {},
  }
  const api = {
    listUsers: (tenantId: number | string, params: any) => new Promise<any>((resolve, reject) => {
      reqs.push({ tenantId, params: { ...params }, resolve, reject })
    }),
    listSystemAdmins: async () => ({ total: 0, admins: [] }),
    resolveUserManagementError: (error: unknown) => `resolved:${error instanceof Error ? error.message : String(error)}`,
  }
  const composable = f.evaluate(COMPOSABLE, {
    vue: (await import('vue')),
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/api/user-management': api,
    '@/api/tenant/members': {},
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/capabilities': { useCapabilitiesStore: () => capabilities },
    './types': types,
  })
  const { vm } = f.component(SFC, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {}, warning() {}, info() {} } },
    '@/api/tenant/members': { updateMemberRole: async () => ({ success: true }) },
    '@/api/system': {
      promoteUserToSystemAdmin: async () => ({ success: true }),
      revokeSystemAdmin: async () => ({ success: true }),
    },
    '@/api/user-management': api,
    './useUserManagement': composable,
    './types': types,
  })
  await flush()
  await flush()
  assert.equal(reqs.length, 1, '挂载后应发起一次列表请求')
  return {
    vm: vm as any, reqs, auth,
    async accept(index: number, response: UserManagementListResponse = listResponse()) {
      assert.ok(reqs[index], `缺失列表请求 #${index}`)
      reqs[index]!.resolve(response as any)
      await flush(); await flush()
    },
    async fail(index: number, message = 'boom') {
      assert.ok(reqs[index], `缺失列表请求 #${index}`)
      reqs[index]!.reject(new Error(message))
      await flush(); await flush()
    },
  }
}

test('AC-3 接受初始成功响应后才写入 acceptedListKey；请求在途与失败响应都不更新', async (t) => {
  const f = await mountPage(t)
  assert.equal(f.vm.acceptedListKey, '', '初始为空，未接受响应前不写键')
  await f.accept(0)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '已接受响应后写入租户|目录|视图|页码|每页条数|搜索词')

  // 翻页在途：键保持旧值。
  f.vm.page = 2
  f.vm.onPageChange()
  await flush()
  assert.equal(f.reqs.length, 2)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '在途请求不提前更新键')
  // 失败响应：键保持旧值。
  await f.fail(1)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '失败响应不得更新键')
  assert.ok(f.vm.error, '失败态仍正常展示错误')

  // 重试同一页成功：键变化。
  f.vm.onPageChange()
  await flush()
  await f.accept(2)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|2|20|', '成功响应后写入新键')
  assert.equal(f.vm.error, '', '成功响应清空错误态')
})

test('AC-3 修改每页条数后键变化（接受成功响应时）', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.vm.pageSize = 50
  f.vm.page = 1
  f.vm.onPageChange()
  await flush()
  assert.equal(f.reqs[1]!.params.page_size, 50)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '在途不更新')
  await f.accept(1)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|50|', '每页条数进键')
})

test('AC-3 搜索防抖 300ms 保持；应用后回第 1 页并在已接受响应后更新键（词去首尾空白）', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.vm.page = 3
  f.vm.searchQuery = 'al'
  await flush()
  t.mock.timers.tick(SEARCH_DEBOUNCE_MS - 1)
  await flush()
  assert.equal(f.reqs.length, 1, '未满 300ms 不发请求')
  f.vm.searchQuery = '  alice  '
  await flush()
  t.mock.timers.tick(SEARCH_DEBOUNCE_MS - 1)
  await flush()
  assert.equal(f.reqs.length, 1, '连续输入重置防抖')
  t.mock.timers.tick(1)
  await flush()
  assert.equal(f.reqs.length, 2, '满 300ms 发一次请求')
  assert.equal(f.reqs[1]!.params.q, 'alice', '搜索词去首尾空白')
  assert.equal(f.reqs[1]!.params.page, 1, '搜索应用后回第 1 页')
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '防抖到点但未接受响应前不更新键')
  await f.accept(1)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|alice', '已接受后键含去空白后的搜索词')
})

test('AC-3 旧序号响应被丢弃且不更新键；当前响应才更新', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.vm.page = 2
  f.vm.onPageChange()
  await flush()
  f.vm.page = 3
  f.vm.onPageChange()
  await flush()
  assert.equal(f.reqs.length, 3)
  // 第 2 页（旧序号）先到：被丢弃，不写键也不覆盖行。
  await f.accept(1, listResponse(['old']))
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '旧响应不得更新键')
  assert.equal(f.vm.rows[0].user_id, 'u1', '旧响应不得覆盖行')
  // 第 3 页（当前）到达：更新键。
  await f.accept(2, listResponse(['new3']))
  assert.equal(f.vm.acceptedListKey, '7|owner|current|3|20|', '当前响应更新键')
  assert.equal(f.vm.rows[0].user_id, 'new3')
})

test('AC-3 同键重载（同租户/目录/视图/页码/条数/搜索词）键值不变，不触发复位', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|')
  // 同键手动重载（例如操作完成后的 reload）。
  void f.vm.load()
  await flush()
  assert.equal(f.reqs.length, 2)
  await f.accept(1)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '同键重载键值不变')
})

test('AC-3 切目录/切视图/切租户：回第 1 页；已接受响应后键反映新租户/目录/视图', async (t) => {
  const f = await mountPage(t, { isSystemAdmin: true })
  await f.accept(0)
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|')

  // 切目录 → 第 1 页，发对应 role 请求。
  f.vm.page = 4
  f.vm.selectRole('viewer')
  await flush()
  assert.equal(f.vm.page, 1, '切目录回第 1 页')
  assert.equal(f.reqs[1]!.params.role, 'viewer')
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '在途不更新')
  await f.accept(1)
  assert.equal(f.vm.acceptedListKey, '7|viewer|current|1|20|', '新目录进键')

  // 切空间视图 → 第 1 页。
  f.vm.page = 3
  f.vm.selectScope('all')
  await flush()
  assert.equal(f.vm.page, 1, '切视图回第 1 页')
  assert.equal(f.reqs[2]!.params.scope, 'all')
  assert.equal(f.vm.acceptedListKey, '7|viewer|current|1|20|', '在途不更新')
  await f.accept(2)
  assert.equal(f.vm.acceptedListKey, '7|viewer|all|1|20|', '新视图进键')

  // 切租户 → 回第 1 页并重新拉能力与列表。
  f.vm.page = 5
  f.auth.effectiveTenantId = 9
  await flush(); await flush()
  assert.equal(f.vm.page, 1, '切租户回第 1 页')
  assert.equal(f.reqs.at(-1)!.tenantId, 9, '新租户重新请求列表')
  await f.accept(f.reqs.length - 1)
  assert.equal(f.vm.acceptedListKey, '9|viewer|all|1|20|', '新租户进键')
})

test('AC-3 空租户分支清空列表时也记录已接受键（不丢失复位信号）', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.auth.effectiveTenantId = null as unknown as number
  await flush(); await flush()
  assert.equal(f.vm.rows.length, 0, '无当前租户时清空列表')
  assert.equal(f.vm.acceptedListKey, '|owner|current|1|20|', '空租户分支写入键')
})

// ---------------------------------------------------------------------------
// AC-3 行为：UserTable 在 listKey prop 变化时复位 scrollTop
// ---------------------------------------------------------------------------

function mountTable(t: TestContext, props: Record<string, unknown> = {}) {
  const f = fixture(t)
  const { vm } = f.component(TABLE, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: ref('zh-CN') }) },
    './types': types,
  }, {
    items: [], total: 0, page: 1, pageSize: 20, loading: false, error: '',
    permissions: { changeRole: false, ban: false, unban: false, purge: false, transfer: false },
    currentUserId: 'u-owner', isSystemAdmin: false, ownerCount: 0, ...props,
  })
  const table = vm as any
  const scroller = { scrollTop: 0 }
  // 模板 ref 在无 DOM 的测试渲染器中不会自动绑定：直接注入被测滚动的元素替身。
  table.scrollRef = scroller
  return { table, scroller }
}

test('AC-3 UserTable：listKey 变化才把 scrollTop 归 0；同键或无关 prop 变化不复位', async (t) => {
  const { table, scroller } = mountTable(t)
  scroller.scrollTop = 420
  table.$.props.listKey = 'a'
  await flush(); await flush()
  assert.equal(scroller.scrollTop, 0, 'listKey 变化后回顶')

  scroller.scrollTop = 360
  // 同键重载：父层写入同一个键值，不触发复位（用户滚动位置保留）。
  table.$.props.listKey = 'a'
  await flush(); await flush()
  assert.equal(scroller.scrollTop, 360, '同键不触发复位')

  // 无关 prop 变化不复位。
  table.$.props.loading = true
  await flush(); await flush()
  assert.equal(scroller.scrollTop, 360, '无关 prop 变化不复位')

  table.$.props.listKey = 'b'
  await flush(); await flush()
  assert.equal(scroller.scrollTop, 0, '新键变化再次回顶')
})

test('AC-3 UserTable：请求失败/旧响应未更新 listKey 时保留滚动位置（父层不写键）', async (t) => {
  const f = fixture(t)
  const reqs: Array<{ resolve: (v: unknown) => void; reject: (e: unknown) => void }> = []
  const auth = reactive({ effectiveTenantId: 7, currentUserId: 'u-owner' })
  const capabilities = {
    role: 'owner', isSystemAdmin: false, loaded: true, loading: false,
    can: () => true, refresh: async () => {},
  }
  const composable = f.evaluate(COMPOSABLE, {
    vue: (await import('vue')),
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/api/user-management': {
      listUsers: () => new Promise((resolve, reject) => reqs.push({ resolve, reject })),
      listSystemAdmins: async () => ({ total: 0, admins: [] }),
      resolveUserManagementError: (e: unknown) => `resolved:${String(e)}`,
    },
    '@/api/tenant/members': {},
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/capabilities': { useCapabilitiesStore: () => capabilities },
    './types': types,
  })
  const { vm } = f.component(SFC, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {}, warning() {}, info() {} } },
    '@/api/tenant/members': { updateMemberRole: async () => ({ success: true }) },
    '@/api/system': {
      promoteUserToSystemAdmin: async () => ({ success: true }),
      revokeSystemAdmin: async () => ({ success: true }),
    },
    '@/api/user-management': {},
    './useUserManagement': composable,
    './types': types,
  })
  await flush(); await flush()
  const page = vm as any
  const { vm: tableVm } = f.component(TABLE, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: ref('zh-CN') }) },
    './types': types,
  }, {
    items: [], total: 0, page: 1, pageSize: 20, loading: false, error: '',
    permissions: { changeRole: false, ban: false, unban: false, purge: false, transfer: false },
    currentUserId: 'u-owner', isSystemAdmin: false, ownerCount: 0,
  })
  const table = tableVm as any
  const scroller = { scrollTop: 500 }
  table.scrollRef = scroller
  // 用父层真实 acceptedListKey 驱动 UserTable 的 listKey prop。
  const drive = async () => {
    table.$.props.listKey = page.acceptedListKey
    await flush(); await flush()
  }
  reqs[0]!.resolve(listResponse() as any)
  await flush(); await flush()
  await drive()
  assert.equal(scroller.scrollTop, 0, '初始已接受响应触发一次复位')

  // 翻页失败：acceptedListKey 不变 → 驱动后仍不复位。
  scroller.scrollTop = 500
  page.page = 2
  page.onPageChange()
  await flush()
  reqs[1]!.reject(new Error('boom'))
  await flush(); await flush()
  await drive()
  assert.equal(scroller.scrollTop, 500, '失败响应保留滚动位置')
})

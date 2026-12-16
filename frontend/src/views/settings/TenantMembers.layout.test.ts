/**
 * admin-ui-fixes T01 整体回归（AC-1..AC-5）。
 *
 * 只写测试，不改生产实现。口径：
 *   - AC-1/AC-2/AC-4：布局守卫——.members-tab-layout 改为 flex 列 + overflow:hidden
 *     （不再做页面级滚动）；成员区/邀请区与卡片 flex:1/min-height:0；
 *     __scroll 纵向滚动；__pager flex-shrink:0；两表同一套规则。
 *   - AC-3：翻页/改每页条数/搜索应用（已接受成功响应）后 scrollTop 归 0；
 *     旧响应/失败响应/同键重载不触发复位。
 *   - AC-5：窄容器 @container 规则仍在；表体内只保留单一纵向滚动区。
 *   - 说明：jsdom 无布局，布局真伪由真实浏览器截图另证；本文件只守卫结构/规则与行为。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test, { type TestContext } from 'node:test'
import { parse } from '@vue/compiler-sfc'
import { reactive, ref } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import type { ListMembersParams, ListMembersResponse, TenantMember } from '../../api/tenant/members'

// less 是 devDependency 且没有 @types/less，用 createRequire 加载（只做样式编译）。
const less = createRequire(import.meta.url)('less') as {
  render(source: string): Promise<{ css: string }>
}

const SEARCH_DEBOUNCE_MS = 320

type MemberRequest = {
  tenantId: number
  params: ListMembersParams
  resolve: (response: ListMembersResponse) => void
  reject: (reason: unknown) => void
}

type InvitationRequest = {
  tenantId: number
  params: any
  resolve: (response: any) => void
}

function member(userId: string): TenantMember {
  return {
    user_id: userId, username: userId, email: `${userId}@example.test`,
    role: 'viewer', status: 'active', joined_at: '2026-10-26T00:00:00Z',
  }
}

function response(rows: TenantMember[], total = rows.length, page = 1, pageSize = 20): ListMembersResponse {
  return { success: true, data: { members: rows, total, page, page_size: pageSize } }
}

function invitation(id: number) {
  return {
    id, tenant_id: 7, invitee_user_id: `u${id}`, invitee_email: `u${id}@example.test`,
    role: 'viewer', status: 'pending', expires_at: '2026-12-30T00:00:00Z',
    created_at: '2026-12-16T00:00:00Z',
  }
}

async function layoutFixture(t: TestContext) {
  const f = fixture(t)
  const memberRequests: MemberRequest[] = []
  const invitationRequests: InvitationRequest[] = []
  const auth = reactive({
    currentTenantId: 7,
    currentTenantRole: 'owner',
    canAccessAllTenants: false,
    user: { id: 'current-user' },
  })
  const { vm, close } = f.component(new URL('./TenantMembers.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, tm: () => ({}), locale: ref('zh-CN') }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/utils/clipboard': { copyWithToast: async () => {} },
    '@/utils/docsUrl': { docsUrl: () => '' },
    '@/utils/memberRoles': { allowedCreateRoles: () => [], canCreateAccount: () => false, canResetTarget: () => false },
    '@/i18n/auditActionRegistry': { AUDIT_ACTION_I18N_ROOTS: { tenantMember: '' } },
    '@/i18n/auditActionLabel': { auditActionLabel: () => '' },
    '@/api/tenant/members': {
      listMembers: (id: number, params: ListMembersParams) => new Promise<ListMembersResponse>((resolve, reject) => {
        memberRequests.push({ tenantId: id, params: { ...params }, resolve, reject })
      }),
    },
    '@/api/tenant/invitations': {
      listTenantInvitations: (id: number, params: any) => new Promise<any>((resolve) => {
        invitationRequests.push({ tenantId: id, params: { ...params }, resolve })
      }),
    },
    '@/api/tenant/audit-log': {},
  })
  await flush()
  return {
    vm, close, auth, memberRequests, invitationRequests,
    membersScroll() { return (vm.membersScrollRef ??= { scrollTop: 0 }) as { scrollTop: number } },
    invitationsScroll() { return (vm.invitationsScrollRef ??= { scrollTop: 0 }) as { scrollTop: number } },
    async resolveMember(index: number, value: ListMembersResponse) {
      assert.ok(memberRequests[index], `缺失成员请求 #${index}`)
      memberRequests[index]!.resolve(value)
      await flush(); await flush()
    },
    async resolveInvitation(index: number, value: any) {
      assert.ok(invitationRequests[index], `缺失邀请请求 #${index}`)
      invitationRequests[index]!.resolve(value)
      await flush(); await flush()
    },
    async page(page: number, pageSize = vm.membersPageSize) {
      vm.membersPage = page
      vm.membersPageSize = pageSize
      vm.onMembersPageChange()
      await flush()
    },
    async search(query: string) {
      vm.searchQuery = query
      await flush()
      t.mock.timers.tick(SEARCH_DEBOUNCE_MS)
      await flush()
    },
  }
}

// ---------------------------------------------------------------------------
// AC-1/AC-2/AC-4/AC-5：静态结构与 less 规则守卫
// ---------------------------------------------------------------------------

function templateAndStyle() {
  const source = readFileSync(new URL('./TenantMembers.vue', import.meta.url), 'utf8')
  const { descriptor } = parse(source, { filename: 'TenantMembers.vue' })
  return {
    source,
    template: descriptor.template!.content,
    scopedStyle: descriptor.styles.find((style) => style.scoped)!.content,
  }
}

function findTemplateNodes() {
  const { descriptor } = parse(readFileSync(new URL('./TenantMembers.vue', import.meta.url), 'utf8'),
    { filename: 'TenantMembers.vue' })
  const ast: any = descriptor.template!.ast
  const all: any[] = []
  const walk = (node: any) => {
    if (!node || typeof node !== 'object') return
    all.push(node)
    for (const child of node.children ?? []) walk(child)
  }
  walk(ast)
  const attr = (node: any, name: string) => node.props?.find((prop: any) => prop.type === 6 && prop.name === name)
  const cls = (node: any) => String(attr(node, 'class')?.value?.content ?? '')
  const tag = (node: any) => String(node.tag ?? '')
  return { all, attr, cls, tag }
}

test('AC-1/AC-2 模板结构：调用 .members-tab-layout 下成员区与邀请区都有表格卡片，卡片内 __scroll 与 __pager 同级', () => {
  const { all, attr, cls, tag } = findTemplateNodes()
  const tabLayout = all.find((node) => node.type === 1 && cls(node).split(/\s+/).includes('members-tab-layout'))
  assert.ok(tabLayout, '必须存在 .members-tab-layout')

  const shells = all.filter((node) => node.type === 1 && tag(node) === 'div'
    && cls(node).split(/\s+/).includes('data-table-shell--with-footer'))
  // 成员表 + 邀请表两套卡片（审计抽屉的 audit-table-shell 不算）。
  const memberShells = shells.filter((shell) => {
    const text = JSON.stringify(shell.props?.map((p: any) => p.value?.content ?? ''))
    void text
    return shell.children?.some((child: any) => child.type === 1
      && cls(child).split(/\s+/).includes('data-table-shell__scroll'))
  })
  assert.equal(memberShells.length, 2, '成员表与待接受邀请表都使用 --with-footer 卡片')

  for (const shell of memberShells) {
    const children = (shell.children ?? []).filter((child: any) => child.type === 1)
    const scroll = children.find((child: any) => cls(child).split(/\s+/).includes('data-table-shell__scroll'))
    const pager = children.find((child: any) => cls(child).split(/\s+/).includes('data-table-shell__pager'))
    assert.ok(scroll, '卡片必须包含 __scroll')
    assert.ok(pager, '卡片必须包含 __pager')
    assert.equal(scroll.props ? true : false, true)
    const refName = String(attr(scroll, 'ref')?.value?.content ?? '')
    assert.ok(['membersScrollRef', 'invitationsScrollRef'].includes(refName),
      `__scroll 必须绑定滚动容器 ref（实际 ${refName || '无'}）`)
    assert.notEqual(
      children.indexOf(scroll) > children.indexOf(pager), true,
      '__scroll 必须在 __pager 之前，分页条位于卡片底部'
    )
  }

  const refs = memberShells.map((shell) => String(attr(
    shell.children.find((child: any) => cls(child).split(/\s+/).includes('data-table-shell__scroll')), 'ref',
  )?.value?.content ?? ''))
  assert.deepEqual(refs.sort(), ['invitationsScrollRef', 'membersScrollRef'], '成员表与邀请表各有独立滚动 ref')
})

async function compiledScopedCss() {
  const { scopedStyle } = templateAndStyle()
  // 去掉 @import（reference）与共享 mixin 调用：布局规则本身是本文件 scoped 样式里的纯 Less。
  const body = scopedStyle
    .replace(/^\s*@import\b.*$/gm, '')
    .replace(/^\s*\.[A-Za-z0-9_-]+\([^)]*\);\s*$/gm, '')
  const prelude = [
    '.settings-list-page() {}',
    '.settings-list-action() {}',
    '.settings-section-header() {}',
    '.settings-title-help() {}',
    '.settings-title-help() {}',
  ].join('\n')
  const rendered = await less.render(`${prelude}\n${body}`)
  return rendered.css
    .replace(/\/\*[\s\S]*?\*\//g, ' ')
    .replace(/\s+/g, ' ')
}

/** 取单个选择器的声明块（选择器按空格与逗号规范化后匹配）。 */
function ruleBody(css: string, selector: string): string | undefined {
  // 多选择器组（a, b { ... }）里逐项匹配。
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  const norm = (text: string) => text.replace(/\s+/g, ' ').trim()
  let match: RegExpExecArray | null
  while ((match = ruleRe.exec(css))) {
    const selectors = match[1]!.split(',').map(norm)
    if (selectors.includes(norm(selector))) return match[2]!.trim()
  }
  return undefined
}

test('AC-1/AC-2/AC-4 布局规则：members-tab-layout 为 flex 列 + overflow:hidden（不再页面级滚动）', async () => {
  const css = await compiledScopedCss()
  const layout = ruleBody(css, '.members-tab-layout')
  assert.ok(layout, '.members-tab-layout 规则必须存在')
  assert.match(layout!, /display:\s*flex/)
  assert.match(layout!, /flex-direction:\s*column/)
  assert.match(layout!, /min-height:\s*0/)
  assert.match(layout!, /overflow:\s*hidden/, 'members-tab-layout 不得再做页面级滚动（overflow:hidden）')
  assert.doesNotMatch(layout!, /overflow:\s*auto/, 'members-tab-layout 不得 overflow:auto')
  assert.doesNotMatch(layout!, /overflow-y:\s*(auto|scroll)/, 'members-tab-layout 不得纵向滚动')

  // 成员区与邀请区作为直接子项占满剩余高度。
  const childGroup = `${ruleBody(css, '.members-tab-layout > .members-list-wrap') ?? ''}`
  assert.match(childGroup, /flex:\s*1/, '成员区必须 flex:1')
  assert.match(childGroup, /min-height:\s*0/, '成员区必须 min-height:0')
  const inviteChild = ruleBody(css, '.members-tab-layout > .pending-invitations-section')
    ?? ruleBody(css, '.members-tab-layout > .members-list-wrap')
  assert.ok(inviteChild, '邀请区必须与成员区同规则占满剩余高度')
  assert.match(inviteChild!, /flex:\s*1/)
  assert.match(inviteChild!, /min-height:\s*0/)

  // 嵌套卡片占满剩余高度。
  const nested = [
    ruleBody(css, '.members-tab-layout > .members-list-wrap > .data-table-shell'),
    ruleBody(css, '.members-tab-layout > .pending-invitations-section > .pending-invitations-table'),
  ]
  assert.ok(nested[0], '成员卡片必须 flex:1/min-height:0')
  assert.ok(nested[1], '邀请卡片必须 flex:1/min-height:0')
  for (const body of nested) {
    assert.match(body!, /flex:\s*1/)
    assert.match(body!, /min-height:\s*0/)
  }
})

test('AC-1/AC-2/AC-4 卡片规则：--with-footer 纵向 flex、__scroll 内部滚动、__pager 固定在底部不收缩', async () => {
  const css = await compiledScopedCss()
  const shell = ruleBody(css, '.data-table-shell.data-table-shell--with-footer')
  assert.ok(shell, '带页脚卡片规则必须存在')
  assert.match(shell!, /display:\s*flex/)
  assert.match(shell!, /flex-direction:\s*column/)
  assert.match(shell!, /flex:\s*1/, '卡片占满剩余高度')
  assert.match(shell!, /min-height:\s*0/)
  assert.match(shell!, /overflow:\s*hidden/, '卡片隐藏溢出，滚动只发生在 __scroll')

  const scroll = ruleBody(css, '.data-table-shell.data-table-shell--with-footer > .data-table-shell__scroll')
  assert.ok(scroll, '__scroll 规则必须存在')
  assert.match(scroll!, /flex:\s*1/)
  assert.match(scroll!, /min-height:\s*0/)
  assert.match(scroll!, /overflow-y:\s*auto/, '表头与表体在 __scroll 内纵向滚动')
  assert.match(scroll!, /overflow-x:\s*auto/)

  const pager = ruleBody(css, '.data-table-shell.data-table-shell--with-footer > .data-table-shell__pager')
  assert.ok(pager, '__pager 规则必须存在')
  assert.match(pager!, /flex-shrink:\s*0/, '分页条不得被压缩，固定在卡片底部')

  // 成员区/邀请区自身隐藏溢出，不形成第二层滚动。
  const listWrap = ruleBody(css, '.members-list-wrap')
  assert.ok(listWrap)
  assert.match(listWrap!, /display:\s*flex/)
  assert.match(listWrap!, /flex-direction:\s*column/)
  assert.match(listWrap!, /flex:\s*1/)
  assert.match(listWrap!, /min-height:\s*0/)
  assert.match(listWrap!, /overflow:\s*hidden/)

  const pending = ruleBody(css, '.pending-invitations-section')
  assert.ok(pending)
  assert.match(pending!, /flex:\s*1/)
  assert.match(pending!, /min-height:\s*0/)
  assert.match(pending!, /overflow:\s*hidden/)

  // 邀请表分页条透明底样式保留（同结构规则）。
  assert.ok(ruleBody(css, '.pending-invitations-table.data-table-shell.data-table-shell--with-footer > .data-table-shell__pager')
    ?? ruleBody(css, '.pending-invitations-table.data-table-shell.data-table-shell--with-footer>.data-table-shell__pager'))
})

test('AC-5 窄容器规则仍在：@container (max-width: 700px) 工具条折行、搜索框占满', async () => {
  const css = await compiledScopedCss()
  const index = css.indexOf('@container (max-width: 700px)')
  assert.ok(index >= 0, '必须保留 @container (max-width: 700px) 规则')
  const block = css.slice(index, index + 600)
  assert.match(block, /\.members-tabbar\s*\{\s*flex-wrap:\s*wrap/, '工具条必须可折行')
  assert.match(block, /\.members-tabs\s*\{\s*flex-basis:\s*100%/)
  assert.match(block, /\.members-list-search\s*\{[^}]*flex:\s*1 1 100%/)
})

test('AC-1 模板：成员区/邀请区外层不再有第二个 overflow 滚动容器，仅 __scroll 是滚动区', () => {
  const { template } = templateAndStyle()
  // 提醒：本组件无其他纵向滚动规则先例；布局守卫由上面的 CSS 编译断言负责，
  // 这里确认模板里 __scroll 只在两张表各出现一次。
  const scrollCount = (template.match(/class="data-table-shell__scroll"/g) ?? []).length
  assert.equal(scrollCount, 2, '成员表与邀请表各一个 __scroll')
})

// ---------------------------------------------------------------------------
// AC-3：滚动复位行为
// ---------------------------------------------------------------------------

async function ready(t: TestContext) {
  const f = await layoutFixture(t)
  await f.resolveMember(0, response([member('seed')], 120))
  return f
}

test('AC-3 翻页（已接受响应）后成员表 scrollTop 归 0', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 420
  await f.page(2)
  assert.equal(f.memberRequests.length, 2)
  assert.equal(scroller.scrollTop, 420, '请求在途时不提前复位（等已接受响应）')
  await f.resolveMember(1, response([member('p2')], 120, 2))
  assert.equal(scroller.scrollTop, 0, '翻页成功后滚回顶部')
})

test('AC-3 修改每页条数后成员表 scrollTop 归 0', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 780
  await f.page(1, 50)
  assert.deepEqual(f.memberRequests[1]!.params, { page: 1, page_size: 50, q: undefined })
  await f.resolveMember(1, response([member('fifty')], 100, 1, 50))
  assert.equal(scroller.scrollTop, 0, '改每页条数后滚回顶部')
})

test('AC-3 输入搜索词并应用（防抖后响应接受）后成员表 scrollTop 归 0', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 640
  f.vm.searchQuery = 'alice'
  await flush()
  assert.equal(f.memberRequests.length, 1, '防抖未到不发请求')
  t.mock.timers.tick(SEARCH_DEBOUNCE_MS)
  await flush()
  assert.equal(f.memberRequests.length, 2)
  assert.equal(f.memberRequests[1]!.params.q, 'alice')
  await f.resolveMember(1, response([member('alice')], 1))
  assert.equal(scroller.scrollTop, 0, '搜索应用后滚回顶部')
})

test('AC-3 旧响应（序号过期）到达不触发滚动复位；已接受新响应后归 0', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 500
  await f.page(2)
  await f.page(3)
  // 第 2 页（旧）先到：被丢弃，不得复位当前滚动。
  await f.resolveMember(1, response([member('p2')], 120, 2))
  assert.equal(f.vm.members[0].user_id, 'seed', '旧响应不覆盖成员')
  assert.equal(scroller.scrollTop, 500, '旧响应不触发复位')
  // 第 3 页（当前）到达：复位。
  await f.resolveMember(2, response([member('p3')], 120, 3))
  assert.equal(scroller.scrollTop, 0, '当前已接受响应触发复位')
})

test('AC-3 失败响应（业务 failure / 网络异常）不触发复位，滚动位置保持', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 360
  await f.page(2)
  await f.resolveMember(1, { success: false, message: '查询失败' })
  assert.equal(scroller.scrollTop, 360, '业务失败不复位滚动')

  await f.page(3)
  f.memberRequests[2]!.reject(new Error('网络暂不可用'))
  await flush(); await flush()
  assert.equal(scroller.scrollTop, 360, '网络异常不复位滚动')
})

test('AC-3 同键重载（同页同条数同搜索词）成功不重复复位，保留用户滚动位置', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  // 初始已接受响应后 key 已记录；模拟同键重载（如刷新同名数据）。
  scroller.scrollTop = 300
  void f.vm.loadMembers()
  await flush()
  await f.resolveMember(1, response([member('seed')], 120))
  assert.equal(scroller.scrollTop, 300, '同一渲染 key 不触发滚动复位')
})

test('AC-3 页码越界回退：回退后的已接受响应触发复位且页码回退逻辑保持', async (t) => {
  const f = await ready(t)
  const scroller = f.membersScroll()
  scroller.scrollTop = 700
  await f.page(9)
  // 第 9 页越界（total=25, pageSize=20 → maxPage=2）。
  f.memberRequests[1]!.resolve(response([], 25, 9))
  await flush(); await flush()
  assert.equal(f.vm.membersPage, 2, '越界回退到有效页 2')
  assert.equal(f.memberRequests.length, 3, '回退后发出第 2 页请求')
  assert.equal(scroller.scrollTop, 700, '回退子请求尚未接受前不复位')
  await f.resolveMember(2, response([member('last')], 25, 2))
  assert.equal(f.vm.membersPage, 2)
  assert.equal(f.vm.members[0].user_id, 'last')
  assert.equal(scroller.scrollTop, 0, '回退页响应接受后复位')
})

test('AC-4 邀请表翻页（已接受响应）后邀请表 scrollTop 归 0，失败响应不复位', async (t) => {
  const f = await layoutFixture(t)
  await f.resolveMember(0, response([member('seed')], 20))
  await f.resolveInvitation(0, {
    success: true, data: { invitations: [invitation(1)], total: 45, page: 1, page_size: 20 },
  })
  assert.equal(f.invitationRequests[0]!.params.page, 1)
  assert.equal(f.invitationRequests[0]!.params.page_size, 20)

  const inviteScroller = f.invitationsScroll()
  inviteScroller.scrollTop = 450
  f.vm.invitationsPage = 2
  f.vm.onInvitationsPageChange()
  await flush()
  assert.equal(f.invitationRequests.length, 2)
  await f.resolveInvitation(1, {
    success: true, data: { invitations: [invitation(21)], total: 45, page: 2, page_size: 20 },
  })
  assert.equal(f.vm.invitationsPage, 2)
  assert.equal(inviteScroller.scrollTop, 0, '邀请表翻页成功后滚回顶部')

  // 失败响应不复位。
  inviteScroller.scrollTop = 280
  f.vm.invitationsPage = 3
  f.vm.onInvitationsPageChange()
  await flush()
  await f.resolveInvitation(2, { success: false, message: '邀请查询失败' })
  assert.equal(inviteScroller.scrollTop, 280, '邀请表失败响应不触发复位')
})

test('AC-3 既有防抖/请求序号/页码越界逻辑保持（现有行为复述：防抖 320ms、旧响应丢弃）', async (t) => {
  const f = await ready(t)
  // 连续输入只在最后一次输入满 320ms 后发一次。
  f.vm.searchQuery = 'a'
  await flush()
  t.mock.timers.tick(160)
  f.vm.searchQuery = '  b  '
  await flush()
  t.mock.timers.tick(319)
  assert.equal(f.memberRequests.length, 1, '未满 320ms 不发')
  t.mock.timers.tick(1)
  await flush()
  assert.equal(f.memberRequests.length, 2)
  assert.equal(f.memberRequests[1]!.params.q, 'b')
  assert.equal(f.memberRequests[1]!.params.page, 1, '搜索应用回到第 1 页')
})

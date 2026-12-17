/**
 * admin-ui-fixes CP3 修复轮红阶段（fix_round=1）：F15–F20。
 *
 * 只写测试、不改生产实现；当前按缺陷现状预期红，待 ② 修复后转绿：
 *   - F15：切到其他 Tab 隐藏（v-show display:none）期间响应到达，切回成员 Tab 时
 *          UserTable 暴露 resetScroll / 父层 watch(activeTab) 调用，使 scrollTop 归 0。
 *   - F16：.user-table__pager 分页条允许折行（flex-wrap:wrap）或溢出起点对齐。
 *   - F17：:deep(.t-table__content){overflow:visible} 统一滚动归属（表头吸顶）。
 *   - F18：错误分支卸载滚动容器后同键重试重建需恢复上次 scrollTop。
 *   - F19：窄布局基于容器宽度（ResizeObserver/container query），不是按视口 @media 720。
 *   - F20：窄布局 role-directory 不设限高滚动（max-height:none / overflow:visible）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { parse } from '@vue/compiler-sfc'
import { defineComponent, h } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import * as types from './types.ts'
import * as labels from './userTableLabels.ts'
import { mountRendered, findByTag, settle } from './t46SfcMount.ts'

const less = createRequire(import.meta.url)('less') as {
  render(source: string): Promise<{ css: string }>
}

const SFC = new URL('./UserManagement.vue', import.meta.url)
const TABLE = new URL('./UserTable.vue', import.meta.url)

function scopedStyle(file: URL) {
  const source = readFileSync(file, 'utf8')
  const { descriptor } = parse(source, { filename: file.pathname })
  const style = descriptor.styles.find((item) => item.scoped)
  assert.ok(style, `${file.pathname} 必须有 scoped 样式`)
  return { source, style: style!.content, descriptor }
}

async function compiledScopedCss(file: URL) {
  const { style } = scopedStyle(file)
  const body = style.replace(/^\s*@import\b.*$/gm, '')
  return (await less.render(body)).css.replace(/\/\*[\s\S]*?\*\//g, ' ').replace(/\s+/g, ' ')
}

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

// ---------------------------------------------------------------------------
// F15：切回成员 Tab 复位 scrollTop（resetScroll + watch activeTab）
// ---------------------------------------------------------------------------

const cellStub = defineComponent({ name: 'cell', render: () => h('span', 'cell') })
const tableStub = defineComponent({ name: 'table-stub', render: () => h('div', 'tbl') })

test('F15 UserTable 暴露 resetScroll 且父层切回 members Tab 时调用', async (t) => {
  const source = readFileSync(TABLE, 'utf8')
  assert.match(source, /defineExpose\(\s*\{[^}]*resetScroll/, 'F15：UserTable 必须 defineExpose({ resetScroll })')
  const umSource = readFileSync(SFC, 'utf8')
  assert.match(umSource, /watch\(\s*activeTab\b/, 'F15：UserManagement 必须 watch(activeTab)')
  assert.match(umSource, /resetScroll/, 'F15：父层切回成员 Tab 必须调用 UserTable.resetScroll')

  // 行为：挂载真实 UserTable，调用暴露的 resetScroll 将 scrollTop 归 0。
  const { vm } = mountRendered(t, {
    component: TABLE,
    components: { 't-table': tableStub, 't-pagination': defineComponent({ name: 'p', render: () => h('div', 'pg') }) },
    props: {
      items: [{ user_id: 'u1', email: 'a@b.test', username: 'a', role: 'viewer', status: 'active', created_at: '' }],
      total: 40, page: 1, pageSize: 20, loading: false, error: '',
      permissions: { changeRole: false, ban: false, unban: false, purge: false, transfer: false },
      currentUserId: 'u-owner', isSystemAdmin: false, ownerCount: 0, listKey: 'k1',
    },
    dependencies: {
      'vue-i18n': { useI18n: () => ({ t: (k: string) => k, locale: { value: 'zh-CN' } }) },
      './types': types,
      './userTableLabels': labels,
      './UserAccountCell.vue': cellStub,
      './UserMembershipsCell.vue': cellStub,
      './UserStatusCell.vue': cellStub,
      './UserActionsCell.vue': cellStub,
    },
  })
  await settle()
  const scroll = (vm as any).$.setupState.scrollRef
  assert.ok(scroll, '必须渲染滚动容器并绑定到 ref')
  scroll.scrollTop = 400
  const reset = (vm as any).resetScroll as (() => void) | undefined
  assert.equal(typeof reset, 'function', 'F15：UserTable 必须暴露 resetScroll 方法')
  await reset!()
  await settle()
  assert.equal(scroll.scrollTop, 0, 'F15：resetScroll 必须把 scrollTop 归 0')
})

// ---------------------------------------------------------------------------
// F16：pager 可折行 / 溢出起点可达
// ---------------------------------------------------------------------------

test('F16 .user-table__pager 允许折行（flex-wrap:wrap）或溢出时起点对齐，窄卡片内控件可达', async () => {
  const css = await compiledScopedCss(TABLE)
  const pager = ruleBody(css, '.user-table__pager')
  assert.ok(pager, '.user-table__pager 规则必须存在')
  assert.match(pager!, /flex-wrap:\s*wrap|justify-content:\s*(flex-start|start|center)/,
    'F16：pager 必须 flex-wrap:wrap 或改起点/居中，避免 flex-end + 横向滚动导致开头控件滚不到')
})

// F16 二次（cp3_verify 真实浏览器证伪后补红）：pager 唯一子项是 TDesign 渲染的
// .t-pagination（自带 justify-content:flex-end + white-space:nowrap），只在
// .user-table__pager 上写 flex-wrap 对它不生效；必须给内层 .t-pagination 写规则
// （scoped 下用 :deep(.t-pagination)，或给 <t-pagination> 传 class 再写该类的规则）。

function cssRules(css: string): { selectors: string[]; body: string }[] {
  const out: { selectors: string[]; body: string }[] = []
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  let match: RegExpExecArray | null
  while ((match = ruleRe.exec(css))) {
    out.push({
      selectors: match[1]!.split(',').map((s) => s.replace(/\s+/g, ' ').trim()),
      body: match[2]!.trim(),
    })
  }
  return out
}

function paginationTagClasses(source: string): string[] {
  const tag = source.match(/<t-pagination\b[\s\S]*?>/)?.[0] ?? ''
  const classes: string[] = []
  const classRe = /(?:^|\s)class="([^"]+)"/g
  let m: RegExpExecArray | null
  while ((m = classRe.exec(tag))) classes.push(...m[1]!.trim().split(/\s+/))
  return classes
}

test('F16(二次) 内层 TDesign .t-pagination 必须折行或起点对齐（不得 nowrap + flex-end 裁掉开头控件）', async () => {
  const { source } = scopedStyle(TABLE)
  const css = await compiledScopedCss(TABLE)
  const tagClasses = paginationTagClasses(source)
  const targetsPagination = cssRules(css).filter((rule) =>
    rule.selectors.some((sel) => {
      const deep = /:(?:deep|global)\([^)]*\.t-pagination(?![-\w])/.test(sel)
      const byTagClass = tagClasses.some((cls) => sel.includes(`.${cls}`))
      return deep || byTagClass
    }),
  )
  const reachable = targetsPagination.filter((rule) =>
    /flex-wrap:\s*wrap/.test(rule.body)
    || /justify-content:\s*(flex-start|start|center|left)/.test(rule.body)
    || /flex-direction:\s*column/.test(rule.body),
  )
  assert.ok(targetsPagination.length > 0,
    'F16(二次)：必须为内层 TDesign .t-pagination 写规则（:deep(.t-pagination) 或给 <t-pagination> 传 class）；只给 .user-table__pager 设 flex-wrap 对唯一子项 .t-pagination 不生效')
  assert.ok(reachable.length > 0,
    'F16(二次)：.t-pagination 规则必须允许折行（flex-wrap:wrap）或起点对齐（justify-content:flex-start/start/center/left）或纵向排列；TDesign 默认 flex-end + nowrap 会把开头控件（总条数/每页条数/上一页/第 1 页）溢出到左侧被裁且无法滚动到达')
})

// ---------------------------------------------------------------------------
// F17：:deep(.t-table__content) overflow:visible
// ---------------------------------------------------------------------------

test('F17 :deep(.t-table__content) overflow:visible 统一滚动归属（表头 sticky 有效）', async () => {
  const { style } = scopedStyle(TABLE)
  assert.match(style, /:deep\(\.t-table__content\)[^{]*\{[^}]*overflow:\s*visible/s,
    'F17：必须覆盖 TDesign 内部 .t-table__content 的 overflow:auto（统一由 .user-table__scroll 滚动）')
})

// ---------------------------------------------------------------------------
// F18：错误分支卸载后同键重试重建恢复 scrollTop
// ---------------------------------------------------------------------------

test('F18 错误分支卸载滚动容器后同键重试重建：恢复上次 scrollTop', async (t) => {
  const { vm } = mountRendered(t, {
    component: TABLE,
    components: { 't-table': tableStub, 't-pagination': defineComponent({ name: 'p', render: () => h('div', 'pg') }) },
    props: {
      items: [{ user_id: 'u1', email: 'a@b.test', username: 'a', role: 'viewer', status: 'active', created_at: '' }],
      total: 40, page: 1, pageSize: 20, loading: false, error: '',
      permissions: { changeRole: false, ban: false, unban: false, purge: false, transfer: false },
      currentUserId: 'u-owner', isSystemAdmin: false, ownerCount: 0, listKey: 'k1',
    },
    dependencies: {
      'vue-i18n': { useI18n: () => ({ t: (k: string) => k, locale: { value: 'zh-CN' } }) },
      './types': types,
      './userTableLabels': labels,
      './UserAccountCell.vue': cellStub,
      './UserMembershipsCell.vue': cellStub,
      './UserStatusCell.vue': cellStub,
      './UserActionsCell.vue': cellStub,
    },
  })
  await settle()
  const scrollOf = () => (vm as any).$.setupState.scrollRef
  const first = scrollOf()
  assert.ok(first, '初始应绑定滚动容器 ref')
  first.scrollTop = 520
  ;(vm as any).$.props.error = 'boom'
  await settle()
  assert.equal(scrollOf(), null, '错误分支卸载滚动容器')

  // 同键重试成功：父层 listKey 未变，模拟错误清除后表格分支重建。
  ;(vm as any).$.props.error = ''
  await settle()
  const rebuilt = scrollOf()
  assert.ok(rebuilt, '重试后重建滚动容器')
  assert.notEqual(rebuilt, first, '确认是重建的新元素')
  assert.equal(rebuilt.scrollTop, 520,
    'F18：同键重试重建滚动容器时不得丢掉之前的 scrollTop（应记录 lastScrollTop 或保持容器常驻）')
})

// ---------------------------------------------------------------------------
// F19：窄布局按容器宽度而非视口 @media 720
// ---------------------------------------------------------------------------

test('F19 窄布局判定基于容器宽度（ResizeObserver/container query），不是仅靠 @media max-width:720px', () => {
  const { source } = scopedStyle(SFC)
  const usesContainerWidth = /ResizeObserver/.test(source)
    || /container-type\s*:/.test(source)
    || /@container\b/.test(source)
    || /\.user-management--narrow/.test(source)
  assert.equal(usesContainerWidth, true,
    'F19：必须按容器/面板内容宽度切换窄布局（ResizeObserver 或 container query 或窄类），900px 视口下面板 <700px 时也要触发窄布局')
})

// ---------------------------------------------------------------------------
// F20：窄布局 role-directory 不设限高滚动
// ---------------------------------------------------------------------------

test('F20 窄布局 role-directory 不设限高滚动（max-height:none / overflow:visible），表格区是唯一纵向滚动', async () => {
  const { style } = scopedStyle(SFC)
  // 定位包含 role-directory 的窄布局规则块（可能是 @media 或窄类嵌套）。
  const narrowRe = /[^{}]*\.role-directory[^{]*\{([^}]*)\}/g
  const bodies: string[] = []
  let m: RegExpExecArray | null
  while ((m = narrowRe.exec(style))) bodies.push(m[1]!)
  assert.ok(bodies.length > 0, '必须存在 role-directory 规则')
  const narrowBodies = bodies.filter((body) => /width:\s*100%|flex-direction:\s*column|max-height/.test(body))
  assert.ok(narrowBodies.length > 0, '必须存在窄布局 role-directory 规则')
  for (const body of narrowBodies) {
    assert.doesNotMatch(body, /max-height:\s*40%/, 'F20：窄布局目录不得再设 max-height:40%')
  }
  const flattened = narrowBodies.join(' ')
  assert.match(flattened, /max-height:\s*none|overflow:\s*visible/,
    'F20：窄布局目录必须显式不限高滚动（max-height:none 或 overflow:visible）')
})

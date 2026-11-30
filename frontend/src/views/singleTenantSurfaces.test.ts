/**
 * T09 票级验收：空间入口隐藏 / 恢复（AC-2、T09 验收 1–2）。
 *
 * 覆盖 singleTenant=true 时：
 * - TenantSelector 根节点、TenantSwitchPanel、UserMenu 身份行/空间面板/
 *   空间设置/邀请铃、CreateTenantDialog、组织侧栏菜单、资源工具栏组织筛选、
 *   设置 tenant 分区、KB/Agent 分享面板与深链、成员页退出入口、引导页创建/
 *   邀请、列表同空间分组标题 全部不渲染/不可达；
 * 以及 singleTenant=false（或能力缺失）时全部恢复。
 *
 * 组件用仓库既有 vueFixture（真实 script setup + 依赖打桩）与模板编译渲染；
 * 轻量 computed/函数用 AST 抽取真实源码执行，避免只做静态 grep。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'
import { fixture } from '../test-utils/vueFixture.ts'

type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

// ---------------- 通用：模板编译 + vnode 树工具 ----------------

const resolvingVue = { ...vue, resolveComponent: (name: string) => ({ name }) }

function compileTemplate(file: URL, source: string) {
  const { descriptor } = parseSfc(source, { filename: file.pathname })
  assert.ok(descriptor.template, `${file.pathname} 应包含模板`)
  const { code } = compile(descriptor.template.content, {
    mode: 'function', prefixIdentifiers: true, filename: file.pathname,
  })
  return new Function('Vue', code)(resolvingVue) as (ctx: any, cache: unknown[]) => VNode
}

function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (Array.isArray(vnode)) { for (const item of vnode) flatten(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  let children: unknown = node.children
  if (typeof children === 'function' && children.length === 0) children = children()
  if (Array.isArray(children)) flatten(children, out)
  else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      if (typeof slot === 'function' && slot.length === 0) flatten(slot(), out)
    }
  }
  return out
}

function renderWith(vm: any, renderer: (ctx: any, cache: unknown[]) => VNode): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      const props = target.$props
      if (props && key in props) return props[key]
      return target[key]
    },
    set(target, key: string, value: unknown) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(renderer(ctx, [])) } finally { console.warn = originalWarn }
}

function hasClass(node: VNode, className: string): boolean {
  const value = node.props?.class
  const matches = (raw: unknown): boolean =>
    typeof raw === 'string' && raw.split(/\s+/).includes(className)
  if (Array.isArray(value)) return value.some(matches)
  if (value && typeof value === 'object') return (value as Record<string, boolean>)[className] === true
  return matches(value)
}

const classPresent = (nodes: VNode[], className: string) => nodes.some(n => hasClass(n, className))
const texts = (nodes: VNode[]) =>
  nodes.map(n => n.children).filter(c => typeof c === 'string') as string[]

// ---------------- 通用：从 SFC script 抽取真实声明执行 ----------------

function scriptText(file: URL) {
  const source = readFileSync(file, 'utf8')
  const matched = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)
  assert.ok(matched, `${file.pathname} 应有 script setup`)
  return matched[1]!
}

function extractDeclarations(file: URL, names: string[]): string {
  const ast = ts.createSourceFile('extract.ts', scriptText(file), ts.ScriptTarget.Latest, true)
  const chunks: string[] = []
  for (const name of names) {
    const statement = ast.statements.find(s => {
      if (ts.isVariableStatement(s)) {
        return s.declarationList.declarations.some(
          d => ts.isIdentifier(d.name) && d.name.text === name,
        )
      }
      return ts.isFunctionDeclaration(s) && s.name?.text === name
    })
    assert.ok(statement, `${file.pathname} 应定义 ${name}`)
    chunks.push(statement.getText(ast))
  }
  return ts.transpileModule(chunks.join('\n'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

function evaluate(file: URL, names: string[], expression: string, deps: Record<string, unknown>) {
  const code = `${extractDeclarations(file, names)}\nexports.__result = (${expression})`
  const exports: any = {}
  runInNewContext(code, { exports, console, ...deps })
  return exports.__result
}

const authWith = (singleTenant: boolean, extra: Record<string, unknown> = {}) => ({
  singleTenant,
  ...extra,
})

// ---------------- E1 TenantSelector ----------------

const TENANT_SELECTOR = new URL('../components/TenantSelector.vue', import.meta.url)
const TENANT_SELECTOR_SOURCE = readFileSync(TENANT_SELECTOR, 'utf8')
const renderTenantSelector = compileTemplate(TENANT_SELECTOR, TENANT_SELECTOR_SOURCE)

function selectorStore(singleTenant: boolean) {
  return vue.reactive({
    singleTenant,
    canCreateTenant: true,
    selectedTenantId: 1,
    selectedTenantName: 'A',
    tenant: { id: 1, name: 'A' },
    user: { tenant_id: 1 },
    memberships: [],
    setAllTenants() {},
    setSelectedTenant() {},
    refreshFromAuthMe: async () => true,
  })
}

async function mountTenantSelector(f: ReturnType<typeof fixture>, singleTenant: boolean) {
  const store = selectorStore(singleTenant)
  const { vm } = f.component(TENANT_SELECTOR, {
    '@/stores/auth': { useAuthStore: () => store },
    '@/api/tenant': {
      searchTenants: async () => ({ success: true, data: { items: [{ id: 1, name: 'A' }], total: 1 } }),
    },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { info() {}, error() {}, success() {} } },
    '@/utils/tenantSwitch': {
      navigateAfterTenantSwitch: () => {},
      persistLastActiveTenantPreference: async () => {},
      stashTenantSwitchToast: () => {},
    },
    '@/composables/useRoleLabel': { useRoleLabel: () => ({ formatRole: (v: string) => v }) },
  })
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  return { vm, store }
}

test('E1 TenantSelector：singleTenant=true 根节点不渲染；false 恢复', async t => {
  const f = fixture(t)
  const hidden = await mountTenantSelector(f, true)
  assert.equal(classPresent(renderWith(hidden.vm, renderTenantSelector), 'tenant-selector'), false)
  const shown = await mountTenantSelector(f, false)
  assert.equal(classPresent(renderWith(shown.vm, renderTenantSelector), 'tenant-selector'), true)
})

// ---------------- E2 TenantSwitchPanel ----------------

const SWITCH_PANEL = new URL('../components/TenantSwitchPanel.vue', import.meta.url)
const SWITCH_PANEL_SOURCE = readFileSync(SWITCH_PANEL, 'utf8')
const renderSwitchPanel = compileTemplate(SWITCH_PANEL, SWITCH_PANEL_SOURCE)

async function mountSwitchPanel(f: ReturnType<typeof fixture>, singleTenant: boolean) {
  const store = vue.reactive({
    singleTenant,
    canCreateTenant: true,
    selectedTenantName: 'A',
    tenant: { id: 1, name: 'A' },
    user: { tenant_id: 1 },
    memberships: [],
    currentTenantId: 1,
    effectiveTenantId: 1,
    setAllTenants() {},
    setSelectedTenant() {},
    refreshFromAuthMe: async () => true,
    hasRole: () => true,
  })
  const { vm } = f.component(SWITCH_PANEL, {
    '@/stores/auth': { useAuthStore: () => store },
    '@/api/tenant': {
      searchTenants: async () => ({ success: true, data: { items: [{ id: 1, name: 'A' }], total: 1 } }),
    },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { info() {}, error() {}, success() {} } },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: (v: string) => v, roleIcon: () => '' }),
      useHomeTenant: () => ({ homeTenantId: vue.ref(1), isHomeTenant: () => true }),
    },
    '@/utils/tenantSwitch': {
      navigateAfterTenantSwitch: () => {},
      persistLastActiveTenantPreference: async () => {},
      stashTenantSwitchToast: () => {},
    },
    '@/utils/zoom': {
      getRootZoom: () => 1,
      rectToCssPx: (v: number) => v,
      cssViewportSize: () => ({ width: 1200, height: 900 }),
    },
  }, { open: true, superAdmin: true, currentTenantId: 1 })
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  return { vm }
}

test('E2 TenantSwitchPanel：singleTenant=true 面板与创建入口不渲染；false 恢复', async t => {
  const f = fixture(t)
  const hidden = await mountSwitchPanel(f, true)
  const hiddenNodes = renderWith(hidden.vm, renderSwitchPanel)
  assert.equal(classPresent(hiddenNodes, 'tenant-switch-panel'), false)
  assert.equal(classPresent(hiddenNodes, 'tenant-submenu-create'), false)

  const shown = await mountSwitchPanel(f, false)
  const shownNodes = renderWith(shown.vm, renderSwitchPanel)
  assert.equal(classPresent(shownNodes, 'tenant-switch-panel'), true)
  assert.equal(classPresent(shownNodes, 'tenant-submenu-create'), true)
})

// ---------------- E3/E4 UserMenu ----------------

const USER_MENU = new URL('../components/UserMenu.vue', import.meta.url)
const USER_MENU_SOURCE = readFileSync(USER_MENU, 'utf8')
const renderUserMenu = compileTemplate(USER_MENU, USER_MENU_SOURCE)

function userMenuStore(singleTenant: boolean) {
  return {
    singleTenant,
    isLiteMode: false,
    canAccessAllTenants: true,
    isSystemAdmin: true,
    memberships: [{ tenant_id: 1 }, { tenant_id: 2 }],
    currentTenantRole: 'owner',
    currentTenantId: 1,
    effectiveTenantId: 1,
    selectedTenantName: 'A',
    tenant: { id: 1, name: 'A' },
    user: { id: 1, username: 'alice', email: 'a@example.com', avatar: '', tenant_id: 1 },
    canCreateTenant: true,
    hasRole: () => true,
    ensureAuthMe: async () => true,
    logout: () => {},
  }
}

async function mountUserMenu(f: ReturnType<typeof fixture>, singleTenant: boolean) {
  const store = userMenuStore(singleTenant)
  const uiStore = { sidebarCollapsed: false, openSettings() {} }
  const capabilitiesStore = { can: () => true }
  const { vm } = f.component(USER_MENU, {
    'vue-router': { useRouter: () => ({ push() {} }) },
    '@/stores/ui': { useUIStore: () => uiStore },
    '@/stores/auth': { useAuthStore: () => store },
    '@/stores/capabilities': { useCapabilitiesStore: () => capabilitiesStore },
    'tdesign-vue-next': { MessagePlugin: { info() {}, error() {}, success() {} } },
    '@/api/auth': { logout: async () => true },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: (v: string) => v, roleIcon: () => '' }),
    },
    '@/config/contextualGuides': { openNewUserGuide() {} },
    '@/config/settingsAccess': {
      SETTINGS_MANAGEMENT_SHORTCUT_MIN_ROLE: { models: 'owner', 'user-management': 'admin' },
    },
    '@/config/customerAccess': { isCustomerViewer: () => false },
  })
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  vm.menuVisible = true
  await vue.nextTick()
  return { vm }
}

test('E3 UserMenu：singleTenant=true 身份行/空间面板/空间设置不渲染；false 恢复', async t => {
  const f = fixture(t)
  const hidden = await mountUserMenu(f, true)
  assert.equal(hidden.vm.singleTenant, true)
  assert.equal(hidden.vm.showTenantIdentityLine, false, '身份行应隐藏')
  assert.equal(hidden.vm.showTenantSwitcher, false, '空间切换应关闭')
  const hiddenNodes = renderWith(hidden.vm, renderUserMenu)
  assert.equal(classPresent(hiddenNodes, 'user-tenant-name'), false, '首行不应出现空间名')
  assert.equal(classPresent(hiddenNodes, 'dropdown-tenant-panel'), false, '空间面板应隐藏')
  assert.equal(texts(hiddenNodes).includes('settings.workspaceSettings'), false, '「空间设置」菜单项应隐藏')

  const shown = await mountUserMenu(f, false)
  assert.equal(shown.vm.showTenantIdentityLine, true)
  assert.equal(shown.vm.showTenantSwitcher, true)
  const shownNodes = renderWith(shown.vm, renderUserMenu)
  assert.equal(classPresent(shownNodes, 'dropdown-tenant-panel'), true)
  assert.equal(texts(shownNodes).includes('settings.workspaceSettings'), true)
})

test('E4 UserMenu：singleTenant=true 跨空间邀请铃不渲染；false 恢复', async t => {
  const f = fixture(t)
  const named = (nodes: VNode[], name: string) =>
    nodes.some(n => typeof n.type === 'object' && n.type !== null && (n.type as any).name === name)

  const hidden = await mountUserMenu(f, true)
  assert.equal(named(renderWith(hidden.vm, renderUserMenu), 'GlobalInvitationBell'), false)

  const shown = await mountUserMenu(f, false)
  assert.equal(named(renderWith(shown.vm, renderUserMenu), 'GlobalInvitationBell'), true)
})

// ---------------- E5 CreateTenantDialog ----------------

const CREATE_DIALOG = new URL('../components/CreateTenantDialog.vue', import.meta.url)

async function mountCreateDialog(f: ReturnType<typeof fixture>, singleTenant: boolean, visible: boolean) {
  const store = { singleTenant, canCreateTenant: true }
  const { vm } = f.component(CREATE_DIALOG, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { info() {}, error() {}, success() {} } },
    '@/api/tenant': { createTenant: async () => ({ success: true, data: { id: 9 } }) },
    '@/stores/auth': { useAuthStore: () => store },
  }, { visible })
  await new Promise<void>(resolve => setImmediate(resolve))
  return { vm }
}

test('E5 CreateTenantDialog：单租户下即使 visible=true 也不显示；false 恢复', async t => {
  const f = fixture(t)
  const hidden = await mountCreateDialog(f, true, true)
  assert.equal(hidden.vm.dialogVisible, false)
  const shown = await mountCreateDialog(f, false, true)
  assert.equal(shown.vm.dialogVisible, true)
  const closed = await mountCreateDialog(f, false, false)
  assert.equal(closed.vm.dialogVisible, false)
})

// ---------------- E6 组织/共享空间侧栏菜单 ----------------

const MENU_SOURCE = readFileSync(new URL('../stores/menu.ts', import.meta.url), 'utf8')

function loadMenuStore(singleTenant: boolean, role: 'admin' | 'viewer') {
  const exports: any = {}
  const authStore = {
    singleTenant,
    isLiteMode: false,
    hasRole: (min: string) => role === 'admin' || min === 'viewer',
  }
  runInNewContext(ts.transpileModule(MENU_SOURCE, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports,
    console,
    require(name: string) {
      if (name === 'vue') return vue
      if (name === 'pinia') return { defineStore: (_id: string, setup: () => unknown) => () => setup() }
      if (name === '@/i18n') return { global: { t: (k: string) => k, locale: { value: 'zh-CN' } } }
      if (name === '@/stores/auth') return { useAuthStore: () => authStore }
      if (name === '@/stores/deploymentCapabilities') {
        return { useDeploymentCapabilitiesStore: () => ({ isSupported: () => true }) }
      }
      if (name === '@/config/customerAccess') {
        return { isCustomerMenuPath: () => true, isCustomerViewer: () => false }
      }
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })
  return exports.useMenuStore()
}

test('E6 组织/共享空间侧栏菜单：singleTenant=true 隐藏；false 且 admin 恢复', () => {
  const hidden = loadMenuStore(true, 'admin')
  assert.equal(hidden.visibleMenuArr.value.some((i: any) => i.path === 'organizations'), false)

  const shown = loadMenuStore(false, 'admin')
  assert.equal(shown.visibleMenuArr.value.some((i: any) => i.path === 'organizations'), true)

  // 既有门槛不回退：非 admin 仍看不到。
  const viewer = loadMenuStore(false, 'viewer')
  assert.equal(viewer.visibleMenuArr.value.some((i: any) => i.path === 'organizations'), false)
})

// ---------------- E7 设置 tenant 分区 ----------------

const SETTINGS = new URL('../views/settings/Settings.vue', import.meta.url)

test('E7 设置导航：singleTenant=true 隐藏 tenant 分区，用户管理保留；false 恢复', () => {
  const seen = (singleTenant: boolean, key: string) => {
    // evaluate 每次只认一个 __key，这里直接内联调用避免共享变量。
    return evaluate(SETTINGS, ['canSeeSection'], 'canSeeSection(' + JSON.stringify(key) + ')', {
      computed: vue.computed,
      ref: vue.ref,
      isCustomerViewer: () => false,
      isCustomerSettingsSection: () => false,
      capabilitiesStore: { can: (c: string) => c === 'user.view' },
      authStore: authWith(singleTenant, {
        isSystemAdmin: false,
        canAccessAllTenants: false,
        hasRole: () => true,
      }),
      isIntegrationSection: () => false,
      integrationTabFromSection: () => '',
      REMOVED_INTEGRATION_TABS: new Set(),
      SYSTEM_ADMIN_ONLY_INTEGRATION_TABS: new Set(),
      INTEGRATION_TAB_MIN_ROLE: {},
      SETTINGS_SECTION_CAPABILITY: {},
      deploymentCapabilities: { isSupported: () => true },
      SYSTEM_ADMIN_SECTIONS: new Set(),
      SETTINGS_SECTION_MIN_ROLE: {},
      skillSettingsSupported: () => true,
    })
  }
  assert.equal(seen(true, 'tenant'), false, '单租户下空间信息分区隐藏')
  assert.equal(seen(false, 'tenant'), true, '关闭后恢复')
  assert.equal(seen(true, 'user-management'), true, '用户管理仍保留')
  assert.equal(seen(true, 'members'), false, '旧 members 分区始终隐藏（Q31）')
  assert.equal(seen(true, 'general'), true)
})

// ---------------- E8 资源工具栏组织筛选 + mine 文案 ----------------

const RESOURCE_TOOLBAR = new URL('../components/ResourceListToolbar.vue', import.meta.url)
const RESOURCE_TOOLBAR_SOURCE = readFileSync(RESOURCE_TOOLBAR, 'utf8')
const renderToolbar = compileTemplate(RESOURCE_TOOLBAR, RESOURCE_TOOLBAR_SOURCE)

async function mountToolbar(f: ReturnType<typeof fixture>, singleTenant: boolean) {
  const fetchCalls: number[] = []
  const orgStore = {
    organizations: [{ id: 5, name: 'Org5' }],
    fetchOrganizations() { fetchCalls.push(1) },
  }
  const { vm } = f.component(RESOURCE_TOOLBAR, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/stores/organization': { useOrganizationStore: () => orgStore },
    '@/stores/auth': { useAuthStore: () => ({ singleTenant }) },
  }, { modelValue: 'all', query: '', countAll: 3, countMine: 1, countByOrg: { 5: 1 } })
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  return { vm, fetchCalls }
}

test('E8 资源工具栏：单租户隐藏组织筛选、不拉组织、mine 改「我创建的」；恢复反之', async t => {
  const f = fixture(t)
  const hidden = await mountToolbar(f, true)
  const hiddenNodes = renderWith(hidden.vm, renderToolbar)
  assert.equal(classPresent(hiddenNodes, 'space-filter'), false, '组织筛选下拉应隐藏')
  assert.equal(hidden.vm.spaceOptions.length, 1, '数据仍在，只隐藏 UI')
  assert.deepEqual(hidden.fetchCalls, [], '单租户下不应请求组织列表')
  const hiddenMine = hidden.vm.scopes.find((s: any) => s.value === 'mine')
  assert.equal(hiddenMine.label, 'knowledgeList.sections.mine')

  const shown = await mountToolbar(f, false)
  const shownNodes = renderWith(shown.vm, renderToolbar)
  assert.equal(classPresent(shownNodes, 'space-filter'), true)
  assert.equal(shown.fetchCalls.length, 1, '关闭时恢复拉取组织列表')
  const shownMine = shown.vm.scopes.find((s: any) => s.value === 'mine')
  assert.equal(shownMine.label, 'listSpaceSidebar.workspace')
})

// ---------------- E9 KB/Agent 分享面板入口与深链 ----------------

const AGENT_EDITOR = new URL('../views/agent/AgentEditorModal.vue', import.meta.url)
const KB_EDITOR = new URL('../views/knowledge/KnowledgeBaseEditorModal.vue', import.meta.url)

function resolveAgentSection(singleTenant: boolean, section: string) {
  return evaluate(AGENT_EDITOR, ['AGENT_EDITOR_SECTION_ALIASES', 'resolveEditorSection'],
    'resolveEditorSection(' + JSON.stringify(section) + ')',
    { authStore: authWith(singleTenant) })
}

function kbFocusSection(singleTenant: boolean, section: string) {
  return evaluate(KB_EDITOR, ['currentSection', 'onKbEditorFocusSection'],
    '(onKbEditorFocusSection({ detail: { section: ' + JSON.stringify(section) + ' } }), currentSection.value)',
    { ref: vue.ref, authStore: authWith(singleTenant) })
}

test('E9 KB/Agent 分享面板：单租户隐藏入口并把 share 深链停回基础设置；恢复反之', () => {
  assert.equal(resolveAgentSection(true, 'share'), 'basic')
  assert.equal(resolveAgentSection(false, 'share'), 'share')
  assert.equal(resolveAgentSection(true, 'basic'), 'basic')

  assert.equal(kbFocusSection(true, 'share'), 'basic')
  assert.equal(kbFocusSection(false, 'share'), 'share')
  assert.equal(kbFocusSection(true, 'datasource'), 'datasource')

  // 模板层：分享分区与侧栏入口都必须带 !authStore.singleTenant。
  assert.match(
    readFileSync(AGENT_EDITOR, 'utf8'),
    /v-if="editorMode === 'edit' && editorAgent\?\.id && !editorAgent\?\.is_builtin && !authStore\.singleTenant"/,
  )
  assert.match(
    readFileSync(AGENT_EDITOR, 'utf8'),
    /!authStore\.isLiteMode && !authStore\.singleTenant\) \{\s*items\.push\(\{ key: 'share'/,
  )
  assert.match(
    readFileSync(KB_EDITOR, 'utf8'),
    /v-if="editorMode === 'edit' && activeKbId && currentSection === 'share' && !authStore\.singleTenant"/,
  )
  assert.match(
    readFileSync(KB_EDITOR, 'utf8'),
    /!authStore\.isLiteMode && !authStore\.singleTenant\) \{\s*items\.push\(\{ key: 'share'/,
  )
})

// ---------------- E10 成员页退出空间入口 ----------------

const TENANT_INFO = new URL('../views/settings/TenantInfo.vue', import.meta.url)

function showLeaveDangerZone(singleTenant: boolean) {
  return evaluate(TENANT_INFO, ['showLeaveDangerZone'], 'showLeaveDangerZone.value', {
    computed: vue.computed,
    ref: vue.ref,
    authStore: authWith(singleTenant, { currentTenantId: 1 }),
    loading: vue.ref(false),
    error: vue.ref(''),
    tenantInfo: vue.ref({ id: 1 }),
    leaveGateReady: vue.ref(true),
    leaveGateLoading: vue.ref(false),
    currentTenantRole: vue.ref('owner'),
    activeTenantNumericId: vue.ref(1),
    canLeaveSpace: vue.ref(true),
  })
}

test('E10 成员页退出空间入口：单租户不渲染；关闭且条件满足时恢复', () => {
  assert.equal(showLeaveDangerZone(true), false)
  assert.equal(showLeaveDangerZone(false), true)
})

// ---------------- E11 引导页创建/邀请入口 ----------------

const ONBOARDING = new URL('../views/auth/WorkspaceOnboarding.vue', import.meta.url)
const ONBOARDING_SOURCE = readFileSync(ONBOARDING, 'utf8')

function onboardingSurfaces(singleTenant: boolean, canCreateTenant = true, accessRevoked = false) {
  return evaluate(ONBOARDING, ['surfaces'], 'surfaces.value', {
    computed: vue.computed,
    authStore: {
      singleTenant,
      canCreateTenant,
      accessRevoked,
    },
    resolveOnboardingSurfaces: (canCreate: boolean, revoked: boolean) => ({
      showCreate: canCreate,
      showInvitations: true,
      showAccessRevoked: revoked,
    }),
  })
}

test('E11 引导页：单租户关闭创建/邀请入口；false 恢复原分支', () => {
  const hidden = onboardingSurfaces(true, true, false)
  assert.equal(hidden.showCreate, false)
  assert.equal(hidden.showInvitations, false)
  assert.equal(hidden.showAccessRevoked, false)
  const shown = onboardingSurfaces(false, true, false)
  assert.equal(shown.showCreate, true)
  assert.equal(shown.showInvitations, true)
  assert.equal(shown.showAccessRevoked, false)
  // 模板层：创建/邀请弹窗挂载条件都带 !authStore.singleTenant。
  assert.match(ONBOARDING_SOURCE, /<CreateTenantDialog v-if="!surfaces\.showAccessRevoked && !authStore\.singleTenant"/)
  assert.match(ONBOARDING_SOURCE, /<MyInvitationsDialog v-if="!authStore\.singleTenant"/)
})

// ---------------- E12 列表同空间分组标题 ----------------

const KB_LIST = new URL('../views/knowledge/KnowledgeBaseList.vue', import.meta.url)
const AGENT_LIST = new URL('../views/agent/AgentList.vue', import.meta.url)

function tenantSectionLabel(file: URL, singleTenant: boolean, admin: boolean) {
  return evaluate(file, ['tenantSectionLabelKey'], 'tenantSectionLabelKey.value', {
    computed: vue.computed,
    authStore: authWith(singleTenant, { hasRole: (min: string) => admin || min === 'viewer' }),
  })
}

test('E12 KB/Agent 列表分组标题：单租户用 common.*，关闭恢复旧 key', () => {
  assert.equal(tenantSectionLabel(KB_LIST, true, true), 'common.otherMembers')
  assert.equal(tenantSectionLabel(KB_LIST, true, false), 'common.viewOnly')
  assert.equal(tenantSectionLabel(KB_LIST, false, true), 'knowledgeList.sections.tenantOthers')
  assert.equal(tenantSectionLabel(KB_LIST, false, false), 'knowledgeList.sections.tenantReadonly')

  assert.equal(tenantSectionLabel(AGENT_LIST, true, true), 'common.otherMembers')
  assert.equal(tenantSectionLabel(AGENT_LIST, true, false), 'common.viewOnly')
  assert.equal(tenantSectionLabel(AGENT_LIST, false, true), 'agent.sections.tenantOthers')
  assert.equal(tenantSectionLabel(AGENT_LIST, false, false), 'agent.sections.tenantReadonly')
})

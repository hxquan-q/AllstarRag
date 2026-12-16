/**
 * T09 票级验收：空间入口隐藏 / 恢复（E1–E6，A10 从
 * singleTenantSurfaces.test.ts 拆分，断言不变）。
 *
 * 覆盖 singleTenant=true 时 TenantSelector / TenantSwitchPanel / UserMenu /
 * CreateTenantDialog / 组织侧栏菜单的隐藏与恢复。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import { fixture } from '../test-utils/vueFixture.ts'
import {
  compileTemplate, renderWith, classPresent, texts, type VNode,
} from './singleTenantSurfaces.helpers.ts'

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

test('E4 UserMenu：singleTenant=true 仍渲染通知中心；false 同样渲染（A5 口径）', async t => {
  const f = fixture(t)
  const named = (nodes: VNode[], name: string) =>
    nodes.some(n => typeof n.type === 'object' && n.type !== null && (n.type as any).name === name)

  const hidden = await mountUserMenu(f, true)
  assert.equal(named(renderWith(hidden.vm, renderUserMenu), 'GlobalInvitationBell'), true,
    '单租户只过滤跨空间邀请，不得隐藏整个通知中心（自动化/审批/授权仍需提醒）')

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


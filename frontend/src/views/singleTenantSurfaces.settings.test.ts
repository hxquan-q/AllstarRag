/**
 * T09 票级验收：空间入口隐藏 / 恢复（E7–E12，A10 从
 * singleTenantSurfaces.test.ts 拆分，断言不变）。
 *
 * 覆盖设置 tenant 分区、资源工具栏、KB/Agent 分享面板、成员页退出入口、
 * 引导页创建/邀请、列表分组标题的隐藏与恢复。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { fixture } from '../test-utils/vueFixture.ts'
import {
  compileTemplate, renderWith, classPresent, evaluate, authWith, type VNode,
} from './singleTenantSurfaces.helpers.ts'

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

// P2 R8 C12-3（用户裁决）：单租户 mine 标签改为「本系统」口径（singleTenant.listScopeMine），
// 不再复用 knowledgeList.sections.mine（「我创建的」）。
test('E8 资源工具栏：单租户隐藏组织筛选、不拉组织、mine 改「本系统」；恢复反之', async t => {
  const f = fixture(t)
  const hidden = await mountToolbar(f, true)
  const hiddenNodes = renderWith(hidden.vm, renderToolbar)
  assert.equal(classPresent(hiddenNodes, 'space-filter'), false, '组织筛选下拉应隐藏')
  assert.equal(hidden.vm.spaceOptions.length, 1, '数据仍在，只隐藏 UI')
  assert.deepEqual(hidden.fetchCalls, [], '单租户下不应请求组织列表')
  const hiddenMine = hidden.vm.scopes.find((s: any) => s.value === 'mine')
  assert.equal(hiddenMine.label, 'singleTenant.listScopeMine')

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
      effectiveTenantId: null,
    },
    resolveOnboardingSurfaces: (canCreate: boolean, revoked: boolean) => ({
      showCreate: canCreate,
      showInvitations: true,
      showAccessRevoked: revoked,
    }),
  })
}

test('E11 引导页：单租户关闭创建入口但保留邀请入口（A11 引导接受）；false 恢复原分支', () => {
  // A11（P2 CP3 R2）：invited 受限会话被送到引导页，必须能从这里打开收件箱
  // 接受邀请；因此 singleTenant 只锁死「创建」，不再隐藏「查看邀请」。
  const hidden = onboardingSurfaces(true, true, false)
  assert.equal(hidden.showCreate, false)
  assert.equal(hidden.showInvitations, true, '单租户引导页必须保留邀请入口（A11）')
  assert.equal(hidden.showAccessRevoked, false)
  const shown = onboardingSurfaces(false, true, false)
  assert.equal(shown.showCreate, true)
  assert.equal(shown.showInvitations, true)
  assert.equal(shown.showAccessRevoked, false)
  // 模板层：创建入口仍带 !singleTenant；收件箱不得再被 !singleTenant 藏死。
  assert.match(ONBOARDING_SOURCE, /<CreateTenantDialog v-if="!surfaces\.showAccessRevoked && !authStore\.singleTenant"/)
  assert.doesNotMatch(ONBOARDING_SOURCE, /<MyInvitationsDialog v-if="!authStore\.singleTenant"/,
    'MyInvitationsDialog 不能继续以 !singleTenant 作为挂载条件（A11 引导接受入口）')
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

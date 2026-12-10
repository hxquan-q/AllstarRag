/**
 * T09 票级验收：主界面文案收口（AC-3，用户 2026-12-01 口径）。
 *
 * 断言：
 * - 6 个 locale 的 `singleTenant.*` 键集合一致、值非空、中文不带「空间」；
 *   zh-CN 关键值符合口径（主管理员 / 本系统 / 系统 / 交接）；
 * - 每个 `singleTenant.*` 键都在非 locale 源码中被引用；
 * - 旧 key 全部保留（关闭开关恢复原文案）；
 * - 角色名、资源徽标、用户管理（新增/邀请/封禁/交接/操作日志）、成员页辅助
 *   文案在 singleTenant=true 走新口径、false 走旧 key；
 * - 主界面源码不再把「本空间/空间拥有者」写死到单租户分支（由上面行为断言覆盖）。
 */
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import test, { type TestContext } from 'node:test'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'
import { fixture } from '../test-utils/vueFixture.ts'
import * as userTypes from '../views/user-management/types.ts'
import { roleLabel } from '../views/user-management/userTableLabels.ts'
import zhCN from './locales/zh-CN.ts'
import zhTW from './locales/zh-TW.ts'
import enUS from './locales/en-US.ts'
import jaJP from './locales/ja-JP.ts'
import koKR from './locales/ko-KR.ts'
import ruRU from './locales/ru-RU.ts'

const SRC_ROOT = fileURLToPath(new URL('../', import.meta.url))
const LOCALES: Record<string, any> = { 'zh-CN': zhCN, 'zh-TW': zhTW, 'en-US': enUS, 'ja-JP': jaJP, 'ko-KR': koKR, 'ru-RU': ruRU }

const flattenKeys = (value: unknown, prefix = ''): string[] => {
  if (value === null || typeof value !== 'object') return [prefix]
  return Object.entries(value as Record<string, unknown>)
    .flatMap(([k, v]) => flattenKeys(v, prefix ? `${prefix}.${k}` : k))
    .sort()
}
const getValue = (root: any, path: string): unknown =>
  path.split('.').reduce((node, key) => (node == null ? undefined : node[key]), root)

function collectSourceFiles(dir: string, out: string[] = []): string[] {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === 'node_modules' || entry.name === 'dist' || entry.name === 'e2e') continue
    const full = join(dir, entry.name)
    if (entry.isDirectory()) { collectSourceFiles(full, out); continue }
    if (/\.(ts|vue)$/.test(entry.name) && !/\.test\.ts$/.test(entry.name)) out.push(full)
  }
  return out
}

// ---------------- locale 矩阵 ----------------

test('C1/C7 六个 locale 的 singleTenant.* 键集合一致且值非空', () => {
  const expected = flattenKeys(zhCN.singleTenant)
  assert.ok(expected.length >= 20, `键数量异常：${expected.length}`)
  for (const [locale, bundle] of Object.entries(LOCALES)) {
    assert.deepEqual(flattenKeys(bundle.singleTenant), expected, `${locale} 键集合不一致`)
    for (const key of expected) {
      const value = getValue(bundle.singleTenant, key)
      assert.equal(typeof value, 'string', `${locale}.singleTenant.${key} 不是字符串`)
      assert.ok((value as string).trim().length > 0, `${locale}.singleTenant.${key} 为空`)
    }
  }
})

test('C1/C2/C6 zh-CN 关键文案符合「系统」口径', () => {
  assert.equal(zhCN.singleTenant.role.owner, '主管理员')
  assert.equal(zhCN.singleTenant.resourceOrigin.tenant, '本系统')
  assert.equal(zhCN.singleTenant.resourceOrigin.tenantTooltip, '本系统其他成员创建')
  assert.equal(zhCN.singleTenant.tenantMember.listTitle, '成员')
  assert.equal(zhCN.singleTenant.userManagement.transferAction, '交接主管理员')
  assert.match(zhCN.singleTenant.userManagement.banBody, /立即生效/, '封禁文案须说明立即生效')
  assert.match(zhCN.singleTenant.userManagement.banBody, /已登录的会话.*失效/, '封禁文案须说明已登录会话失效')
  assert.match(zhCN.singleTenant.userManagement.addUserCreated, /本系统/)
  assert.match(zhCN.singleTenant.tenantMember.sectionDescription, /本系统/)
  assert.match(zhCN.singleTenant.tenantMember.sectionDescription, /主管理员/)
})

test('C1/M-OWNER 单租户 owner 标签在 6 locale 都与「普通管理员」区分', () => {
  assert.equal(zhCN.singleTenant.role.owner, '主管理员')
  for (const [locale, bundle] of Object.entries(LOCALES)) {
    assert.equal(typeof bundle.singleTenant.role.owner, 'string', `${locale} 单租户 owner 标签应为字符串`)
    assert.notEqual(bundle.singleTenant.role.owner, bundle.userManagement.roles.admin,
      `${locale} 单租户 owner 标签不得与普通管理员同名`)
  }
})

test('C1 中文 singleTenant 文案不再出现「空间」字样（简体/繁体）', () => {
  for (const key of flattenKeys(zhCN.singleTenant)) {
    assert.equal((getValue(zhCN.singleTenant, key) as string).includes('空间'), false, `zh-CN.${key} 仍含「空间」`)
    assert.equal((getValue(zhTW.singleTenant, key) as string).includes('空間'), false, `zh-TW.${key} 仍含「空間」`)
  }
})

test('C8 每个 singleTenant.* 键都在非 locale 源码中被引用', () => {
  const files = collectSourceFiles(SRC_ROOT).filter(f => !f.includes(`${join('i18n', 'locales')}`))
  const corpus = files.map(f => readFileSync(f, 'utf8')).join('\n')
  for (const key of flattenKeys(zhCN.singleTenant)) {
    assert.ok(corpus.includes(`singleTenant.${key}`), `singleTenant.${key} 未被任何组件引用`)
  }
})

test('C9 旧 key 保留，关闭开关可恢复原文案', () => {
  assert.equal(zhCN.tenantMember.role.owner, '空间拥有者')
  assert.equal(zhCN.resourceOrigin.tenant, '本空间')
  assert.equal(zhCN.userManagement.roles.owner, '空间拥有者')
  assert.equal(zhCN.userManagement.actions.transfer, '交接空间')
  assert.equal(zhCN.tenantMember.listTitle, '空间成员')
  assert.equal(zhCN.knowledgeEditor.sidebar.share, '共享管理')
})

// ---------------- 真实组件/函数文案选择 ----------------

const T_MAP: Record<string, string> = {
  'singleTenant.role.owner': '主管理员',
  'userManagement.roles.owner': '空间拥有者',
  'userManagement.roles.admin': '普通管理员',
  'userManagement.roles.viewer': '游客',
  'tenantMember.role.owner': '空间拥有者',
  'tenantMember.role.admin': '普通管理员',
  'tenantMember.role.contributor': '贡献者',
  'tenantMember.role.viewer': '游客',
  'userManagement.addUser.createDesc': '加入本空间',
  'userManagement.addUser.inviteDesc': '邀请加入本空间',
  'singleTenant.userManagement.addUserCreateDesc': '创建并加入本系统',
  'singleTenant.userManagement.addUserInviteDesc': '邀请后加入本系统',
  'userManagement.invites.linksDesc': '自动加入本空间',
  'singleTenant.userManagement.inviteLinksDesc': '自动加入本系统',
  'userManagement.dialogs.transferAction': '交接空间',
  'userManagement.actions.transfer': '交接空间',
  'singleTenant.userManagement.transferAction': '交接主管理员',
  'userManagement.dialogs.transferTitle': '交接空间',
  'singleTenant.userManagement.transferTitle': '交接主管理员',
  'userManagement.dialogs.transferBody': '选择新的空间拥有者',
  'singleTenant.userManagement.transferBody': '选择新的主管理员。当前主管理员将变为普通管理员。',
  'userManagement.dialogs.transferTarget': '新的空间拥有者',
  'singleTenant.userManagement.transferTarget': '新的主管理员',
  'singleTenant.userManagement.transferTargetRequired': '请选择新的主管理员',
  'userManagement.dialogs.banBody': '若同时属于其他空间…',
  'singleTenant.userManagement.banBody': '该账号将无法登录。',
  'tenantMember.sectionDescription': '当前空间',
  'singleTenant.tenantMember.sectionDescription': '邀请成员加入本系统并分配角色。只有主管理员可以新增或移除成员。',
  'tenantMember.permissions.manageTenantConfig': '修改空间配置',
  'tenantMember.permissions.readAll': '查看空间内容',
  'singleTenant.tenantMember.manageTenantConfig': '修改系统配置',
  'singleTenant.tenantMember.readAll': '查看系统内容',
  'tenantMember.permissions.desc': '每个角色在当前空间内能做的事情',
  'singleTenant.tenantMember.permissionsDesc': '每个角色在当前系统内能做的事情',
  'tenantMember.remove.confirmBody': '从当前空间移除',
  'singleTenant.tenantMember.removeConfirmBody': '从当前系统移除',
  'tenantMember.create.success': '加入当前空间',
  'singleTenant.tenantMember.createSuccess': '加入当前系统',
  'tenantMember.audit.description': '当前空间的成员变更',
  'singleTenant.tenantMember.auditDescription': '当前系统的成员变更',
  'resourceOrigin.tenant': '本空间',
  'singleTenant.resourceOrigin.tenant': '本系统',
  'resourceOrigin.tenantTooltip': '本空间其他成员创建',
  'singleTenant.resourceOrigin.tenantTooltip': '本系统其他成员创建',
  'resourceOrigin.mine': '我的',
  'resourceOrigin.deletedUser': '已注销用户',
}
const tStub = (key: string, _params?: Record<string, unknown>) => T_MAP[key] ?? key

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
        return s.declarationList.declarations.some(d => ts.isIdentifier(d.name) && d.name.text === name)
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
  const exports: any = {}
  runInNewContext(`${extractDeclarations(file, names)}\nexports.__result = (${expression})`, {
    exports, console, ...deps,
  })
  return exports.__result
}

test('C3 用户表格角色名：singleTenant=true → 主管理员；false → 空间拥有者', () => {
  assert.equal(roleLabel('owner', tStub, true), '主管理员')
  assert.equal(roleLabel('owner', tStub, false), '空间拥有者')
  assert.equal(roleLabel('owner', tStub), '空间拥有者', '默认参数保持旧行为')
  assert.equal(roleLabel('admin', tStub, true), '普通管理员')
})

test('C3 useRoleLabel.formatRole 同口径（成员页/菜单）', () => {
  const source = readFileSync(new URL('../composables/useRoleLabel.ts', import.meta.url), 'utf8')
  const run = (singleTenant: boolean) => {
    const exports: any = {}
    runInNewContext(ts.transpileModule(source, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    }).outputText, {
      exports,
      console,
      require(name: string) {
        if (name === 'vue') return vue
        if (name === 'vue-i18n') return { useI18n: () => ({ t: tStub }) }
        if (name === '@/stores/auth') return { useAuthStore: () => ({ singleTenant }) }
        throw new Error(`Unexpected dependency: ${name}`)
      },
    })
    return exports.useRoleLabel().formatRole
  }
  assert.equal(run(true)('owner'), '主管理员')
  assert.equal(run(false)('owner'), '空间拥有者')
})

test('C2 资源徽标 tenant/creator 回退：true → 本系统，false → 本空间', async (t: TestContext) => {
  const BADGE = new URL('../components/ResourceOriginBadge.vue', import.meta.url)
  const f = fixture(t)
  const mount = async (singleTenant: boolean, variant: string) => {
    const { vm } = f.component(BADGE, {
      'tdesign-vue-next': { Icon: {} },
      'vue-i18n': { useI18n: () => ({ t: tStub }) },
      '@/stores/auth': { useAuthStore: () => ({ singleTenant, currentTenantName: '' }) },
    }, { variant })
    await new Promise<void>(resolve => setImmediate(resolve))
    return vm
  }

  const tenantOn = await mount(true, 'tenant')
  assert.equal(tenantOn.displayText, '本系统')
  assert.equal(tenantOn.tooltipText, '本系统其他成员创建')
  const tenantOff = await mount(false, 'tenant')
  assert.equal(tenantOff.displayText, '本空间')
  assert.equal(tenantOff.tooltipText, '本空间其他成员创建')

  const creatorOn = await mount(true, 'creator')
  assert.equal(creatorOn.displayText, '本系统')
  const creatorOff = await mount(false, 'creator')
  assert.equal(creatorOff.displayText, '本空间')
})

test('C4 新增账号说明：true → 加入本系统；false → 旧 key', () => {
  const FILE = new URL('../views/user-management/AddUserDialog.vue', import.meta.url)
  const description = (singleTenant: boolean, tab: string) => evaluate(
    FILE, ['description'], 'description.value', {
      computed: vue.computed,
      ref: vue.ref,
      t: tStub,
      props: { singleTenant },
      activeTab: vue.ref(tab),
    },
  )
  assert.equal(description(true, 'create'), '创建并加入本系统')
  assert.equal(description(true, 'invite'), '邀请后加入本系统')
  assert.equal(description(false, 'create'), '加入本空间')
  assert.equal(description(false, 'invite'), '邀请加入本空间')
})

test('C4 邀请链接说明：true → 本系统；false → 本空间', () => {
  const FILE = new URL('../views/user-management/InviteManagement.vue', import.meta.url)
  const labels = (singleTenant: boolean) => evaluate(
    FILE, ['roleLabels'], 'roleLabels.value', {
      computed: vue.computed,
      t: tStub,
      props: { singleTenant },
    },
  )
  assert.equal(labels(true).owner, '主管理员')
  assert.equal(labels(false).owner, '空间拥有者')
  const source = readFileSync(FILE, 'utf8')
  assert.match(source, /singleTenant\.userManagement\.inviteLinksDesc/)
  assert.match(source, /userManagement\.invites\.linksDesc/)
})

test('C3 操作日志角色名：true → 主管理员；false → 空间拥有者', () => {
  const FILE = new URL('../views/user-management/OperationLog.vue', import.meta.url)
  const label = (singleTenant: boolean, role: string) => evaluate(
    FILE, ['roleLabel'], `roleLabel(${JSON.stringify(role)})`, {
      t: tStub,
      props: { singleTenant },
    },
  )
  assert.equal(label(true, 'owner'), '主管理员')
  assert.equal(label(false, 'owner'), '空间拥有者')
  assert.equal(label(true, 'viewer'), '游客')
})

test('C5 封禁/交接弹窗与目标文案：true → 系统/主管理员；false → 旧 key', () => {
  const FILE = new URL('../views/user-management/UserActionDialogs.vue', import.meta.url)
  const read = (singleTenant: boolean, mode: string, expr: string) => evaluate(
    FILE, ['dialogTitle', 'dialogBody', 'transferTargetLabel'], expr, {
      computed: vue.computed,
      t: tStub,
      props: { singleTenant, mode },
    },
  )
  assert.equal(read(true, 'transfer', 'dialogTitle.value'), '交接主管理员')
  assert.equal(read(false, 'transfer', 'dialogTitle.value'), '交接空间')
  assert.equal(read(true, 'transfer', 'dialogBody.value'), '选择新的主管理员。当前主管理员将变为普通管理员。')
  assert.equal(read(false, 'transfer', 'dialogBody.value'), '选择新的空间拥有者')
  assert.equal(read(true, 'transfer', 'transferTargetLabel.value'), '新的主管理员')
  assert.equal(read(false, 'transfer', 'transferTargetLabel.value'), '新的空间拥有者')
  assert.equal(read(true, 'ban', 'dialogBody.value'), '该账号将无法登录。')
  assert.equal(read(false, 'ban', 'dialogBody.value'), '若同时属于其他空间…')
})

test('C5 交接动作名：true → 交接主管理员；false → 交接空间', () => {
  const FILE = new URL('../views/user-management/UserActionsCell.vue', import.meta.url)
  const label = (singleTenant: boolean) => evaluate(
    FILE, ['transferActionLabel'], 'transferActionLabel.value', {
      computed: vue.computed,
      props: { singleTenant, t: tStub },
    },
  )
  assert.equal(label(true), '交接主管理员')
  assert.equal(label(false), '交接空间')
})

test('C6 成员页说明/权限/移除/建号：true → 系统口径；false → 旧 key', () => {
  const FILE = new URL('../views/settings/TenantMembers.vue', import.meta.url)
  const run = (singleTenant: boolean) => {
    const exports: any = {}
    runInNewContext(`${extractDeclarations(FILE, ['tc', 'roleName', 'permissionLabel'])}
      exports.__r = {
        section: tc('singleTenant.tenantMember.sectionDescription', 'tenantMember.sectionDescription'),
        permissions: tc('singleTenant.tenantMember.permissionsDesc', 'tenantMember.permissions.desc'),
        owner: roleName('owner'),
        admin: roleName('admin'),
        manage: permissionLabel('manageTenantConfig'),
        readAll: permissionLabel('readAll'),
        other: permissionLabel('view'),
      }`, {
      exports,
      console,
      t: tStub,
      authStore: { singleTenant },
    })
    return exports.__r
  }
  const expectedOn = {
    section: '邀请成员加入本系统并分配角色。只有主管理员可以新增或移除成员。',
    permissions: '每个角色在当前系统内能做的事情',
    owner: '主管理员',
    admin: '普通管理员',
    manage: '修改系统配置',
    readAll: '查看系统内容',
    other: 'tenantMember.permissions.view',
  }
  const expectedOff = {
    section: '当前空间',
    permissions: '每个角色在当前空间内能做的事情',
    owner: '空间拥有者',
    admin: '普通管理员',
    manage: '修改空间配置',
    readAll: '查看空间内容',
    other: 'tenantMember.permissions.view',
  }
  const on = run(true)
  const off = run(false)
  for (const key of Object.keys(expectedOn) as Array<keyof typeof expectedOn>) {
    assert.equal(on[key], expectedOn[key], `singleTenant=true ${key}`)
    assert.equal(off[key], expectedOff[key], `singleTenant=false ${key}`)
  }
})

test('C3 用户管理目录 owner 标签按能力切换（静态接线，行为由 roleLabel/useRoleLabel 覆盖）', () => {
  const source = readFileSync(new URL('../views/user-management/useUserManagement.ts', import.meta.url), 'utf8')
  assert.match(source, /singleTenant\.value\s*\?\s*t\('singleTenant\.role\.owner'\)\s*:\s*t\('userManagement\.directory\.owner'\)/)
})

test('C10/C11 单租户分支不把旧「本空间/空间拥有者/分享到空间」写死；分享入口由 singleTenant 门控', () => {
  // 用户管理页：无权限提示与 scope 筛选均按 singleTenant 条件化。
  const userManagement = readFileSync(new URL('../views/user-management/UserManagement.vue', import.meta.url), 'utf8')
  assert.match(userManagement, /singleTenant\s*\?\s*t\('singleTenant\.userManagement\.noPermission'\)\s*:\s*t\('userManagement\.states\.noPermission'\)/)
  assert.match(userManagement, /:show-scope-filter="isSystemAdmin && !singleTenant"/)
  // 列表分组标题不再硬编码「本空间」。
  for (const file of ['../views/knowledge/KnowledgeBaseList.vue', '../views/agent/AgentList.vue']) {
    const source = readFileSync(new URL(file, import.meta.url), 'utf8')
    assert.match(source, /common\.otherMembers/)
    assert.match(source, /common\.viewOnly/)
  }
  // 分享面板由 singleTenant 门控（渲染行为见单租户入口用例 E9）。
  for (const file of ['../views/knowledge/KnowledgeBaseEditorModal.vue', '../views/agent/AgentEditorModal.vue']) {
    const source = readFileSync(new URL(file, import.meta.url), 'utf8')
    assert.match(source, /!authStore\.singleTenant/)
  }
})

// ---------------- P3 M-OWNER：owner 标签改为「主管理员」 ----------------

const USER_MANAGEMENT_SRC = new URL('../views/user-management/useUserManagement.ts', import.meta.url)

test('M-OWNER 交接文案 5 个键：中文含「主管理员」，不再出现「拥有者」', () => {
  const keys = ['transferAction', 'transferTitle', 'transferBody', 'transferTarget', 'transferTargetRequired'] as const
  for (const key of keys) {
    const value = getValue(zhCN.singleTenant.userManagement, key)
    assert.equal(typeof value, 'string', `zh-CN singleTenant.userManagement.${key} 应为字符串`)
    assert.ok((value as string).includes('主管理员'),
      `zh-CN singleTenant.userManagement.${key} 应含「主管理员」，实际=${value}`)
    assert.equal((value as string).includes('拥有者'), false,
      `zh-CN singleTenant.userManagement.${key} 不得再出现「拥有者」，实际=${value}`)
  }
  assert.match(zhCN.singleTenant.userManagement.transferBody, /当前主管理员将变为普通管理员/,
    '交接说明应写明当前主管理员将变为普通管理员')
})

test('M-OWNER 成员页说明：含「主管理员」，不再出现英文 Owner', () => {
  const description = zhCN.singleTenant.tenantMember.sectionDescription
  assert.ok(description.includes('主管理员'), `sectionDescription 应含「主管理员」，实际=${description}`)
  assert.equal(description.includes('Owner'), false, `sectionDescription 不得再出现英文 Owner，实际=${description}`)
})

test('M-OWNER 新增单租户 tooltip 键：6 locale 齐备，zh-CN 用「主管理员」', () => {
  const keys = ['ownerProtected', 'transferRequired', 'transferOwnerOnly'] as const
  for (const [locale, bundle] of Object.entries(LOCALES)) {
    for (const key of keys) {
      const value = getValue(bundle.singleTenant, `userManagement.tooltips.${key}`)
      assert.equal(typeof value, 'string',
        `${locale} 缺少 singleTenant.userManagement.tooltips.${key}`)
      assert.ok((value as string).trim().length > 0,
        `${locale} singleTenant.userManagement.tooltips.${key} 为空`)
    }
  }
  for (const key of keys) {
    const value = getValue(zhCN.singleTenant, `userManagement.tooltips.${key}`) as string
    assert.ok(value.includes('主管理员'),
      `zh-CN singleTenant.userManagement.tooltips.${key} 应含「主管理员」，实际=${value}`)
    assert.equal(value.includes('拥有者'), false,
      `zh-CN singleTenant.userManagement.tooltips.${key} 不得再出现「拥有者」，实际=${value}`)
  }
})

// 单租户 gate tooltip 映射：挂载真实组件，t 原样返回 key，观察 tooltip content。
type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

const USER_TABLE_FILE = new URL('../views/user-management/UserTable.vue', import.meta.url)
const USER_ACTION_CELL_FILE = new URL('../views/user-management/UserActionsCell.vue', import.meta.url)

// 手动渲染时没有组件实例，Vue 会把未注册标签解析成字符串元素；用带身份的
// 占位组件保留标签名，便于断言 tooltip 节点。
const resolvingVue = {
  ...vue,
  resolveComponent: (name: string) => ({ name }),
}

function renderSfcTemplate(file: URL) {
  const { descriptor } = parseSfc(readFileSync(file, 'utf8'), { filename: file.pathname })
  assert.ok(descriptor.template, `${file.pathname} 应有 template`)
  const { code } = compile(descriptor.template.content, {
    mode: 'function', prefixIdentifiers: true, filename: file.pathname,
  })
  return new Function('Vue', code)(resolvingVue) as (ctx: any, cache: unknown[]) => unknown
}

function flattenNodes(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (Array.isArray(vnode)) { for (const item of vnode) flattenNodes(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  let children: unknown = node.children
  if (typeof children === 'function' && children.length === 0) children = children()
  if (Array.isArray(children)) flattenNodes(children, out)
  else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      if (typeof slot === 'function' && slot.length === 0) flattenNodes(slot(), out)
    }
  }
  return out
}

function renderNodes(vm: any, render: (ctx: any, cache: unknown[]) => unknown): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      const props = (target as any).props ?? (target as any).$props
      if (props && key in props) return props[key]
      return target[key]
    },
    set(target, key: string, value: unknown) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flattenNodes(render(ctx, [])) } finally { console.warn = originalWarn }
}

const namedNode = (node: VNode, name: string) =>
  typeof node.type === 'object' && node.type !== null && (node.type as any).name === name

const FULL_PERMISSIONS = { changeRole: true, ban: true, unban: true, purge: true, transfer: true }

test('M-OWNER 单租户 owner 行角色 tooltip 映射到 singleTenant.transferRequired（行为）', (t) => {
  const f = fixture(t)
  const ownerRow = {
    user_id: 'u-owner-target', email: 'owner@example.com', username: 'owner',
    role: 'owner', status: 'active', created_at: '',
  }
  const { vm } = f.component(USER_TABLE_FILE, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh-CN' } }) },
    './types': userTypes,
  }, {
    items: [ownerRow], total: 1, page: 1, pageSize: 20, loading: false, error: '',
    permissions: FULL_PERMISSIONS, currentUserId: 'u-self', isSystemAdmin: false,
    ownerCount: 2, scope: 'current', singleTenant: true,
  })
  const nodes = renderNodes(vm, renderSfcTemplate(USER_TABLE_FILE))
  const table = nodes.find(node => namedNode(node, 't-table'))
  assert.ok(table, 'UserTable 应渲染 t-table')
  const slots = table.children as Record<string, (scope: any) => unknown>
  assert.equal(typeof slots.role, 'function', 't-table 应提供 role 插槽')
  const roleNodes = flattenNodes(slots.role({ row: ownerRow }))
  const tooltip = roleNodes.find(node => namedNode(node, 't-tooltip'))
  assert.equal(tooltip?.props?.content, 'singleTenant.userManagement.tooltips.transferRequired',
    '单租户 owner 角色 tooltip 应使用 singleTenant 文案键')
})

test('M-OWNER 单租户 owner 行状态 tooltip 映射到 singleTenant.ownerProtected（行为）', (t) => {
  const f = fixture(t)
  const ownerRow = {
    user_id: 'u-owner-target', email: 'owner@example.com', username: 'owner',
    role: 'owner', status: 'active', created_at: '',
  }
  const { vm } = f.component(USER_ACTION_CELL_FILE, {
    './types': userTypes,
    './SwitchSpaceButton.vue': { default: { name: 'SwitchSpaceButton' } },
  }, {
    row: ownerRow, currentUserId: 'u-self', isSystemAdmin: false,
    permissions: FULL_PERMISSIONS, ownerCount: 2, canResetPassword: false,
    scope: 'current', t: (key: string) => key, singleTenant: true,
  })
  const nodes = renderNodes(vm, renderSfcTemplate(USER_ACTION_CELL_FILE))
  const tooltip = nodes.find(node => namedNode(node, 't-tooltip'))
  assert.equal(tooltip?.props?.content, 'singleTenant.userManagement.tooltips.ownerProtected',
    '单租户 owner 状态 tooltip 应使用 singleTenant 文案键')
})

test('M-OWNER 三个 gate tooltip 键都有单租户映射来源（静态断言）', () => {
  const files = collectSourceFiles(SRC_ROOT).filter(f => !f.includes(`${join('i18n', 'locales')}`))
  const corpus = files.map(f => readFileSync(f, 'utf8')).join('\n')
  for (const key of ['ownerProtected', 'transferRequired', 'transferOwnerOnly']) {
    assert.ok(corpus.includes(`singleTenant.userManagement.tooltips.${key}`),
      `singleTenant.userManagement.tooltips.${key} 未被任何非 locale 源码引用（gate 未映射）`)
  }
})

test('M-OWNER 目录筛选：owner=主管理员、admin=普通管理员，两个标签不同', () => {
  assert.equal(zhCN.singleTenant.role.owner, '主管理员')
  assert.equal(zhCN.userManagement.directory.admin, '普通管理员')
  assert.notEqual(zhCN.singleTenant.role.owner, zhCN.userManagement.directory.admin)
  const source = readFileSync(USER_MANAGEMENT_SRC, 'utf8')
  // owner 项走 singleTenant.role.owner，admin 项仍走 userManagement.directory.admin。
  assert.match(source, /singleTenant\.value\s*\?\s*t\('singleTenant\.role\.owner'\)\s*:\s*t\('userManagement\.directory\.owner'\)/)
  assert.match(source, /key:\s*'admin',\s*label:\s*t\('userManagement\.directory\.admin'\)/)
})

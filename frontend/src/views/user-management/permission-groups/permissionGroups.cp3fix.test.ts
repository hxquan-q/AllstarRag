/**
 * admin-ui-fixes CP3 修复轮红阶段（fix_round=1）：
 * - F21：PermissionGroupEditor visible prop 必填、无默认值（测试替身已统一传 visible:true）。
 * - F22：PermissionGroupsTab onEditorSaved 必填 payload，仅 payload.ok && payload.close 关闭。
 * - F9：绑定保存 PUT 在途禁用「管理成员」；成员弹窗打开时保存成功不关闭外层（close=false）。
 * - F10：窄屏规则：.pg-editor__muted 可断行、ResourceMultiSelect 标签 max-width:100%。
 * - F11：保存中窗口 capture 监听拦截 Escape（preventDefault + stopImmediatePropagation），保存结束移除。
 *
 * 只写测试、不改生产实现；当前全部按缺陷现状预期红，待 ② 修复后转绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import {
  EDITOR, EDITOR_RENDER, RESOURCE, TAB,
  deptGroup, find, findAll, i18n, makeApi, mountTab, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const less = createRequire(import.meta.url)('less') as {
  render(source: string): Promise<{ css: string }>
}

const simpleMessage = () => ({
  MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
})

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => { resolve = res })
  return { promise, resolve }
}

async function scopedCss(file: URL) {
  const source = readFileSync(file, 'utf8')
  const { descriptor } = parse(source, { filename: file.pathname })
  const style = descriptor.styles.find((item) => item.scoped)
  assert.ok(style, `${file.pathname} 必须有 scoped 样式`)
  const body = style!.content.replace(/^\s*@import\b.*$/gm, '')
  return (await less.render(body)).css.replace(/\/\*[\s\S]*?\*\//g, ' ').replace(/\s+/g, ' ')
}

function ruleBody(css: string, selector: string): string | undefined {
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  const norm = (text: string) => text.replace(/\s+/g, ' ').trim()
  let match: RegExpExecArray | null
  while ((match = ruleRe.exec(css))) {
    const selectors = match[1]!.split(',').map(norm)
    if (selectors.some((item) => item === norm(selector) || item.endsWith(' ' + norm(selector)))) {
      return match[2]!.trim()
    }
  }
  return undefined
}

// ---------------------------------------------------------------------------
// F21：visible prop 契约（测试替身/旧测试已全部补传 visible: true）
// ---------------------------------------------------------------------------

test('F21 契约 PermissionGroupEditor visible 必填且不得有默认值（生产唯一调用方显式传）', () => {
  const source = readFileSync(EDITOR, 'utf8')
  const { descriptor } = parse(source, { filename: 'PermissionGroupEditor.vue' })
  const script = compileScript(descriptor, { id: 'f21-contract' }).content
  const propsBlock = script.match(/props:\s*\{([\s\S]*?)\n\s*\},/)
  assert.ok(propsBlock, '编译产物必须含 props 定义')
  const visible = propsBlock![1]!.match(/visible:\s*\{([^}]*)\}/)
  assert.ok(visible, 'visible 必须在 props 定义内')
  assert.match(visible![1]!, /required:\s*true/, 'visible 必须 required: true（不得靠可选 prop 兼容旧单测）')
  assert.doesNotMatch(visible![1]!, /default\s*:/, 'visible 不得保留 default 回落')
  assert.doesNotMatch(source, /withDefaults\(\s*defineProps[\s\S]*visible\s*:\s*true/, '不得再给 visible 默认 true')
})

test('F21 既有测试适配：编辑器挂载均显式传 visible（样例行为验证）', async (t) => {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': {},
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }], knowledgeBaseOptions: [],
  })
  await flush()
  assert.equal((vm as any).$.props.visible, true)
})

// ---------------------------------------------------------------------------
// F22：onEditorSaved payload 必填 + 仅 ok && close 关闭
// ---------------------------------------------------------------------------

test('F22 契约 onEditorSaved 必填 payload，仅 payload.ok && payload.close 才关闭弹窗', async (t) => {
  const tabSource = readFileSync(TAB, 'utf8')
  assert.doesNotMatch(tabSource, /onEditorSaved\(\s*\w+\s*\?/, 'onEditorSaved 的 payload 参数必须必填')
  assert.doesNotMatch(tabSource, /payload\?\.(ok|close)/, '不得用 payload 可选链回落')
  assert.doesNotMatch(tabSource, /payload\.close\s*!==\s*false/, '不得把缺省 close 当作可关闭')

  const { api } = makeApi()
  const { vm } = await mountTab(t, api)
  vm.selectGroup(deptGroup)
  await flush()

  await vm.onEditorSaved({ ok: false, close: true, remainingDirty: false, group_id: 'g-dept' })
  assert.equal(vm.editorVisible, true, 'ok=false 时即使 close=true 也不得关闭')
  await vm.onEditorSaved({ ok: true, close: false, remainingDirty: true, group_id: 'g-dept' })
  assert.equal(vm.editorVisible, true, 'close=false 时不得关闭（保持弹窗与草稿）')
  await vm.onEditorSaved({ ok: true, close: true, remainingDirty: false, group_id: 'g-dept' })
  assert.equal(vm.editorVisible, false, '仅 ok && close 时关闭')

  // 无 payload 调用不得视为成功关闭（必填签名下可抛错，但不得关闭）。
  vm.selectGroup(deptGroup)
  await flush()
  try {
    await vm.onEditorSaved(undefined as unknown as { ok: boolean; close: boolean })
  } catch {
    // 必填参数缺失抛错可接受
  }
  assert.equal(vm.editorVisible, true, 'payload 缺失不得被视为成功关闭')
})

// ---------------------------------------------------------------------------
// F9：保存中禁用「管理成员」；成员弹窗打开时保存成功不关闭外层
// ---------------------------------------------------------------------------

function editorFixture(t: Parameters<typeof fixture>[0], api: any, saved: any[]) {
  const f = fixture(t)
  const { vm } = f.component(EDITOR, {
    'vue-i18n': i18n(),
    'tdesign-vue-next': simpleMessage(),
    '@/api/system/permissionGroups': api,
    './permissionGroupErrors': { resolvePermissionGroupError: () => 'resolved' },
  }, {
    group: deptGroup, tenantId: 7, visible: true,
    agentOptions: [{ id: 'a1', label: 'A1' }, { id: 'a2', label: 'A2' }],
    knowledgeBaseOptions: [{ id: 'kb1', label: 'KB1' }],
    onSaved: (payload: any) => saved.push(payload),
  })
  return { f, vm: vm as any }
}

test('F9 绑定保存 PUT 在途时「管理成员」按钮 disabled', async (t) => {
  const put = deferred<any>()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => put.promise,
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { vm } = editorFixture(t, api, saved)
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = vm.saveBindings()
  await flush()
  assert.equal(vm.saving, true)

  const nodes = renderFrom(EDITOR_RENDER, vm)
  const manage = findAll(nodes, 't-button').find((node) =>
    texts(node).includes('userManagement.permissionGroups.members.manage'))
  assert.ok(manage, '部门组弹窗必须有管理成员入口')
  assert.equal(manage!.props!.disabled, true, '绑定保存在途必须禁用「管理成员」按钮（避免打开成员弹窗后被卸载丢草稿）')

  put.resolve({})
  await saving
  await flush()
})

test('F9 成员弹窗打开时绑定保存成功：emit saved close=false（不自动关闭外层弹窗）', async (t) => {
  const put = deferred<any>()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => put.promise,
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { vm } = editorFixture(t, api, saved)
  await flush()
  vm.memberDialogVisible = true
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = vm.saveBindings()
  await flush()
  put.resolve({})
  await saving
  await flush()

  assert.equal(saved.length, 1)
  assert.equal(saved[0].ok, true, '绑定 PUT 成功 ok=true')
  assert.equal(saved[0].close, false, '成员弹窗仍打开时不得自动关闭外层绑定弹窗（保留成员草稿）')
})

// ---------------------------------------------------------------------------
// F10：窄屏弹窗规则（部门键可断行、资源标签不撑破）
// ---------------------------------------------------------------------------

test('F10 窄屏规则：.pg-editor__muted 允许断行（word-break/overflow-wrap）', async () => {
  const css = await scopedCss(EDITOR)
  const muted = ruleBody(css, '.pg-editor__muted')
  assert.ok(muted, '.pg-editor__muted 规则必须存在')
  assert.match(muted!, /word-break:\s*(break-all|break-word)|overflow-wrap:\s*(anywhere|break-word)/,
    '部门键长串必须可断行（word-break/overflow-wrap），避免窄弹窗横向溢出')
})

test('F10 窄屏规则：ResourceMultiSelect 标签 max-width:100% 不撑破容器', async () => {
  const css = await scopedCss(RESOURCE)
  const label = ruleBody(css, '.pg-resource__label')
  assert.ok(label, '.pg-resource__label 规则必须存在')
  assert.match(label!, /max-width:\s*100%/, '资源标签最大宽度必须是容器 100%（不得固定 380px）')
})

test('F11 死样式清理：.pg-editor__footer 已无模板引用，必须删除规则块', () => {
  const { descriptor } = parse(readFileSync(EDITOR, 'utf8'), { filename: 'PermissionGroupEditor.vue' })
  const template = descriptor.template?.content ?? ''
  assert.equal(/pg-editor__footer/.test(template), false, '模板已无 pg-editor__footer 元素')
  const scoped = descriptor.styles.find((item) => item.scoped)?.content ?? ''
  assert.equal(/\.pg-editor__footer\s*\{/.test(scoped), false,
    'F11：模板已删内联 footer，scoped 不得保留 .pg-editor__footer 死样式')
})

// ---------------------------------------------------------------------------
// F11：保存中捕获拦截 Escape
// ---------------------------------------------------------------------------

test('F11 保存中 window Escape 被捕获拦截（preventDefault + stopImmediatePropagation），保存结束后移除', async (t) => {
  const put = deferred<any>()
  const saved: any[] = []
  const api = {
    replacePermissionGroupAgents: async () => put.promise,
    replacePermissionGroupKnowledgeBases: async () => ({}),
    replacePermissionGroupMembers: async () => ({}),
  }
  const { f, vm } = editorFixture(t, api, saved)
  await flush()
  vm.localAgentIds = ['a1', 'a2']
  await flush()
  const saving = vm.saveBindings()
  await flush()
  assert.equal(vm.saving, true)

  const seen: string[] = []
  const probe = () => { seen.push('probe') }
  f.window.addEventListener('keydown', probe, true)
  const makeEscape = () => {
    const event = new Event('keydown', { cancelable: true })
    Object.defineProperty(event, 'key', { value: 'Escape' })
    Object.defineProperty(event, 'code', { value: 'Escape' })
    return event
  }

  const during = makeEscape()
  f.window.dispatchEvent(during)
  assert.equal(during.defaultPrevented, true, '保存中 Esc 必须被捕获并 preventDefault（不能让设置弹窗卸载编辑器）')
  assert.deepEqual(seen, [], '保存中 Esc 必须 stopImmediatePropagation，后续 window 监听不得收到')

  put.resolve({})
  await saving
  await flush()
  assert.equal(vm.saving, false)

  const after = makeEscape()
  f.window.dispatchEvent(after)
  assert.equal(after.defaultPrevented, false, '保存结束后不得继续吞 Esc')
  assert.deepEqual(seen, ['probe'], '保存结束后监听必须移除')
  f.window.removeEventListener('keydown', probe, true)
})

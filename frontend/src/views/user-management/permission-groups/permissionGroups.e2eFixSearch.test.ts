/**
 * P3 E2E 收尾红阶段：权限组列表搜索框。
 *
 * 用户 E2E 反馈（2026-12-09）：权限组列表要能按组名/部门键过滤，无匹配时给出
 * 与「暂无权限组」不同的空态，清空关键字后恢复全部组。
 *
 * 测试契约（当前尚未实现，预期红）：
 * - `PermissionGroupsTab` 自身模板渲染一个 `t-input`，通过 v-model 驱动关键字；
 * - 过滤同时匹配组名与 `department_key`；
 * - 无匹配时渲染的空态 description 不得复用 `userManagement.permissionGroups.empty`；
 * - 清空后恢复全部组。
 *
 * 说明：只驱动 Tab 模板自己的输入框；列表/编辑/个人例外等子组件内部的输入框
 * 不在本用例范围内（子组件 vnode 不会出现在 TAB_RENDER 的展开结果里）。
 * i18n 桩把 key 原样返回，因此空态断言匹配 key 中的语义关键词，不锁具体 key 名。
 */
import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { flush } from '../../../test-utils/vueFixture.ts'
import {
  TAB_RENDER, find, makeApi, mountTab, renderFrom, texts,
} from './permissionGroupsTestKit.ts'

const ALL_NAMES = ['全员', '人力资源部', '交付中心']

const GROUPS = [
  {
    id: 'g-all', name: '全员', department_key: '', is_all_members: true,
    member_count: 10, member_ids: [], agent_ids: [], knowledge_base_ids: [],
  },
  {
    id: 'g-hr', name: '人力资源部', department_key: '人力资源部', is_all_members: false,
    member_count: 2, member_ids: [], agent_ids: [], knowledge_base_ids: [],
  },
  {
    id: 'g-delivery', name: '交付中心', department_key: '交付中心', is_all_members: false,
    member_count: 3, member_ids: [], agent_ids: [], knowledge_base_ids: [],
  },
]

const STANDARD_EMPTY = 'userManagement.permissionGroups.empty'
const SEARCH_SEMANTIC = /search|filter|keyword|match|empty|搜索|筛选|无匹配/i

/** 找到 Tab 模板自己的搜索输入；当前无搜索框时应给出明确失败信息。 */
function searchInput(vm: any) {
  const nodes = renderFrom(TAB_RENDER, vm)
  const inputs = nodes.filter((node) => node.type === 't-input')
  assert.ok(inputs.length > 0,
    '权限组列表应有搜索框：PermissionGroupsTab 模板中未找到 t-input（P3 E2E 收尾）')
  if (inputs.length === 1) return inputs[0]!
  const matched = inputs.find((node) => {
    const placeholder = node.props?.placeholder
    return typeof placeholder === 'string' && SEARCH_SEMANTIC.test(placeholder)
  })
  assert.ok(matched,
    `无法区分搜索框：t-input placeholder = ${inputs.map((node) => String(node.props?.placeholder)).join(', ')}`)
  return matched!
}

function updateKeyword(vm: any, value: string) {
  const input = searchInput(vm)
  const update = input.props?.['onUpdate:modelValue'] ?? input.props?.onUpdateModelValue
  assert.equal(typeof update, 'function', '搜索框必须通过 v-model 关联关键字状态')
  update(value)
  return flush()
}

async function clearKeyword(vm: any) {
  const input = searchInput(vm)
  const onClear = input.props?.onClear
  if (typeof onClear === 'function') onClear()
  await updateKeyword(vm, '')
}

async function mountSearchTab(t: TestContext) {
  const { api } = makeApi({ listPermissionGroups: async () => GROUPS })
  const { vm } = await mountTab(t, api)
  return vm
}

function listedNames(vm: any): string[] | null {
  const list = find(renderFrom(TAB_RENDER, vm), 'PermissionGroupList')
  if (!list) return null
  const groups = (list.props?.groups ?? []) as Array<{ name: string }>
  return groups.map((group) => group.name)
}

/** 空态节点的 description 与可见文本，用于区分「无匹配」和「暂无权限组」。 */
function emptyStates(vm: any): string[] {
  return renderFrom(TAB_RENDER, vm)
    .filter((node) => node.type === 't-empty')
    .flatMap((node) => [String(node.props?.description ?? ''), ...texts(node)])
}

test('E2E-S1 输入「人力」：列表只剩人力资源部', async (t) => {
  const vm = await mountSearchTab(t)
  assert.deepEqual(listedNames(vm), ALL_NAMES, '挂载后应显示全部组')

  await updateKeyword(vm, '人力')
  assert.deepEqual(listedNames(vm), ['人力资源部'])
})

test('E2E-S2 输入「交付」：按部门键匹配只剩交付中心', async (t) => {
  const vm = await mountSearchTab(t)
  await updateKeyword(vm, '交付')
  assert.deepEqual(listedNames(vm), ['交付中心'])
})

test('E2E-S3 输入不存在的词：出现与「暂无权限组」不同的无匹配空态', async (t) => {
  const vm = await mountSearchTab(t)
  await updateKeyword(vm, 'zzz-不存在的组')

  const names = listedNames(vm)
  assert.ok(names === null || names.length === 0, '无匹配时不得继续显示组')
  const states = emptyStates(vm)
  assert.ok(states.length > 0, '无匹配时应显示空态')
  assert.ok(states.some((text) => text !== '' && text !== STANDARD_EMPTY), '无匹配空态不能复用「暂无权限组」文案')
  assert.ok(states.some((text) => text !== STANDARD_EMPTY && SEARCH_SEMANTIC.test(text)),
    `无匹配空态应带搜索/匹配语义，实际：${states.join(' / ')}`)
})

test('E2E-S4 清空关键字：恢复三组', async (t) => {
  const vm = await mountSearchTab(t)
  await updateKeyword(vm, 'zzz-不存在的组')
  assert.ok((listedNames(vm) ?? []).length === 0, '清空前应无匹配')

  await clearKeyword(vm)
  assert.deepEqual(listedNames(vm), ALL_NAMES)
})

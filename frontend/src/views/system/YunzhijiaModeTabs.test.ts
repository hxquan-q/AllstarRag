/**
 * T11 票级验收：异常表的 kind 筛选（YunzhijiaModeTabs）。
 *
 * 覆盖：默认「全部」展示所有异常；选 unknown_department 只剩该类；
 * 选回「全部」恢复；空部门员工在异常清单中可见。只新增测试文件，不改实现。
 */
import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { h } from 'vue'

import { findByTag, mountRendered, settle, textOf, type T46Node } from '../user-management/t46SfcMount.ts'

const MODE_TABS = new URL('./YunzhijiaModeTabs.vue', import.meta.url)
const NS = 'system.globalSettings.yunzhijiaSync'

const TABLE_STUB = {
  name: 'TableStub',
  props: {
    data: { type: Array, default: () => [] },
    pagination: { type: [Object, Boolean], default: undefined },
  },
  render(this: any) {
    const slots = this.$slots as Record<string, (props: { row: unknown; index: number }) => unknown>
    const cellSlots = Object.keys(slots).filter(
      (name) => name !== 'default' && typeof slots[name] === 'function',
    )
    const rows = (this.data as unknown[]).map((row, index) =>
      h(
        'tr-stub',
        cellSlots.map((name) =>
          h('td-stub', { slotName: name }, slots[name]!({ row, index }) as any),
        ),
      ),
    )
    return h('table-stub', { pagination: this.pagination }, rows)
  },
}

function makeI18n() {
  return {
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}|${JSON.stringify(params)}` : key,
      te: () => true,
      locale: { value: 'zh-CN' },
    }),
  }
}

const ANOMALIES = [
  {
    kind: 'unknown_department',
    open_id: 'oid-empty-1',
    name: '空部门员工一',
    detail: '已归入默认系统',
  },
  {
    kind: 'duplicate_name',
    open_id: 'oid-dup',
    name: '同名员工',
    detail: '同名 2 人',
  },
  {
    kind: 'unknown_department',
    open_id: 'oid-empty-2',
    name: '空部门员工二',
    detail: '已归入默认系统',
  },
]

function mountTabs(t: TestContext) {
  return mountRendered(t, {
    component: MODE_TABS,
    components: { 't-table': TABLE_STUB },
    dependencies: { 'vue-i18n': makeI18n() },
    props: {
      modelValue: 'anomalies',
      anomalies: ANOMALIES,
      blocked: [],
      userNames: {},
      busy: false,
      unblockingOpenId: null,
    },
  })
}

function cellTexts(root: T46Node, slotName: string): string[] {
  return findByTag(root, 'td-stub')
    .filter((node) => node.props.slotName === slotName)
    .map((node) => textOf(node))
}

function kindCells(root: T46Node): string[] {
  return cellTexts(root, 'kind')
}

function nameCells(root: T46Node): string[] {
  return cellTexts(root, 'name')
}

async function setKindFilter(root: T46Node, value: string): Promise<void> {
  const select = findByTag(root, 't-select')[0]
  assert.ok(select, 'kind 筛选下拉必须存在')
  const handler = select!.props['onUpdate:modelValue'] as ((next: string) => unknown) | undefined
  assert.equal(typeof handler, 'function', '下拉必须有 v-model 更新处理器')
  await handler!(value)
  await settle(4)
}

test('kind filter narrows to unknown_department and "all" restores every row', async (t) => {
  const { root } = mountTabs(t)
  await settle()

  assert.equal(kindCells(root).length, 3, '默认「全部」展示所有异常')
  assert.ok(nameCells(root).some((cell) => cell.includes('空部门员工一')))
  assert.ok(nameCells(root).some((cell) => cell.includes('空部门员工二')))
  assert.ok(nameCells(root).some((cell) => cell.includes('同名员工')))

  const select = findByTag(root, 't-select')[0]!
  const options = select.props.options as Array<{ label: string; value: string }>
  // options 在 vm 内创建，跨 realm 的 deepEqual 会因原型不同失败，逐字段断言。
  assert.equal(options[0]!.label, `${NS}.filterAll`)
  assert.equal(options[0]!.value, 'all')

  await setKindFilter(root, 'unknown_department')
  const filteredKinds = kindCells(root)
  assert.equal(filteredKinds.length, 2, '只剩两条 unknown_department')
  assert.ok(
    filteredKinds.every((cell) => cell.includes(`${NS}.anomalyKinds.unknown_department`)),
    '筛选后只渲染 unknown_department',
  )
  assert.ok(nameCells(root).every((cell) => cell.includes('空部门员工')))
  assert.ok(!textOf(root).includes('同名员工'), '同名员工被筛掉')

  await setKindFilter(root, 'all')
  assert.equal(kindCells(root).length, 3, '选回「全部」恢复所有行')
  assert.ok(nameCells(root).some((cell) => cell.includes('同名员工')))
})

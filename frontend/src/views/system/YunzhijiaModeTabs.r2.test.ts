/**
 * P3 CP3 修复轮 2（外部全量审查）红阶段：M2。
 *
 * - M2-1：异常表筛选后必须回到第 1 页。实现可用 `:key="kindFilter"` 重挂载
 *   （表节点重建），或受控 current 置 1；两种任一即可。
 * - M2-2：筛出 0 条时，空态文案必须区别于「本轮无异常」，明确是当前筛选无异常。
 *
 * 当前预期：M2-1 / M2-2 均红（非受控分页 + 同一空态文案）。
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
  { kind: 'unknown_department', open_id: 'oid-empty-1', name: '空部门员工一', detail: '已归入默认系统' },
  { kind: 'duplicate_name', open_id: 'oid-dup', name: '同名员工', detail: '同名 2 人' },
  { kind: 'unknown_department', open_id: 'oid-empty-2', name: '空部门员工二', detail: '已归入默认系统' },
]

function mountTabs(t: TestContext, anomalies: unknown[] = ANOMALIES) {
  return mountRendered(t, {
    component: MODE_TABS,
    components: { 't-table': TABLE_STUB },
    dependencies: { 'vue-i18n': makeI18n() },
    props: {
      modelValue: 'anomalies',
      anomalies,
      blocked: [],
      userNames: {},
      busy: false,
      unblockingOpenId: null,
    },
  })
}

async function setKindFilter(root: T46Node, value: string): Promise<void> {
  const select = findByTag(root, 't-select')[0]
  assert.ok(select, 'kind 筛选下拉必须存在')
  const handler = select!.props['onUpdate:modelValue'] as ((next: string) => unknown) | undefined
  assert.equal(typeof handler, 'function', '下拉必须有 v-model 更新处理器')
  await handler!(value)
  await settle(4)
}

function tableNode(root: T46Node): T46Node | undefined {
  return findByTag(root, 'table-stub')[0]
}

function emptyDescription(root: T46Node): unknown {
  const empty = findByTag(root, 't-empty')[0]
  assert.ok(empty, '空态节点必须存在')
  return empty!.props.description
}

test('M2-1 异常筛选后分页回到第 1 页（table 以筛选为 key 重挂载，或受控 current=1）', async (t) => {
  const { root } = mountTabs(t)
  await settle()

  const before = tableNode(root)
  assert.ok(before, '有异常时必须渲染异常表')

  await setKindFilter(root, 'unknown_department')

  const after = tableNode(root)
  assert.ok(after, '筛选后仍有匹配时必须渲染异常表')

  const pagination = after!.props.pagination as Record<string, unknown> | undefined
  const remounted = before !== after
  const controlledReset = pagination != null && pagination.current === 1

  assert.ok(
    remounted || controlledReset,
    '筛选变化必须让异常表回到第 1 页：table 以 kindFilter 为 key 重挂载，或受控分页 current 置 1（M2）',
  )
})

test('M2-2 筛选 0 条时空态文案区别于「本轮无异常」', async (t) => {
  const { root } = mountTabs(t, [])
  await settle()

  const allEmptyDesc = emptyDescription(root)

  await setKindFilter(root, 'duplicate_open_id')
  const filteredEmptyDesc = emptyDescription(root)

  assert.equal(typeof filteredEmptyDesc, 'string')
  assert.ok((filteredEmptyDesc as string).length > 0)
  assert.notEqual(
    filteredEmptyDesc,
    allEmptyDesc,
    '筛选 0 条的空态文案必须区别于「本轮无异常」，明确是当前筛选无异常（M2）',
  )
})

// 保留 textOf 引用，避免未来需要断言空态文案文本时重复导入。
void textOf
void NS

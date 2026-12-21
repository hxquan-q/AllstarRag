/**
 * T11 票级验收：同步面板的摘要展示与权限组加载状态。
 *
 * 覆盖：
 * - 手动同步响应展示「本次同步：新建权限组 X 个，调岗 Y 人」；
 * - 响应携带计数字段时渲染摘要行（后端字段无 omitempty，不做缺字段隐藏契约）；
 * - 预检弹窗展示 new_group_count / transferred_count；
 * - 权限组加载失败提示、空列表不渲染概览也不报错。
 *
 * 概览组件本身的字段渲染见 YunzhijiaGroupOverview.test.ts。
 * 只新增测试文件，不改实现。
 */
import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { h } from 'vue'

import { findByTag, mountRendered, settle, textOf } from '../user-management/t46SfcMount.ts'

const PANEL = new URL('./YunzhijiaSyncPanel.vue', import.meta.url)
const PREVIEW_DIALOG = new URL('./YunzhijiaPreviewDialog.vue', import.meta.url)
const MODE_TABS = new URL('./YunzhijiaModeTabs.vue', import.meta.url)
const NS = 'system.globalSettings.yunzhijiaSync'

/** 账号明细子组件替身：本文件只验证同步摘要/权限组加载状态。 */
const EMPLOYEES_PANEL_STUB = {
  name: 'YunzhijiaEmployeesPanelStub',
  props: { refreshKey: { type: Number, default: 0 } },
  render: () => null,
}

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

function statusPayload() {
  return {
    enabled: true,
    latest: {
      id: 7,
      trigger: 'manual',
      status: 'success',
      started_at: '2026-12-08T03:00:00Z',
      duration_ms: 1000,
      active_count: 1,
      inactive_count: 0,
      created_count: 0,
      updated_count: 0,
      disabled_count: 0,
      migrated_count: 0,
      anomaly_count: 0,
      anomalies: [],
    },
    blocked: [],
  }
}

function previewPayload() {
  return {
    active_count: 5,
    inactive_count: 1,
    tenant_default_count: 4,
    tenant_hr_count: 1,
    new_group_count: 3,
    transferred_count: 4,
    anomalies: [],
  }
}

interface PanelOptions {
  sync?: () => Promise<unknown>
  preview?: () => Promise<unknown>
  groups?: () => Promise<unknown>
  tenantId?: number
}

function mountPanel(t: TestContext, options: PanelOptions = {}) {
  const calls = { sync: 0, preview: 0, groups: 0 }
  const messages = { success: [] as string[], error: [] as string[] }
  const statuses = [async () => statusPayload(), async () => statusPayload()]
  let statusIndex = 0

  const { root } = mountRendered(t, {
    component: PANEL,
    componentFiles: {
      './YunzhijiaPreviewDialog.vue': PREVIEW_DIALOG,
      './YunzhijiaModeTabs.vue': MODE_TABS,
    },
    components: { 't-table': TABLE_STUB },
    props: options.tenantId === undefined ? {} : { tenantId: options.tenantId },
    dependencies: {
      'vue-i18n': makeI18n(),
      './YunzhijiaEmployeesPanel.vue': EMPLOYEES_PANEL_STUB,
      'tdesign-vue-next': {
        MessagePlugin: {
          success: (message: string) => messages.success.push(message),
          error: (message: string) => messages.error.push(message),
        },
      },
      '@/api/system/yunzhijia': {
        getYunzhijiaSyncStatus: () => {
          const next = statuses[Math.min(statusIndex, statuses.length - 1)]!
          statusIndex += 1
          return next()
        },
        listPermissionGroups: () => {
          calls.groups += 1
          return (options.groups ?? (async () => []))()
        },
        previewYunzhijiaSync: () => {
          calls.preview += 1
          return (options.preview ?? (async () => previewPayload()))()
        },
        runYunzhijiaSync: () => {
          calls.sync += 1
          return (options.sync ?? (async () => ({ id: 8, status: 'success' })))()
        },
        unblockYunzhijiaEmployee: async () => ({ success: true }),
        listYunzhijiaEmployees: async () => ({
          items: [],
          total: 0,
          page: 1,
          page_size: 20,
        }),
      },
      '@/api/user-management': {
        listUsers: async () => ({ success: true, data: { items: [], total: 0 } }),
      },
    },
  })
  return { root, calls, messages }
}

async function clickButton(root: ReturnType<typeof mountPanel>['root'], index: number) {
  const button = findByTag(root, 't-button')[index]
  assert.ok(button, `button ${index} must exist`)
  await (button!.props.onClick as () => Promise<void>)()
  await settle()
}

test('manual sync renders created groups and transferred counts from the response', async (t) => {
  const { root, calls } = mountPanel(t, {
    sync: async () => ({
      id: 8,
      status: 'success',
      created_group_count: 2,
      transferred_count: 1,
    }),
  })
  await settle()

  await clickButton(root, 1)

  assert.equal(calls.sync, 1)
  assert.ok(
    textOf(root).includes(`${NS}.manualSyncSummary|{"groups":2,"transferred":1}`),
    '手动同步响应必须展示新建权限组数与调岗人数',
  )
})

test('manual sync renders the summary when the response carries both counts', async (t) => {
  const { root, calls } = mountPanel(t, {
    sync: async () => ({
      id: 9,
      status: 'success',
      created_group_count: 5,
      transferred_count: 3,
    }),
  })
  await settle()

  await clickButton(root, 1)

  assert.equal(calls.sync, 1)
  assert.ok(
    textOf(root).includes(`${NS}.manualSyncSummary|{"groups":5,"transferred":3}`),
    '同步响应携带 created_group_count / transferred_count 时必须渲染本次同步摘要',
  )
})

test('preview dialog shows new_group_count and transferred_count', async (t) => {
  const { root, calls } = mountPanel(t)
  await settle()

  await clickButton(root, 0)

  assert.equal(calls.preview, 1)
  const dialog = findByTag(root, 't-dialog')[0]
  assert.ok(dialog)
  const text = textOf(dialog!)
  assert.ok(text.includes(`${NS}.previewNewGroups`), '预检弹窗展示预计新建组')
  assert.ok(text.includes(`${NS}.previewTransferred`), '预检弹窗展示调岗人数')
  assert.ok(text.includes('3') && text.includes('4'), '两个计数值都渲染')
})

test('a failing permission-group load shows the localized hint', async (t) => {
  const { root, calls } = mountPanel(t, {
    tenantId: 10024,
    groups: async () => {
      throw new Error('forbidden')
    },
  })
  await settle(6)

  assert.equal(calls.groups, 1)
  assert.ok(
    textOf(root).includes(`${NS}.groupsLoadFailed`),
    '加载失败必须提示权限组加载失败',
  )
})

test('an empty permission-group list renders neither overview nor error', async (t) => {
  const { root } = mountPanel(t, {
    tenantId: 10024,
    groups: async () => [],
  })
  await settle(6)

  const text = textOf(root)
  assert.ok(!text.includes(`${NS}.groupsTitle`), '空列表不挂载概览')
  assert.ok(!text.includes(`${NS}.groupsLoadFailed`), '空列表不是加载失败')
})

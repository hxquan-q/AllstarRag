/**
 * T11 / T02 票级验收：云之家同步面板的权限组概览（GroupOverview）。
 *
 * 覆盖：表格结构（表头 4 列、每行 4 列值）、组名、类型（部门组/全员组）、
 * 部门键（全员组或空值显示 —）、成员数（部门组带数量、全员组动态口径）；
 * 空数组时标题计数 0 且无数据行；标题计数随组数量变化。
 * 只新增/适配测试文件，不改实现；文案键与 6 locale 的一致性由
 * yunzhijiaT11LocaleKeys.test.ts、yunzhijiaEmployeesLocaleKeys.test.ts
 * 与 check-i18n 负责。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import {
  findByTag,
  mountRendered,
  settle,
  textOf,
  type T46Node,
} from '../user-management/t46SfcMount.ts'

const GROUP_OVERVIEW = new URL('./YunzhijiaGroupOverview.vue', import.meta.url)
const PANEL = new URL('./YunzhijiaSyncPanel.vue', import.meta.url)
const NS = 'system.globalSettings.yunzhijiaSync'
const PG = 'userManagement.permissionGroups'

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

const GROUPS = [
  {
    id: 'g-dept',
    name: '研发中心',
    department_key: '研发中心',
    is_all_members: false,
    member_count: 3,
  },
  {
    id: 'g-all',
    name: '全员',
    department_key: '',
    is_all_members: true,
    member_count: 0,
  },
]

function mountOverview(t: Parameters<typeof mountRendered>[0], groups: unknown[]) {
  return mountRendered(t, {
    component: GROUP_OVERVIEW,
    dependencies: { 'vue-i18n': makeI18n() },
    props: { groups },
  })
}

/** 数据行：tbody 的直系 tr（表头在 thead 里）。 */
function bodyRows(root: T46Node): T46Node[] {
  const tbody = findByTag(root, 'tbody')[0]
  if (!tbody) return []
  return tbody.children.filter((node) => node.tag === 'tr')
}

/** 一行内所有单元格（td）的文本，按列顺序。 */
function cellTexts(row: T46Node): string[] {
  return row.children
    .filter((node) => node.tag === 'td')
    .map((node) => textOf(node).trim())
}

test('renders the overview as a table with header and four columns per group', async (t) => {
  const { root } = mountOverview(t, GROUPS)
  await settle()

  const text = textOf(root)
  assert.ok(text.includes(`${NS}.groupsTitle|{"count":2}`), '标题带组数量')
  assert.ok(findByTag(root, 'table').length === 1, '概览用表格渲染')
  assert.equal(findByTag(root, 'li').length, 0, '不再使用胶囊列表项')

  const header = findByTag(root, 'thead')[0]
  assert.ok(header, '表格必须有 thead')
  const headerCells = findByTag(header, 'th').map((node) => textOf(node).trim())
  assert.deepEqual(headerCells, [
    `${NS}.groupColumns.name`,
    `${NS}.groupColumns.type`,
    `${NS}.groupColumns.departmentKey`,
    `${NS}.groupColumns.members`,
  ], '表头四列顺序：组名/类型/部门键/成员数')

  const rows = bodyRows(root)
  assert.equal(rows.length, 2, '每个组渲染一行数据')

  assert.deepEqual(cellTexts(rows[0]!), [
    '研发中心',
    `${PG}.types.department`,
    '研发中心',
    `${NS}.groupMembers|{"count":3}`,
  ], '部门组：组名/部门组类型/部门键/成员数带数量')

  assert.deepEqual(cellTexts(rows[1]!), [
    '全员',
    `${PG}.types.allMembers`,
    '—',
    `${PG}.allMembersDynamic`,
  ], '全员组：组名/全员类型/部门键占位 —/动态全员口径')

  // 组名与部门键仍是独立节点，部门键沿用普通字体变量（P3 L6 由 yunzhijiaP3Final 静态守卫）。
  const names = findByTag(root, 'span').filter((node) => textOf(node) === '研发中心')
  assert.equal(names.length, 2, '组名与部门键各渲染一次')
})

test('a department group with an empty department key shows the dash placeholder', async (t) => {
  const { root } = mountOverview(t, [
    {
      id: 'g-empty-key',
      name: '无键部门组',
      department_key: '',
      is_all_members: false,
      member_count: 1,
    },
  ])
  await settle()

  const rows = bodyRows(root)
  assert.equal(rows.length, 1)
  assert.deepEqual(cellTexts(rows[0]!), [
    '无键部门组',
    `${PG}.types.department`,
    '—',
    `${NS}.groupMembers|{"count":1}`,
  ], '部门键为空同样显示 —')
})

test('an empty group list renders no data rows and the title count is 0', async (t) => {
  const { root } = mountOverview(t, [])
  await settle()

  const text = textOf(root)
  assert.ok(text.includes(`${NS}.groupsTitle|{"count":0}`), '空态标题显示 0 个组')
  assert.equal(bodyRows(root).length, 0, '空态不渲染数据行')
  assert.equal(findByTag(root, 'li').length, 0)
  assert.ok(!text.includes(`${NS}.groupMembers`))
  assert.ok(!text.includes(`${PG}.allMembersDynamic`))
})

test('the sync panel only mounts the overview when groups are present', () => {
  const source = readFileSync(PANEL, 'utf8')
  assert.match(
    source,
    /<YunzhijiaGroupOverview v-if="groups\.length > 0" :groups="groups" \/>/,
    '面板必须在拿到非空组列表后挂载概览',
  )
  assert.match(
    source,
    /v-else-if="groupLoadFailed"[\s\S]{0,120}groupsLoadFailed/,
    '拉取失败走独立提示行',
  )
})

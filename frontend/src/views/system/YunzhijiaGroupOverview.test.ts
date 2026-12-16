/**
 * T11 票级验收：云之家同步面板的权限组概览（GroupOverview）。
 *
 * 覆盖：组名、成员数、全员标识、部门键渲染；空数组不渲染条目。
 * 只新增测试文件，不改实现；文案键与 6 locale 的一致性由
 * yunzhijiaT11LocaleKeys.test.ts 与 check-i18n 负责。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import {
  findByTag,
  mountRendered,
  settle,
  textOf,
} from '../user-management/t46SfcMount.ts'

const GROUP_OVERVIEW = new URL('./YunzhijiaGroupOverview.vue', import.meta.url)
const PANEL = new URL('./YunzhijiaSyncPanel.vue', import.meta.url)
const NS = 'system.globalSettings.yunzhijiaSync'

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

test('renders group name, member count, all-members badge and department key', async (t) => {
  const { root } = mountOverview(t, GROUPS)
  await settle()

  const text = textOf(root)
  assert.ok(text.includes(`${NS}.groupsTitle|{"count":2}`), '标题带组数量')
  assert.ok(text.includes('研发中心'), '普通组渲染组名')
  assert.ok(text.includes(`${NS}.groupMembers|{"count":3}`), '成员数带数量参数')
  assert.ok(text.includes('全员'), '全员组渲染组名')
  assert.ok(text.includes(`${NS}.groupAllMembers`), '全员组用全员标识而非成员数')
  assert.equal(
    findByTag(root, 'span').filter((node) => textOf(node) === '研发中心').length,
    2,
    '组名与部门键各渲染一次',
  )
  assert.equal(findByTag(root, 'li').length, 2, '每个组渲染一个条目')
})

test('an empty group list renders no entries and the title count is 0', async (t) => {
  const { root } = mountOverview(t, [])
  await settle()

  const text = textOf(root)
  assert.ok(text.includes(`${NS}.groupsTitle|{"count":0}`), '空态标题显示 0 个组')
  assert.equal(findByTag(root, 'li').length, 0, '空态不渲染条目')
  assert.ok(!text.includes(`${NS}.groupMembers`))
  assert.ok(!text.includes(`${NS}.groupAllMembers`))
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

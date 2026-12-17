/**
 * admin-ui-fixes CP3 修复轮红阶段（fix_round=1）：F12 / F13 / F14。
 * useUserManagement 搜索/超管过滤/翻页与 acceptedListKey 的一致性。
 *
 * 只写测试、不改生产实现；当前按缺陷现状预期红，待 ② 修复后转绿：
 *   - F12：system_admin 分支请求在途改 searchQuery，响应必须按请求时快照过滤，
 *          且 acceptedListKey 与过滤/分页使用同一快照。
 *   - F13：搜索输入后 300ms 防抖窗口内旧页响应返回不得被接受（不写 acceptedListKey、
 *          不覆盖行），新请求仍保持 300ms 防抖。
 *   - F14：输入搜索词 300ms 内点翻页（onPageChange）必须按搜索场景回第 1 页。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { reactive, ref } from 'vue'
import test, { type TestContext } from 'node:test'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import type { UserManagementListResponse } from '../../api/user-management'
import * as types from './types.ts'

const SFC = new URL('./UserManagement.vue', import.meta.url)
const COMPOSABLE = readFileSync(new URL('./useUserManagement.ts', import.meta.url), 'utf8')
const SEARCH_DEBOUNCE_MS = 300

type ListReq = {
  tenantId: number | string
  params: any
  resolve: (value: UserManagementListResponse) => void
  reject: (reason: unknown) => void
}

function listResponse(ids: string[] = ['u1'], total = 40): UserManagementListResponse {
  return {
    success: true,
    data: {
      items: ids.map((id) => ({
        user_id: id, email: `${id}@example.test`, username: id,
        role: 'owner', status: 'active', created_at: '2026-11-05T10:00:00Z',
      })),
      total,
      role_counts: { viewer: 5, contributor: 4, admin: 3, owner: 2 },
    },
  } as unknown as UserManagementListResponse
}

async function mountPage(t: TestContext, options: { isSystemAdmin?: boolean } = {}) {
  const f = fixture(t)
  const reqs: ListReq[] = []
  const adminReqs: Array<{ args: any; resolve: (value: any) => void; reject: (reason: unknown) => void }> = []
  const auth = reactive({ effectiveTenantId: 7, currentUserId: 'u-owner' })
  const capabilities = {
    role: 'owner',
    isSystemAdmin: options.isSystemAdmin ?? false,
    loaded: true,
    loading: false,
    can: () => true,
    refresh: async () => {},
  }
  const api = {
    listUsers: (tenantId: number | string, params: any) => new Promise<any>((resolve, reject) => {
      reqs.push({ tenantId, params: { ...params }, resolve, reject })
    }),
    listSystemAdmins: (...args: any[]) => new Promise<any>((resolve, reject) => {
      adminReqs.push({ args, resolve, reject })
    }),
    resolveUserManagementError: (error: unknown) => `resolved:${error instanceof Error ? error.message : String(error)}`,
  }
  const composable = f.evaluate(COMPOSABLE, {
    vue: (await import('vue')),
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/api/user-management': api,
    '@/api/tenant/members': {},
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/capabilities': { useCapabilitiesStore: () => capabilities },
    './types': types,
  })
  const { vm } = f.component(SFC, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {}, warning() {}, info() {} } },
    '@/api/tenant/members': { updateMemberRole: async () => ({ success: true }) },
    '@/api/system': {
      promoteUserToSystemAdmin: async () => ({ success: true }),
      revokeSystemAdmin: async () => ({ success: true }),
    },
    '@/api/user-management': api,
    './useUserManagement': composable,
    './types': types,
  })
  await flush(); await flush()
  if (options.isSystemAdmin && adminReqs.length > 0) {
    adminReqs[0]!.resolve({ total: 2, admins: [] })
    await flush(); await flush()
  }
  return {
    vm: vm as any, reqs, adminReqs, auth, capabilities,
    async accept(index: number, response: UserManagementListResponse = listResponse()) {
      assert.ok(reqs[index], `缺失列表请求 #${index}`)
      reqs[index]!.resolve(response as any)
      await flush(); await flush()
    },
  }
}

test('F12 system_admin 请求在途改搜索词：响应按请求时快照过滤，key 与过滤结果一致', async (t) => {
  const f = await mountPage(t, { isSystemAdmin: true })
  await f.accept(0) // 初始 owner 目录请求
  f.vm.selectRole('system_admin')
  await flush()
  assert.equal(f.adminReqs.length, 2, 'system_admin 目录必须拉取超管列表（首次为目录计数，第二次为列表）')
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|', '请求在途不提前更新 key')

  // 请求在途期间用户改搜索词（防抖未触发：不 tick 300ms）。
  f.vm.searchQuery = 'bob'
  await flush()

  f.adminReqs[1]!.resolve({
    total: 2,
    admins: [
      { id: 'sa1', email: 'alice@example.test', username: 'alice', is_active: true, created_at: '2026-11-05T10:00:00Z' },
      { id: 'sa2', email: 'bob@example.test', username: 'bob', is_active: true, created_at: '2026-11-05T10:00:00Z' },
    ],
  })
  await flush(); await flush()

  assert.equal(f.vm.rows.length, 2, '过滤必须使用发请求时的空搜索词快照（不得用响应时的实时词 bob 裁成 1 行）')
  assert.equal(f.vm.total, 2, '总数与过滤使用同一快照')
  assert.equal(f.vm.acceptedListKey, '7|system_admin|current|1|20|',
    'acceptedListKey 必须与本次响应的过滤/分页使用同一查询词快照')
})

test('F13 搜索输入后防抖窗口内旧页响应返回：必须作废，不更新 key 也不覆盖行', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.vm.page = 2
  f.vm.onPageChange()
  await flush()
  assert.equal(f.reqs.length, 2, '翻页请求已发出并挂起')

  // 300ms 防抖窗口内输入搜索词（不 tick 定时器）。
  f.vm.searchQuery = 'al'
  await flush()

  // 旧页（旧搜索词的翻页）响应此刻返回。
  await f.accept(1, listResponse(['old-page-row']))
  assert.equal(f.vm.acceptedListKey, '7|owner|current|1|20|',
    'F13：防抖窗口内返回的旧页响应不得被接受写入 acceptedListKey（否则表格提前回顶）')
  assert.equal(f.vm.rows[0]?.user_id, 'u1', 'F13：旧页响应不得覆盖当前行')

  // 防抖到点后新请求仍正常发出（搜索词 + 第 1 页）。
  t.mock.timers.tick(SEARCH_DEBOUNCE_MS - 1)
  await flush()
  assert.equal(f.reqs.length, 2, '新搜索请求未满 300ms 不发')
  t.mock.timers.tick(1)
  await flush()
  assert.equal(f.reqs.length, 3, '满 300ms 发出搜索请求')
  assert.equal(f.reqs[2]!.params.q, 'al')
  assert.equal(f.reqs[2]!.params.page, 1)
})

test('F14 输入搜索词 300ms 内点翻页：按搜索场景回第 1 页并以新词查询', async (t) => {
  const f = await mountPage(t)
  await f.accept(0)
  f.vm.page = 2
  f.vm.onPageChange()
  await flush()
  await f.accept(1)

  // 输入搜索词后未满 300ms，用户直接点翻页（onPageChange）。
  f.vm.searchQuery = 'al'
  await flush()
  f.vm.page = 3
  f.vm.onPageChange()
  await flush()

  const last = f.reqs[f.reqs.length - 1]!
  assert.equal(f.vm.page, 1, 'F14：搜索词未应用时点翻页必须先应用搜索并回到第 1 页')
  assert.equal(last.params.page, 1, '请求页码必须是第 1 页，而不是翻页后的第 3 页')
  assert.equal(last.params.q, 'al', '请求必须携带搜索词')
})

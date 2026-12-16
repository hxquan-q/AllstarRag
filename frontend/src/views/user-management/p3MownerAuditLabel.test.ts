/**
 * P3 M-OWNER 审计动作文案（红阶段）。
 *
 * 单租户下角色口径已统一为「主管理员」（角色列、交接弹窗、tooltip），
 * 操作记录里审计动作 `rbac.owner_transferred` 仍显示「交接所有权」，
 * 与本系统其他入口口径不一致。
 *
 * 期望：
 * - 单租户（singleTenant=true）→「交接主管理员」；
 * - 多空间（singleTenant=false）→「交接所有权」保持原样；
 * - 其它审计动作（如 member_added / kb.created）两种模式下都不变。
 *
 * 断言落在用户可见的中文文案上，不锁定 i18n key 名：实现可新开 key，
 * 只要最终渲染口径正确。挂载沿用 t46SfcMount 的完整编译模板方案，
 * 真实走 OperationLog.vue 的 actionLabel 与筛选下拉。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { auditActionLabel } from '../../i18n/auditActionLabel.ts'
import { AUDIT_ACTION_I18N_ROOTS, OPERATION_LOG_AUDIT_ACTIONS } from '../../i18n/auditActionRegistry.ts'
import zhCN from '../../i18n/locales/zh-CN.ts'
import type { TestContext } from 'node:test'
import { findByTag, mountRendered, settle } from './t46SfcMount.ts'

const OPERATIONS = new URL('./OperationLog.vue', import.meta.url)

/** 逐段解析 zh-CN bundle：本用例只用来取多空间既有文案，不做 key 锁定。 */
function resolveLocalePath(source: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((node, part) => {
    if (node && typeof node === 'object') return (node as Record<string, unknown>)[part]
    return undefined
  }, source)
}

/** 真实 zh-CN 文案的 i18n 打桩：tm() 走真实 bundle。 */
const realI18n = {
  useI18n: () => ({
    t: (key: string) => key,
    tm: (root: string) => resolveLocalePath(zhCN, root) ?? {},
    locale: { value: 'zh-CN' },
  }),
}

const realAuditDeps = {
  '@/i18n/auditActionLabel': { auditActionLabel },
  '@/i18n/auditActionRegistry': { AUDIT_ACTION_I18N_ROOTS, OPERATION_LOG_AUDIT_ACTIONS },
}

const OWNER_TRANSFERRED = 'rbac.owner_transferred'
/** 单租户统一口径（中文语义，不锁 key）。 */
const SINGLE_TENANT_LABEL = '交接主管理员'
/** 多空间既有口径，必须逐字保持不变。 */
const MULTI_TENANT_LABEL = '交接所有权'

const row = (id: number, action: string) => ({
  id,
  action,
  actor_user_id: 'u-owner',
  target_user_id: '',
  outcome: 'success',
  created_at: '2026-12-09T00:00:00Z',
})

/** 以指定 singleTenant 挂载真实 OperationLog.vue。 */
function mountLog(t: TestContext, singleTenant: boolean) {
  const mounted = mountRendered(t, {
    component: OPERATIONS,
    dependencies: {
      'vue-i18n': realI18n,
      ...realAuditDeps,
      '@/api/tenant/audit-log': {
        listAuditLog: async () => ({
          success: true,
          data: [row(1, OWNER_TRANSFERRED)],
          next_cursor: 0,
        }),
      },
      '@/api/user-management': {
        listUsers: async () => ({
          data: { items: [{ user_id: 'u-owner', email: 'owner@example.com', username: 'owner' }] },
        }),
        resolveUserManagementError: (error: unknown) => `resolved:${String(error)}`,
      },
    },
    props: { tenantId: 7, singleTenant },
  })
  return mounted
}

/** 动作筛选下拉里 owner_transferred 的显示文案（真实 t-select options）。 */
function filterOptionLabel(root: Parameters<typeof findByTag>[0], action: string): string | undefined {
  const select = findByTag(root, 't-select')[0]
  assert.ok(select, '工具栏渲染动作筛选下拉')
  const options = (select!.props.options as Array<{ value: string; label: string }>) ?? []
  return options.find((option) => option.value === action)?.label
}

test('P3-MOWNER-A 单租户下 owner_transferred 显示「交接主管理员」', async (t) => {
  const { root, vm } = mountLog(t, true)
  await settle()

  // 表格动作列：走 actionLabel(row.action)。
  assert.equal(
    vm.actionLabel(OWNER_TRANSFERRED),
    SINGLE_TENANT_LABEL,
    '单租户下操作记录的动作列应为「交接主管理员」',
  )
  // 筛选下拉与动作列同口径（同一 actionLabel 路径）。
  assert.equal(
    filterOptionLabel(root, OWNER_TRANSFERRED),
    SINGLE_TENANT_LABEL,
    '单租户下动作筛选下拉应为「交接主管理员」',
  )
})

test('P3-MOWNER-B 多空间下 owner_transferred 仍为「交接所有权」', async (t) => {
  const { root, vm } = mountLog(t, false)
  await settle()

  assert.equal(
    vm.actionLabel(OWNER_TRANSFERRED),
    MULTI_TENANT_LABEL,
    '多空间下动作列保持「交接所有权」',
  )
  assert.equal(
    filterOptionLabel(root, OWNER_TRANSFERRED),
    MULTI_TENANT_LABEL,
    '多空间下筛选下拉保持「交接所有权」',
  )
})

/**
 * 其它动作不受影响的守卫：每种模式各挂一次（fixture 的 mock timers 不支持
 * 同一测试内重复 enable，故拆成两条用例）。
 */
function assertOtherActionsUnchanged(singleTenant: boolean) {
  return async (t: TestContext) => {
    const { vm } = mountLog(t, singleTenant)
    await settle()
    const bag = resolveLocalePath(zhCN, AUDIT_ACTION_I18N_ROOTS.tenantMember) as Record<string, string>
    for (const action of ['rbac.member_added', 'rbac.member_banned', 'kb.created'] as const) {
      const expected = bag[action]
      assert.ok(typeof expected === 'string' && expected.length > 0, `zh-CN bundle 必须有 ${action} 文案`)
      assert.equal(
        vm.actionLabel(action),
        expected,
        `${singleTenant ? '单租户' : '多空间'}下 ${action} 文案不应变化`,
      )
      assert.notEqual(vm.actionLabel(action), action, `${action} 不得露出英文 action 串`)
    }
  }
}

test('P3-MOWNER-C 单租户下其它审计动作文案不变', assertOtherActionsUnchanged(true))
test('P3-MOWNER-D 多空间下其它审计动作文案不变', assertOtherActionsUnchanged(false))

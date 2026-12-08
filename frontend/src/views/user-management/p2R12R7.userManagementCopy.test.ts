/**
 * P2 fix_round 12 R12-R7 红阶段（R7-6）。
 *
 * 来源：06-review-fixes.md「P2 R12-R7」R7-6。用户管理相关中文文案不得再
 * 出现「空间」：
 *   - types.ts 的门控 reasonKey 指向 userManagement.tooltips.*；
 *   - zh-CN.ts:670 `rbac.owner_transferred`（操作日志动作名）；
 *   - zh-CN.ts:9566-9570 tooltips（ownerProtected / transferRequired /
 *     transferOwnerOnly 等）。
 *
 * 红阶段预期：上述文案当前仍含「空间」→ RED。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import {
  gateUserAction,
  type UserActionPermissions,
  type UserRow,
} from './types'
import zhCN from '../../i18n/locales/zh-CN'

function resolveMessage(key: string): string {
  const value = key.split('.').reduce<any>((node, part) => node?.[part], zhCN)
  return typeof value === 'string' ? value : key
}

function assertNoSpace(text: string, label: string): void {
  assert.equal(text.includes('空间'), false, `${label} 不得再出现「空间」，实际=${text}`)
}

const perms: UserActionPermissions = {
  changeRole: true, ban: true, unban: true, purge: true, transfer: true,
}

function row(role: UserRow['role']): UserRow {
  return {
    user_id: 'target-user', email: 'target@example.com', username: 'target',
    role, status: 'active', created_at: '2026-01-01T00:00:00Z',
  }
}

// R7-6-1（预期红）：门控返回的 tooltip 文案不得含「空间」。
test('R7-6 用户管理门控 tooltip 不含「空间」', () => {
  const cases: Array<{ label: string; gate: ReturnType<typeof gateUserAction> }> = [
    {
      label: 'ownerProtected',
      gate: gateUserAction('purge', row('owner'), 'me', perms, false, 1),
    },
    {
      label: 'transferOwnerOnly',
      gate: gateUserAction('transfer', row('admin'), 'me', perms, false, 1),
    },
    {
      label: 'transferRequired',
      gate: gateUserAction('changeRole', row('owner'), 'me', perms, false, 1),
    },
  ]
  for (const item of cases) {
    assert.equal(item.gate.allowed, false, `${item.label} 前置：应被拒绝`)
    assert.ok(item.gate.reasonKey, `${item.label} 应返回 reasonKey`)
    assertNoSpace(resolveMessage(item.gate.reasonKey!), item.label)
  }
})

// R7-6-2（预期红）：操作日志动作名与 tooltip 键不得含「空间」。
test('R7-6 操作日志/其余 tooltip 不含「空间」', () => {
  assertNoSpace(
    zhCN.tenantMember.audit.action['rbac.owner_transferred'],
    'rbac.owner_transferred',
  )
  assertNoSpace(zhCN.userManagement.tooltips.switchSpaceRequired, 'switchSpaceRequired')
  assertNoSpace(zhCN.userManagement.dialogs.transferNoCandidates, 'transferNoCandidates')
})

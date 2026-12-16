/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，low：MyInvitationsDialog）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（components/MyInvitationsDialog.vue:34）。
 *
 * 现状：`row.tenant_name || $t(invitationTenantLabelKey) + ' #' + row.tenant_id`。
 * `/me/invitations` 通常带存储的空间名（例如「默认空间」），单租户收件箱
 * 因此仍显示「空间」字样；单租户下应用本地化的「系统」标签，即使有存储名。
 * 关闭外壳时保留原名称/ID 回退。
 *
 * 预期红（当前 HEAD）：单租户渲染出存储名「默认空间」。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import {
  compileTemplate, renderWith, flatten, type VNode,
} from '../views/singleTenantSurfaces.helpers.ts'

const DIALOG = new URL('./MyInvitationsDialog.vue', import.meta.url)
const source = readFileSync(DIALOG, 'utf8')
const renderDialog = compileTemplate(DIALOG, source)

function render(singleTenant: boolean): string {
  const vm = {
    visibleModel: true,
    invitationInboxDescriptionKey: singleTenant
      ? 'singleTenant.invitationInbox.description'
      : 'tenantInvitation.myInbox.description',
    invitationTenantLabelKey: singleTenant
      ? 'singleTenant.invitationInbox.tenantLabel'
      : 'tenantInvitation.myInbox.tenantLabel',
    loading: false,
    error: '',
    acting: null,
    invitations: [{
      id: 1,
      tenant_id: 10024,
      tenant_name: '默认空间',
      role: 'viewer',
      status: 'pending',
      invited_by: 'u1',
      inviter_name: '',
      inviter_email: 'a@example.com',
      message: '',
      expires_at: '2026-01-01T00:00:00Z',
    }],
    inviterDisplay: () => 'a@example.com',
    formatDate: () => '2026-01-01',
    roleTagTheme: () => 'default',
    onAccept: () => {},
    onDecline: () => {},
  }
  const nodes: VNode[] = renderWith(vm, renderDialog)
  // 元素节点的静态/插值文本可能是元素自身的 string children，排除注释节点即可。
  return flatten(nodes)
    .map(n => (n.type !== vue.Comment && typeof n.children === 'string' ? n.children : ''))
    .join(' ')
}

// L-R10-5（预期红）：单租户优先显示本地化「系统」标签，忽略存储的空间名。
test('L-R10-5 单租户收件箱不显示存储的空间名', () => {
  const text = render(true)
  assert.ok(!text.includes('默认空间'),
    `单租户收件箱仍显示存储的空间名「默认空间」：${text}`)
  assert.match(text, /invitationInbox\.tenantLabel/,
    '单租户收件箱应使用本地化系统标签')
})

// 守卫（预期绿）：关闭外壳时保留存储名回退。
test('L-R10-5 守卫：关闭外壳保留存储的空间名', () => {
  assert.ok(render(false).includes('默认空间'))
})

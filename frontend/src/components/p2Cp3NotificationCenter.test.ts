/**
 * P2 CP3（A5/A11）：单租户下保留通知中心，收件箱直用后端收窄结果。
 *
 * - UserMenu 的挂载断言在 singleTenantSurfaces.entries.test.ts（E4）改为「仍渲染」；
 * - 新口径：后端 /me/invitations 在单租户下已按默认空间收窄，前端直接使用
 *   API 行、不再做本地 tenant 过滤；「跨空间不出现」由后端 handler 用例
 *   TestP2R2A11InvitationScopeOnlyDefaultSpace 覆盖；
 * - 并锁住通知中心仍能渲染自动化结果 / 工具审批待办（数据源未变）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../test-utils/vueFixture.ts'
import { compileTemplate, renderWith, texts } from '../views/singleTenantSurfaces.helpers.ts'

const DIALOG = new URL('./MyInvitationsDialog.vue', import.meta.url)
const DIALOG_SOURCE = readFileSync(DIALOG, 'utf8')
const renderDialog = compileTemplate(DIALOG, DIALOG_SOURCE)

const BELL = new URL('./GlobalInvitationBell.vue', import.meta.url)

function invitation(id: number, tenantID: number, tenantName: string) {
  return {
    id,
    tenant_id: tenantID,
    tenant_name: tenantName,
    role: 'admin',
    status: 'pending',
    expires_at: '2030-01-01T00:00:00Z',
    invited_by: 'inviter',
    inviter_name: '邀请人',
  }
}

async function mountDialog(
  f: ReturnType<typeof fixture>, singleTenant: boolean, effectiveTenantId: number,
  invitations = [invitation(1, 10024, '默认空间'), invitation(2, 20000, '其他空间')],
) {
  const authStore = {
    singleTenant,
    effectiveTenantId,
    user: { id: 'invitee' },
    setPendingInvitationCount() {},
  }
  const { vm } = f.component(DIALOG, {
    '@/stores/auth': { useAuthStore: () => authStore },
    '@/api/tenant/invitations': {
      listMyInvitations: async () => ({ success: true, data: { invitations } }),
      acceptInvitation: async () => ({ success: true }),
      declineInvitation: async () => ({ success: true }),
    },
    'vue-i18n': { useI18n: () => ({ t: (k: string) => k, locale: { value: 'zh-CN' } }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
  }, { visible: false })
  await vm.reload()
  await flush()
  return vm
}

test('A5 邀请收件箱：单租户直用后端收窄结果，保留 10024', async t => {
  // 后端在单租户下已按默认空间收窄，前端直用 API 行。mock 只回默认空间行，
  // 模拟「后端已收窄」；不再断言前端本地过滤跨空间行——该责任已由后端
  // handler 用例 TestP2R2A11InvitationScopeOnlyDefaultSpace 覆盖。
  // L-R10-5：单租户收件箱不显示后端存储的空间名（「默认空间」），
  // 统一用本地化系统标签；「10024 邀请可见可接受」的意图保持不变。
  const vm = await mountDialog(fixture(t), true, 10024, [invitation(1, 10024, '默认空间')])
  const rendered = texts(renderWith(vm, renderDialog))
  assert.equal(rendered.includes('默认空间'), false,
    '单租户收件箱不得显示后端存储的空间名「默认空间」')
  assert.equal(rendered.includes('singleTenant.invitationInbox.tenantLabel'), true,
    '10024 邀请必须以本地化系统标签可见')
  assert.equal(rendered.includes('tenantInvitation.myInbox.acceptButton'), true,
    '10024 邀请必须可接受')
  assert.equal(vm.invitations.length, 1, '后端收窄结果必须直用（不得前端再滤）')
  assert.equal(vm.invitations[0].tenant_id, 10024, '默认空间 10024 邀请必须保留')
})

test('A5 邀请收件箱：关闭外壳时两个空间的邀请都显示（守卫）', async t => {
  const vm = await mountDialog(fixture(t), false, 0)
  const rendered = texts(renderWith(vm, renderDialog))
  assert.equal(rendered.includes('默认空间'), true)
  assert.equal(rendered.includes('其他空间'), true)
})

test('A5 通知中心：自动化结果与工具审批待办仍可渲染', async t => {
  const f = fixture(t)
  const authStore = {
    pendingInvitationCount: 0,
    effectiveTenantId: 10024,
    user: { id: 'u-1' },
    setPendingInvitationCount() {},
    singleTenant: true,
  }
  const { vm } = f.component(BELL, {
    '@/stores/auth': { useAuthStore: () => authStore },
    '@/api/automation': {
      listNotifications: async () => ({
        data: {
          items: [{
            id: 'n-1', kind: 'automation.succeeded', title: '自动化完成',
            body: 'ok', created_at: '2026-01-01T00:00:00Z', read_at: null,
          }],
          pending: [{ id: 'p-1', kind: 'tool_approval', title: '工具审批', created_at: '2026-01-01T00:00:00Z' }],
          unread: 1,
          read_count: 0,
        },
      }),
      clearReadNotifications: async () => ({}),
      markNotificationsRead: async () => ({}),
    },
    '@/components/MyInvitationsDialog.vue': { default: {} },
    '@/utils/notificationPreview': { notificationPreview: (s: string) => s },
    'vue-router': { useRouter: () => ({ push() {} }) },
    'vue-i18n': { useI18n: () => ({ t: (k: string) => k, locale: { value: 'zh-CN' } }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
  })
  await vm.refresh(true)
  await flush()
  assert.equal(vm.pending.length, 1, '工具审批待办应保留')
  assert.equal(vm.items.length, 1, '自动化结果通知应保留')
  assert.ok(vm.badgeCount >= 1)
})

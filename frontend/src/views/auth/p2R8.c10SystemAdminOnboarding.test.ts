/**
 * P2 R8 红阶段（C10，Codex #10）：系统管理员没有普通成员记录时，不得被送到
 * 邀请/引导页，应落到系统设置页。
 *
 * 预期红：当前 onMounted 只在 hasValidTenant 变真时跳转；系统管理员
 * （isSystemAdmin / canAccessAllTenants，memberships 为空）会停留在 onboarding。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

const ONBOARDING = new URL('./WorkspaceOnboarding.vue', import.meta.url)

function mountOnboarding(t: any, auth: any) {
  const f = fixture(t)
  const replaces: string[] = []
  const { vm } = f.component(ONBOARDING, {
    'vue-router': {
      useRouter: () => ({ replace: async (path: string) => { replaces.push(path) } }),
    },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/auth': { logout: async () => {} },
  })
  return { f, vm, replaces }
}

function authStore(overrides: Record<string, unknown> = {}) {
  const base = {
    singleTenant: true,
    canCreateTenant: false,
    accessRevoked: false,
    pendingInvitationCount: 0,
    hasValidTenant: false,
    isSystemAdmin: false,
    canAccessAllTenants: false,
    memberships: [],
    refreshFromAuthMe: async () => true,
    fetchPendingInvitationCount: async () => {},
    logout() {},
  }
  const merged: Record<string, unknown> = { ...base, ...overrides }
  // 兼容实现从 user 字段读取系统管理员标记。
  merged.user = {
    id: 'p2-r8-c10',
    is_system_admin: merged.isSystemAdmin === true,
    can_access_all_tenants: merged.canAccessAllTenants === true,
  }
  return vue.reactive(merged)
}

// C10-2（预期红）：系统管理员无成员记录 → 系统设置页。
test('C10-2 系统管理员无成员不送邀请引导页', async t => {
  const auth = authStore({ isSystemAdmin: true, canAccessAllTenants: true })
  const { replaces } = mountOnboarding(t, auth)
  await flush()
  await flush()
  await flush()

  const landed = replaces[replaces.length - 1] ?? ''
  assert.ok(
    landed.startsWith('/platform/settings') && landed.includes('system-global'),
    `系统管理员应落到系统设置页，实际 replaces=${JSON.stringify(replaces)}`,
  )
})

// 守卫：普通受限用户仍停留在邀请引导页。
test('C10-2 守卫：普通受限用户停留在邀请引导页', async t => {
  const auth = authStore()
  const { replaces } = mountOnboarding(t, auth)
  await flush()
  await flush()
  await flush()

  assert.deepEqual(replaces, [],
    '普通受限用户必须停在引导页查看/接受邀请，不得自动跳走')
})

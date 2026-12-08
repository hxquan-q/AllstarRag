/**
 * P2 fix_round 12 R12-R7 红阶段（R7-2）。
 *
 * 来源：06-review-fixes.md「P2 R12-R7」R7-2。TenantInfo 删除危险区：
 *   - 单租户外壳开启时 owner 也不显示「删除空间」（只有一个系统，删除入口
 *     没有意义且与后端 10024/10000 无条件 403 冲突）；
 *   - 多空间/外壳关闭时删除保护返回 403 → 显示本地化「该空间受保护，无法删除」，
 *     不直出英文 err.message；6 locale 补键。
 *
 * 红阶段预期：单租户 owner 当前仍显示危险区；403 当前直出英文；zh-CN 无
 * 「该空间受保护，无法删除」文案 → RED；多空间 owner 守卫绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { reactive, ref } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import zhCN from '../../i18n/locales/zh-CN'
import zhTW from '../../i18n/locales/zh-TW'
import enUS from '../../i18n/locales/en-US'
import jaJP from '../../i18n/locales/ja-JP'
import koKR from '../../i18n/locales/ko-KR'
import ruRU from '../../i18n/locales/ru-RU'

const PROTECTED = '该空间受保护，无法删除'
const TENANT_VUE = new URL('./TenantInfo.vue', import.meta.url)
const TENANT_API = new URL('../../api/tenant/index.ts', import.meta.url)

const LEVELS: Record<string, number> = { viewer: 10, contributor: 20, admin: 30, owner: 40 }

function resolveMessage(
  bundle: any,
  key: string,
  params: Record<string, unknown> = {},
): string {
  const value = key.split('.').reduce<any>((node, part) => node?.[part], bundle)
  if (typeof value !== 'string') return key
  return value.replace(/\{(\w+)\}/g, (_, name: string) => String(params[name] ?? ''))
}

function findPathWithValue(node: any, target: string, prefix = ''): string | null {
  if (node == null || typeof node !== 'object') return null
  for (const [key, value] of Object.entries(node)) {
    const path = prefix ? `${prefix}.${key}` : key
    if (value === target) return path
    if (value && typeof value === 'object') {
      const found = findPathWithValue(value, target, path)
      if (found) return found
    }
  }
  return null
}

function getByPath(node: any, path: string): unknown {
  return path.split('.').reduce<any>((value, part) => value?.[part], node)
}

interface MountOptions {
  singleTenant: boolean
  role: string
  tenantApi: Record<string, unknown>
  messages: string[]
}

function mountTenantInfo(f: ReturnType<typeof fixture>, opts: MountOptions) {
  const auth = reactive({
    singleTenant: opts.singleTenant,
    currentTenantId: 7,
    currentTenantRole: opts.role,
    hasRole: (min: string) => (LEVELS[opts.role] ?? 0) >= (LEVELS[min] ?? 0),
    memberships: [],
    setMemberships() {},
    refreshFromAuthMe: async () => true,
    logout() {},
    setSelectedTenant() {},
  })
  const { vm } = f.component(TENANT_VUE, {
    'vue-i18n': {
      useI18n: () => ({
        t: (key: string, params?: Record<string, unknown>) => resolveMessage(zhCN, key, params),
        locale: ref('zh-CN'),
      }),
    },
    'tdesign-vue-next': {
      MessagePlugin: {
        success() {},
        warning() {},
        info() {},
        error: (msg: string) => opts.messages.push(msg),
      },
      DialogPlugin: {},
    },
    '@/api/auth': {
      getCurrentUser: async () => ({
        success: true,
        data: { tenant: { id: 7, name: 'Protected', description: '' } },
      }),
    },
    '@/api/tenant': opts.tenantApi,
    '@/api/tenant/members': {
      fetchAllTenantMembers: async () => [],
      leaveTenant: async () => ({ success: true }),
    },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/composables/useRoleLabel': {
      useRoleLabel: () => ({ formatRole: String }),
      useHomeTenant: () => ({ homeTenantId: ref(7) }),
    },
    '@/utils/tenantSwitch': {
      navigateAfterTenantSwitch() {},
      persistLastActiveTenantPreference: async () => {},
      stashTenantSwitchToast() {},
    },
  })
  return vm as any
}

// 求值真实 @/api/tenant 模块，只把底层 HTTP del 换成 403 拒绝，确保
// 组件看到的是真实 wrapper 的返回形态（而不是测试自造的 stub 形态）。
function realTenantApiWith403(f: ReturnType<typeof fixture>, english: string) {
  return f.evaluate(readFileSync(TENANT_API, 'utf8'), {
    '@/utils/request': {
      del: async () => { throw { status: 403, message: english } },
      get: async () => ({}),
      post: async () => ({}),
      put: async () => ({}),
    },
    '@/i18n': { default: { global: { t: (key: string) => key } } },
  })
}

// R7-2-1（预期红）：单租户 owner 不显示删除危险区。
test('R7-2 单租户 owner 不显示删除危险区', async (t: TestContext) => {
  const f = fixture(t)
  const vm = mountTenantInfo(f, {
    singleTenant: true,
    role: 'owner',
    tenantApi: { deleteTenant: async () => ({ success: true }) },
    messages: [],
  })
  await flush()
  assert.equal(vm.showDeleteDangerZone, false,
    '单租户外壳下只有一个系统，不得显示「删除空间」危险区')
})

// R7-2 守卫（预期绿）：多空间 owner 仍显示删除危险区；单租户非 owner 不显示。
test('R7-2 守卫：多空间 owner 仍显示删除危险区', async (t: TestContext) => {
  const f = fixture(t)
  const vm = mountTenantInfo(f, {
    singleTenant: false,
    role: 'owner',
    tenantApi: { deleteTenant: async () => ({ success: true }) },
    messages: [],
  })
  await flush()
  assert.equal(vm.showDeleteDangerZone, true, '多空间 owner 仍应有删除入口')
})

test('R7-2 守卫：单租户非 owner 不显示删除危险区', async (t: TestContext) => {
  const f = fixture(t)
  const vm = mountTenantInfo(f, {
    singleTenant: true,
    role: 'admin',
    tenantApi: { deleteTenant: async () => ({ success: true }) },
    messages: [],
  })
  await flush()
  assert.equal(vm.showDeleteDangerZone, false, '非 owner 不得显示删除入口')
})

// R7-2-2（预期红）：403 显示本地化受保护文案，不直出英文 err.message。
test('R7-2 删除 403 显示本地化「该空间受保护，无法删除」', async (t: TestContext) => {
  const f = fixture(t)
  const messages: string[] = []
  const english = 'Forbidden: protected workspace cannot be deleted'
  const tenantApi = realTenantApiWith403(f, english)
  const vm = mountTenantInfo(f, {
    singleTenant: false,
    role: 'owner',
    tenantApi,
    messages,
  })
  await flush()

  vm.deleteConfirmName = 'Protected'
  await vm.deleteCurrentTenant()

  const last = messages.at(-1)
  assert.ok(last, '删除失败应提示用户')
  assert.equal(last.includes(english), false,
    `不得直出英文 err.message，实际=${last}`)
  assert.equal(last, PROTECTED,
    `403 应显示本地化受保护文案，实际=${last}`)
})

// R7-2-3（预期红）：6 locale 补受保护文案。
test('R7-2 六 locale 补「该空间受保护，无法删除」', () => {
  const path = findPathWithValue(zhCN, PROTECTED)
  assert.ok(path, `zh-CN 应新增「${PROTECTED}」文案`)
  for (const [name, bundle] of Object.entries({ zhTW, enUS, jaJP, koKR, ruRU })) {
    const value = getByPath(bundle, path!)
    assert.equal(
      typeof value === 'string' && value.trim().length > 0,
      true,
      `${name} 缺少 ${path} 文案`,
    )
  }
})

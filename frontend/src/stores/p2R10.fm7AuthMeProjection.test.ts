/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M7）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json（App.vue:106-109）。
 *
 * 现状：App.vue 的 capabilities watcher 只要 `loaded` 就镜像
 * `authStore.setSingleTenant(enabled)`。同一租户内，部署开关切换前发出的
 * 能力请求可能在 `/auth/me` 之后才返回，用旧的 false 覆盖更新后的投影，
 * 连带清掉归一 marker。
 *
 * 期望（本轮契约）：auth store 暴露 `singleTenantProjected` 标记，只有
 * `/auth/me`（及登录响应的显式投影）把它置 true；capabilities 镜像不得
 * 覆盖已有显式投影。watcher 在 projected=true 时忽略迟到的镜像值。
 *   允许 ② 用等价机制（如按请求代次丢弃更旧响应），但必须让下列行为成立。
 *
 * 预期红（当前 HEAD）：store 无 projected 标记；watcher 无条件覆盖。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { runInNewContext } from 'node:vm'
import * as vue from 'vue'
import * as pinia from 'pinia'
import ts from 'typescript'
import { fixture } from '../test-utils/vueFixture.ts'

const AUTH_STORE = new URL('./auth.ts', import.meta.url)
const APP_SOURCE = readFileSync(new URL('../App.vue', import.meta.url), 'utf8')

function makeStorage() {
  const map = new Map<string, string>()
  return {
    getItem: (key: string) => (map.has(key) ? (map.get(key) as string) : null),
    setItem: (key: string, value: string) => { map.set(key, String(value)) },
    removeItem: (key: string) => { map.delete(key) },
    dump: () => Object.fromEntries(map),
  }
}

function loadAuthStore(t: TestContext, getCurrentUser: () => Promise<unknown>) {
  const f = fixture(t, makeStorage())
  const { useAuthStore } = f.evaluate(readFileSync(AUTH_STORE, 'utf8'), {
    vue,
    pinia,
    '@/api/auth': { userInfoFromApi: (u: unknown) => u, getCurrentUser },
    '@/stores/authPersistence': { persistLoginResponseToStore() {} },
    '@/i18n': { __esModule: true, default: { global: { t: (key: string) => key } } },
    '@/composables/useFont': { reloadFontFromStorage() {} },
    '@/composables/useTheme': { reloadThemeFromStorage() {} },
    '@/composables/preferenceStorage': { resetMigrationLatch() {} },
    '@/api/agent': { BUILTIN_QUICK_ANSWER_ID: 'builtin-quick-answer' },
    '@/api/tenant/invitations': {
      getMyPendingInvitationCount: async () => ({ success: true, data: { pending_count: 0 } }),
      acceptInvitationByToken: async () => ({ success: false }),
    },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/editorResources': { useEditorResourcesStore: () => ({ invalidate() {} }) },
    '@/stores/organization': { useOrganizationStore: () => ({ clearState() {} }) },
    '@/stores/sequencedRefresh': {
      createSequencedRefresh: (fn: (isCurrent: () => boolean) => Promise<unknown>) => ({
        refresh: () => Promise.resolve(fn(() => true)),
        share: () => Promise.resolve(fn(() => true)),
        invalidate() {},
      }),
    },
    '@/stores/capabilities': {
      useCapabilitiesStore: () => ({ refresh: () => {}, reset() {} }),
    },
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  const store: any = useAuthStore()
  t.after(() => store.$dispose())
  return { store }
}

/** 从 App.vue 截出引用 capabilitiesStore.singleTenant 的 watch(...) 调用。 */
function extractCapabilitiesWatch(source: string): string {
  let index = source.indexOf('watch(')
  while (index >= 0) {
    const bodyStart = source.indexOf('(', index)
    let depth = 0
    for (let i = bodyStart; i < source.length; i++) {
      if (source[i] === '(') depth++
      else if (source[i] === ')' && --depth === 0) {
        const block = source.slice(index, i + 1)
        if (block.includes('capabilitiesStore') && block.includes('singleTenant')) return block
        index = source.indexOf('watch(', i + 1)
        break
      }
    }
  }
  assert.fail('App.vue 应保留 capabilitiesStore.singleTenant 的镜像 watch')
}

interface WatchHarness {
  fire: (enabled: boolean) => void
  setCalls: boolean[]
}

function loadAppWatcher(authStore: Record<string, unknown>): WatchHarness {
  const block = extractCapabilitiesWatch(APP_SOURCE)
  const setCalls: boolean[] = []
  const sandboxAuth = {
    setSingleTenant(value: boolean) { setCalls.push(value) },
    ...authStore,
  }
  const capabilitiesStore = { loaded: true, singleTenant: true }
  let captured: ((...args: unknown[]) => void) | null = null
  const exports: any = {}
  runInNewContext(
    `let __captured = null
function watch(_source, cb) { __captured = cb }
${block}
exports.cb = __captured`,
    { exports, console, watch, capabilitiesStore, authStore: sandboxAuth },
  )
  assert.equal(typeof exports.cb, 'function', 'watch 回调应为函数')
  captured = exports.cb
  return {
    setCalls,
    fire(enabled: boolean) {
      capabilitiesStore.singleTenant = enabled
      try {
        captured!(enabled)
      } catch {
        // 回调若按数组解构，用数组形态再试一次。
        captured!([enabled, true])
      }
    },
  }
}

function authMeResponse(singleTenant: boolean) {
  return {
    success: true,
    data: {
      user: {
        id: 'p2-r10-fm7', username: 'p2-r10-fm7',
        email: 'p2-r10-fm7@example.com', tenant_id: 10024,
        is_active: true,
        created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      },
      tenant: { id: 10024, name: '主系统' },
      memberships: [{ tenant_id: 10024, tenant_name: '主系统', role: 'viewer' }],
      single_tenant: singleTenant,
    },
  }
}

// F-M7-1（预期红）：/auth/me 顶层投影应被标记为显式投影。
test('F-M7-1 /auth/me 顶层 single_tenant 标记为显式投影', async t => {
  const { store } = loadAuthStore(t, async () => authMeResponse(true))
  await store.refreshFromAuthMe()
  assert.equal(store.singleTenant, true, '前置：/auth/me 投影已应用')
  assert.equal(store.singleTenantProjected, true,
    '/auth/me 的显式投影必须留下标记，供能力镜像判断先后')
})

// F-M7-2（预期红）：显式投影后，迟到的能力 false 不得覆盖。
test('F-M7-2 显式 /auth/me 投影优先于迟到的能力镜像', () => {
  const harness = loadAppWatcher({
    singleTenant: true,
    singleTenantProjected: true,
  })
  harness.fire(false)
  assert.deepEqual(harness.setCalls, [],
    `已有显式投影时，迟到的 capabilities false 不得写回单租户状态，实际写回=${JSON.stringify(harness.setCalls)}`)
})

// 守卫（预期绿）：尚无显式投影时，能力 true 仍可镜像。
test('F-M7 守卫：无显式投影时能力镜像仍生效', () => {
  const harness = loadAppWatcher({
    singleTenant: false,
    singleTenantProjected: false,
  })
  harness.fire(true)
  assert.deepEqual(harness.setCalls, [true],
    '没有显式投影时，能力确认 true 必须写回 store')
})

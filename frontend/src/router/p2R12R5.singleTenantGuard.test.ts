/**
 * P2 fix_round 12 CP3 修复红阶段（R12-R5 / B2）。
 *
 * 来源：06-review-fixes.md「P2 R12-R5」B2；Codex P2-FINAL-OCR-63E2 #2。
 * `router/singleTenantGuard.ts` 用
 * `capabilitiesStore.singleTenant === true || authStore.singleTenant === true`
 * 决定是否把隐藏深链踢回首页。`/auth/me` 已明确投影关闭外壳时，能力缓存
 * 的旧 true 仍会把组织页等深链踢走，菜单与路由表现不一致。
 *
 * 期望：`singleTenantProjected===true` 时权威投影优先，只看
 * authStore.singleTenant；未投影才回落能力缓存。
 *
 * 红阶段预期：显式 false + 旧能力 true 当前被踢回首页 → RED；守卫绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { fixture } from '../test-utils/vueFixture.ts'

const GUARD = new URL('./singleTenantGuard.ts', import.meta.url)
const HIDDEN_PATH = '/platform/organizations'
const LANDING = '/landing'

type Auth = {
  isLoggedIn: boolean
  singleTenant: boolean
  singleTenantProjected: boolean
}

function loadGuard(
  t: TestContext,
  auth: Auth,
  capabilitySingleTenant: boolean,
) {
  const f = fixture(t)
  const capabilities = { singleTenant: capabilitySingleTenant, refresh: async () => {} }
  const handlers: Array<(to: any, from: any, next: (arg?: unknown) => void) => unknown> = []
  const router = {
    beforeEach(fn: (to: any, from: any, next: (arg?: unknown) => void) => unknown) {
      handlers.push(fn)
    },
  }
  const exports: any = f.evaluate(readFileSync(GUARD, 'utf8'), {
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/capabilities': { useCapabilitiesStore: () => capabilities },
    '@/config/customerAccess': { defaultLandingPath: () => LANDING },
    './singleTenantHiddenRoutes': {
      isHiddenSingleTenantPath: (path?: string) => path === HIDDEN_PATH,
      normalizeSingleTenantPath: (path?: string) => path ?? '',
    },
  })
  exports.installSingleTenantRouteGuard(router)
  assert.equal(handlers.length, 1, '守卫应只注册一个 beforeEach')
  async function navigate(): Promise<unknown> {
    let nextArg: unknown = '__not-called__'
    await handlers[0]!(
      { path: HIDDEN_PATH, query: {} },
      { path: '/previous' },
      (arg?: unknown) => { nextArg = arg },
    )
    return nextArg
  }
  return { navigate }
}

// B2-1（预期红）：权威投影明确 false 时不采信旧能力缓存 true。
test('B2-R5 显式 false + 旧能力 true 不踢隐藏深链', async t => {
  const { navigate } = loadGuard(
    t,
    { isLoggedIn: true, singleTenant: false, singleTenantProjected: true },
    true,
  )
  const nextArg = await navigate()
  assert.equal(nextArg, undefined,
    `权威投影已明确关闭外壳时不得被旧能力缓存反向踢回首页，实际 next=${JSON.stringify(nextArg)}`)
})

// B2 守卫（预期绿）：未投影（模式未知）时仍回落能力缓存。
test('B2-R5 守卫：未投影 + 能力 true 仍按单租户拦截', async t => {
  const { navigate } = loadGuard(
    t,
    { isLoggedIn: true, singleTenant: false, singleTenantProjected: false },
    true,
  )
  assert.equal(await navigate(), LANDING,
    '模式未知时能力投影确认单租户仍应回首页')
})

// B2 守卫（预期绿）：权威投影 true 时仍按单租户拦截。
test('B2-R5 守卫：投影 true + 能力 false 仍按单租户拦截', async t => {
  const { navigate } = loadGuard(
    t,
    { isLoggedIn: true, singleTenant: true, singleTenantProjected: true },
    false,
  )
  assert.equal(await navigate(), LANDING,
    '权威投影确认单租户时隐藏深链仍应回首页')
})

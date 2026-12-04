/**
 * P2 R8 复审补修红阶段（D5，Codex P2-R8-REVIEW-1201 业务轴 C9）：
 * 能力请求失败/未加载时，路由守卫必须沿用 `/auth/me` 已确认的
 * `singleTenant=true`，不能因为 capabilities store 的瞬时 false 放行隐藏深链。
 *
 * 预期红：当前只读 `capabilitiesStore.singleTenant === true`，refresh 未拿到
 * 单租户投影时隐藏路由被放行。
 * 守卫：/auth/me 未确认单租户时保持放行（旧行为）。
 */

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as hiddenRoutes from './singleTenantHiddenRoutes.ts'

const SOURCE = readFileSync(new URL('./singleTenantGuard.ts', import.meta.url), 'utf8')

interface LoadOptions {
  /** capabilities store 在 refresh 前/后的 single_tenant 值；undefined 表示未加载。 */
  capabilityBefore?: boolean
  capabilityAfter?: boolean
  /** auth store 由 /auth/me 确认的 single_tenant。 */
  authConfirmedSingleTenant?: boolean
  isLoggedIn?: boolean
}

function loadGuard(options: LoadOptions = {}) {
  const state = {
    refreshCalls: 0,
    landingCalls: 0,
    singleTenant: options.capabilityBefore,
  }
  const capabilitiesStore = {
    get singleTenant() {
      return state.singleTenant
    },
    loaded: false,
    async refresh() {
      state.refreshCalls += 1
      // 请求失败 / 尚未返回时保持旧值；不写 auth store 已确认的状态。
      if (options.capabilityAfter !== undefined) state.singleTenant = options.capabilityAfter
    },
  }
  const authStore = {
    isLoggedIn: options.isLoggedIn,
    token: options.isLoggedIn ? 'token' : null,
    singleTenant: options.authConfirmedSingleTenant ?? false,
  }
  const exports: any = {}
  const compiled = ts.transpileModule(SOURCE, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  runInNewContext(compiled, {
    exports,
    console,
    require(name: string) {
      if (name === '@/stores/auth') return { useAuthStore: () => authStore }
      if (name === '@/stores/capabilities') return { useCapabilitiesStore: () => capabilitiesStore }
      if (name === '@/config/customerAccess') {
        return {
          defaultLandingPath: () => {
            state.landingCalls += 1
            return '/landing'
          },
        }
      }
      if (name === './singleTenantHiddenRoutes') return hiddenRoutes
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })

  let handler: any = null
  exports.installSingleTenantRouteGuard({
    beforeEach(fn: unknown) {
      handler = fn
    },
  })
  assert.equal(typeof handler, 'function')

  async function navigate(to: Record<string, unknown>) {
    let nextArg: unknown = '__not-called__'
    await handler(
      { query: {}, ...to },
      { path: '/previous' },
      (arg?: unknown) => { nextArg = arg },
    )
    return nextArg
  }
  return { navigate, state }
}

// D5-1（预期红）：能力请求失败（store 停在未加载/false）时沿用 /auth/me。
test('D5-1 能力失败时沿用 /auth/me 已确认的单租户', async () => {
  const { navigate, state } = loadGuard({
    capabilityBefore: false,
    capabilityAfter: false,
    authConfirmedSingleTenant: true,
    isLoggedIn: true,
  })
  const nextArg = await navigate({ path: '/platform/organizations' })
  assert.equal(state.refreshCalls, 1)
  assert.equal(nextArg, '/landing',
    'capabilities 未返回 single_tenant 时，已由 /auth/me 确认的单租户必须继续拦截隐藏深链')
})

// D5-2（守卫）：能力已确认单租户 → 仍拦截。
test('D5-2 能力确认单租户时拦截隐藏深链', async () => {
  const { navigate } = loadGuard({
    capabilityBefore: undefined,
    capabilityAfter: true,
    authConfirmedSingleTenant: true,
    isLoggedIn: true,
  })
  assert.equal(await navigate({ path: '/platform/organizations' }), '/landing')
})

// D5-3（守卫）：/auth/me 未确认单租户、能力也未确认 → 保持放行。
test('D5-3 未确认单租户时隐藏深链放行', async () => {
  const { navigate } = loadGuard({
    capabilityBefore: false,
    capabilityAfter: false,
    authConfirmedSingleTenant: false,
    isLoggedIn: true,
  })
  assert.equal(await navigate({ path: '/platform/organizations' }), undefined)
})

// D5-4（守卫）：未登录深链仍交回鉴权守卫。
test('D5-4 未登录深链仍放行给登录守卫', async () => {
  const { navigate } = loadGuard({
    capabilityBefore: false,
    capabilityAfter: false,
    authConfirmedSingleTenant: true,
    isLoggedIn: false,
  })
  assert.equal(await navigate({ path: '/platform/organizations' }), undefined)
})

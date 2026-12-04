/**
 * T09 票级验收：单租户深链兜底（AC-2 / T09 验收 1）。
 *
 * 直接执行 `singleTenantGuard.ts` 的真实源码（转译后注入桩依赖），
 * 用假 router 捕获 beforeEach 处理器，断言：
 * - singleTenant=true 时 `/platform/organizations`、`/join`、
 *   `settings?section=tenant|members`、`/platform/tenant` 重定向首页；
 * - singleTenant=false 或能力缺失时保持原路由（恢复多空间现状）；
 * - 非隐藏路由不触发能力刷新，避免无谓请求。
 *
 * 这里用源码执行而非静态断言：守卫的核心是 async 能力确认时序，
 * 静态 grep 无法证明“先 refresh 再决定”。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as hiddenRoutes from './singleTenantHiddenRoutes.ts'

const SOURCE = readFileSync(new URL('./singleTenantGuard.ts', import.meta.url), 'utf8')

interface RouteTo {
  path: string
  name?: string
  query?: Record<string, string>
  redirectedFrom?: { path: string }
}

interface LoadOptions {
  /** 能力 store 当前投影；undefined 模拟能力缺失。 */
  singleTenant?: boolean
  /** refresh 后写回的值（未给则沿用 singleTenant）。 */
  afterRefresh?: boolean
}

function loadGuard(options: LoadOptions = {}) {
  const state = {
    refreshCalls: 0,
    landingCalls: 0,
    singleTenant: options.singleTenant,
  }
  const capabilitiesStore = {
    get singleTenant() {
      return state.singleTenant
    },
    async refresh() {
      state.refreshCalls += 1
      if (options.afterRefresh !== undefined) state.singleTenant = options.afterRefresh
    },
  }
  const authStore = { fake: 'auth', isLoggedIn: true }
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
          defaultLandingPath: (_auth: unknown, fallback: string) => {
            state.landingCalls += 1
            return `/landing?from=${fallback}`
          },
        }
      }
      if (name === './singleTenantHiddenRoutes') return hiddenRoutes
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })
  assert.equal(typeof exports.installSingleTenantRouteGuard, 'function')

  let handler: any = null
  const router = {
    beforeEach(fn: unknown) {
      handler = fn
    },
  }
  exports.installSingleTenantRouteGuard(router)
  assert.equal(typeof handler, 'function', 'guard 必须注册到 router.beforeEach')

  async function navigate(to: RouteTo) {
    let nextArg: unknown = '__not-called__'
    const next = (arg?: unknown) => {
      nextArg = arg
    }
    const normalized: RouteTo = { ...to, query: to.query ?? {} }
    await handler(normalized, { path: '/previous' }, next)
    return { nextArg, ...state, nextCalled: nextArg !== '__not-called__' }
  }
  return { navigate, state }
}

test('singleTenant=true：/platform/organizations 与 /join 重定向首页', async () => {
  for (const path of ['/platform/organizations', '/join']) {
    const { navigate } = loadGuard({ singleTenant: true })
    const result = await navigate({ path })
    assert.equal(result.nextCalled, true)
    assert.equal(result.nextArg, '/landing?from=/platform/knowledge-bases', `${path} 应被重定向`)
    assert.equal(result.refreshCalls, 1, '深链必须先刷新能力再决定')
    assert.equal(result.landingCalls, 1)
  }
})

test('singleTenant=true：settings?section=tenant|members 重定向首页', async () => {
  for (const section of ['tenant', 'members']) {
    const { navigate } = loadGuard({ singleTenant: true })
    const result = await navigate({ path: '/platform/settings', name: 'settings', query: { section } })
    assert.equal(result.nextArg, '/landing?from=/platform/knowledge-bases', `section=${section} 应被重定向`)
    assert.equal(result.refreshCalls, 1)
  }
})

test('singleTenant=true：/platform/tenant 的 redirect 来源重定向首页', async () => {
  const { navigate } = loadGuard({ singleTenant: true })
  const result = await navigate({
    path: '/platform/settings',
    name: 'settings',
    // 非隐藏分区，单独验证 redirectedFrom=/platform/tenant 这条分支。
    query: { section: 'general' },
    redirectedFrom: { path: '/platform/tenant' },
  })
  assert.equal(result.nextArg, '/landing?from=/platform/knowledge-bases')
})

test('singleTenant=false：隐藏路由放行并恢复多空间现状', async () => {
  const cases: RouteTo[] = [
    { path: '/platform/organizations' },
    { path: '/join' },
    { path: '/platform/settings', name: 'settings', query: { section: 'tenant' } },
    { path: '/platform/settings', name: 'settings', query: { section: 'members' } },
    {
      path: '/platform/settings',
      name: 'settings',
      query: { section: 'tenant' },
      redirectedFrom: { path: '/platform/tenant' },
    },
  ]
  for (const to of cases) {
    const { navigate } = loadGuard({ singleTenant: false })
    const result = await navigate(to)
    assert.equal(result.nextCalled, true)
    assert.equal(result.nextArg, undefined, `${to.path} 在开关关闭时应原样放行`)
    assert.equal(result.refreshCalls, 1, '仍先确认能力，但不重定向')
    assert.equal(result.landingCalls, 0)
  }
})

test('能力缺失（undefined）按关闭处理，不重定向', async () => {
  const { navigate } = loadGuard({ singleTenant: undefined })
  const result = await navigate({ path: '/platform/organizations' })
  assert.equal(result.nextArg, undefined)
  assert.equal(result.refreshCalls, 1)
})

test('非隐藏路由直接放行，不触发能力刷新', async () => {
  const cases: RouteTo[] = [
    { path: '/platform/knowledge-bases' },
    { path: '/platform/settings', name: 'settings', query: { section: 'general' } },
    { path: '/platform/agents' },
  ]
  for (const to of cases) {
    const { navigate } = loadGuard({ singleTenant: true })
    const result = await navigate(to)
    assert.equal(result.nextArg, undefined)
    assert.equal(result.refreshCalls, 0, `${to.path} 不应无谓刷新能力`)
  }
})

test('能力在 refresh 后才到达时仍能拦截（深链首帧时序）', async () => {
  // 首帧 singleTenant 尚未投影（false/缺失），refresh 后为 true。
  const { navigate, state } = loadGuard({ singleTenant: false, afterRefresh: true })
  const result = await navigate({ path: '/join' })
  assert.equal(result.nextArg, '/landing?from=/platform/knowledge-bases')
  assert.equal(result.refreshCalls, 1)
  assert.equal(state.singleTenant, true)
})

/**
 * P2 CP3 修复轮红阶段（A8）：路由守卫必须规范化 path 变体。
 *
 * Vue Router 默认 strict:false、sensitive:false：/platform/organizations/、
 * 大小写变体、重复斜杠都会命中同一路由，但守卫若用精确字符串比较会放行，
 * 形成 AC-2 禁止的死链。这里用真实守卫源码 + 假 router 断言变体同样重定向，
 * 并确认普通路径不误伤、关闭外壳时恢复原导航。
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

function loadGuard(singleTenant: boolean) {
  const state = { refreshCalls: 0, landingCalls: 0 }
  const capabilitiesStore = {
    singleTenant,
    async refresh() {
      state.refreshCalls += 1
    },
  }
  const exports: any = {}
  const compiled = ts.transpileModule(SOURCE, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  runInNewContext(compiled, {
    exports,
    console,
    require(name: string) {
      if (name === '@/stores/auth') return { useAuthStore: () => ({ isLoggedIn: true }) }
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
  let handler: any = null
  exports.installSingleTenantRouteGuard({ beforeEach(fn: unknown) { handler = fn } })
  assert.equal(typeof handler, 'function')

  async function navigate(to: RouteTo) {
    let nextArg: unknown = '__not-called__'
    await handler({ ...to, query: to.query ?? {} }, { path: '/previous' }, (arg?: unknown) => {
      nextArg = arg
    })
    return { nextArg, ...state }
  }
  return { navigate }
}

const LANDING = '/landing?from=/platform/knowledge-bases'

test('A8 单租户：路径变体同样重定向首页', async () => {
  const variants: RouteTo[] = [
    { path: '/platform/organizations/' },
    { path: '/Platform/Organizations' },
    { path: '//platform//organizations' },
    { path: '/JOIN/' },
    { path: '/platform/settings', name: 'settings', query: { section: 'Tenant' } },
    { path: '/platform/settings', name: 'settings', query: { section: ' members ' } },
    { path: '/platform/settings', name: 'settings', redirectedFrom: { path: '/platform/tenant/' } },
    { path: '/platform/settings', name: 'settings', redirectedFrom: { path: '//Platform//Tenant' } },
  ]
  for (const route of variants) {
    const { navigate } = loadGuard(true)
    const result = await navigate(route)
    assert.equal(result.nextArg, LANDING, `${JSON.stringify(route)} 应被规范化后重定向`)
    assert.equal(result.landingCalls, 1)
  }
})

test('A8 单租户：普通路径不误伤、不触发能力刷新', async () => {
  for (const route of [
    { path: '/platform/knowledge-bases' },
    { path: '/platform/knowledge-bases/' },
    { path: '/platform/settings', name: 'settings', query: { section: 'general' } },
    { path: '/platform/agents' },
  ]) {
    const { navigate } = loadGuard(true)
    const result = await navigate(route)
    assert.equal(result.nextArg, undefined, `${JSON.stringify(route)} 不应被重定向`)
    assert.equal(result.landingCalls, 0)
    assert.equal(result.refreshCalls, 0, '普通路径不应触发能力刷新')
  }
})

test('A8 关闭外壳：变体路径恢复原导航', async () => {
  for (const path of ['/platform/organizations/', '/Platform/Organizations', '/join/']) {
    const { navigate } = loadGuard(false)
    const result = await navigate({ path })
    assert.equal(result.nextArg, undefined, `${path} 关闭外壳时不得重定向`)
    assert.equal(result.landingCalls, 0)
  }
})

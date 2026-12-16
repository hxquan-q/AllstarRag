/**
 * P2 R8 红阶段（C9-3 / C10，Codex #9 / #10）：
 *   - 旧 /platform/tenant 重定向只能终止一次，不能在落地页因 redirectedFrom
 *     仍指向 /platform/tenant 而再次重定向（循环）；
 *   - 未登录深链先走正常鉴权（登录页），不得由单租户守卫直接甩到落地页。
 *
 * 预期红：
 *   - C10-1 当前守卫只看 redirectedFrom，落地页导航仍命中“隐藏候选”，
 *     连续 redirect；
 *   - C9-3 当前守卫不看登录态，未登录用户被重定向到落地页而不是登录页。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as hiddenRoutes from './singleTenantHiddenRoutes.ts'

const SOURCE = readFileSync(new URL('./singleTenantGuard.ts', import.meta.url), 'utf8')

interface LoadOptions {
  singleTenant?: boolean
  afterRefresh?: boolean
  isLoggedIn?: boolean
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
  const authStore = {
    isLoggedIn: options.isLoggedIn,
    token: options.isLoggedIn ? 'token' : null,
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

  async function navigate(to: any) {
    let nextArg: unknown = '__not-called__'
    await handler({ ...to, query: to.query ?? {} }, { path: '/previous' }, (arg?: unknown) => {
      nextArg = arg
    })
    return nextArg
  }
  return { navigate, state }
}

// C10-1（预期红）：/platform/tenant 的重定向落地页必须放行，终止一次跳转。
test('C10-1 /platform/tenant 重定向在落地页终止（不二次重定向）', async () => {
  const { navigate } = loadGuard({ singleTenant: true, isLoggedIn: true })
  const nextArg = await navigate({
    path: '/platform/knowledge-bases',
    redirectedFrom: { path: '/platform/tenant' },
  })
  assert.equal(nextArg, undefined,
    '落地页不得因 redirectedFrom=/platform/tenant 再次被守卫重定向（会造成循环）')
})

// C9-3（预期红）：未登录深链先交给正常鉴权流程。
test('C9-3 未登录访问隐藏深链：放行给登录守卫', async () => {
  const { navigate } = loadGuard({ singleTenant: true, isLoggedIn: false })
  const nextArg = await navigate({ path: '/platform/organizations' })
  assert.equal(nextArg, undefined,
    '未登录时不得重定向到落地页；应由鉴权守卫送去 /login')
})

// 守卫：已登录 + 单租户 → 隐藏路由仍回落地页。
test('C9/C10 守卫：已登录单租户深链仍回落地页', async () => {
  const { navigate, state } = loadGuard({ singleTenant: true, isLoggedIn: true })
  const nextArg = await navigate({ path: '/platform/organizations' })
  assert.equal(nextArg, '/landing')
  assert.equal(state.landingCalls, 1)
})

// 守卫：关闭外壳 → 隐藏路由放行。
test('C9/C10 守卫：关闭外壳放行隐藏路由', async () => {
  const { navigate } = loadGuard({ singleTenant: false, isLoggedIn: true })
  const nextArg = await navigate({ path: '/platform/organizations' })
  assert.equal(nextArg, undefined)
})

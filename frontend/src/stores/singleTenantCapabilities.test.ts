/**
 * T09 票级验收：单租户能力链路（派单用例 5）。
 *
 * 权威链路：GET /auth/capabilities 的 `single_tenant` → capabilities store
 * → App.vue watch 镜像 auth store → 组件/页面消费。断言：
 * - capabilities store 的真实 apply/reset 行为（true/false/缺失/非布尔/reset/
 *   拉取失败保留旧值）；
 * - auth store 有 singleTenant 状态与 setSingleTenant，登出归零、/auth/me
 *   若带字段则同步；
 * - App.vue 有 watch 镜像（行为接线），authPersistence 登录响应不投影单租户、
 *   覆盖判定以已确认投影为前提；
 * - 前端只有 capabilities store 直接请求 /auth/capabilities，组件不得自行请求。
 */
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'

const FRONTEND_SRC = fileURLToPath(new URL('../', import.meta.url))
const CAPABILITIES_SOURCE = readFileSync(new URL('./capabilities.ts', import.meta.url), 'utf8')
const AUTH_SOURCE = readFileSync(new URL('./auth.ts', import.meta.url), 'utf8')
const APP_SOURCE = readFileSync(new URL('../App.vue', import.meta.url), 'utf8')
const PERSISTENCE_SOURCE = readFileSync(new URL('./authPersistence.ts', import.meta.url), 'utf8')

function compile(source: string) {
  return ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

/**
 * 直接执行 capabilities.ts：defineStore 换成“调用 setup 即返回 store”的桩，
 * 避免测试依赖 pinia 安装时序；其余真实逻辑（apply/reset/revision）全部被执行。
 */
function loadCapabilitiesStore(getImpl: () => Promise<unknown>) {
  const auth = { effectiveTenantId: 1 }
  const exports: any = {}
  runInNewContext(compile(CAPABILITIES_SOURCE), {
    exports,
    console,
    require(name: string) {
      if (name === 'vue') return vue
      if (name === 'pinia') {
        return { defineStore: (_id: string, setup: () => unknown) => () => setup() }
      }
      if (name === '@/utils/request') return { get: getImpl }
      if (name === '@/stores/auth') return { useAuthStore: () => auth }
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })
  return exports.useCapabilitiesStore()
}

const okPayload = (singleTenant: unknown) => ({
  success: true,
  data: {
    role: 'owner',
    is_system_admin: false,
    capabilities: [],
    ...(singleTenant === '__absent__' ? {} : { single_tenant: singleTenant }),
  },
})

test('payload.single_tenant=true → store.singleTenant=true（A1）', async () => {
  const store = loadCapabilitiesStore(async () => okPayload(true))
  assert.equal(store.singleTenant.value, false, '初始必须默认 false')
  await store.refresh()
  assert.equal(store.singleTenant.value, true)
})

test('payload.single_tenant=false / 缺失 → false（A2，兼容旧后端）', async () => {
  for (const value of [false, '__absent__']) {
    const store = loadCapabilitiesStore(async () => okPayload(value))
    await store.refresh()
    assert.equal(store.singleTenant.value, false, `value=${String(value)} 应为 false`)
  }
})

test('非布尔真值不得当成开启（A3，严格 === true）', async () => {
  for (const value of ['true', 1, {}]) {
    const store = loadCapabilitiesStore(async () => okPayload(value))
    await store.refresh()
    assert.equal(store.singleTenant.value, false, `value=${JSON.stringify(value)} 不应为 true`)
  }
})

test('reset() 清空 singleTenant（A4，登出/会话失效）', async () => {
  const store = loadCapabilitiesStore(async () => okPayload(true))
  await store.refresh()
  assert.equal(store.singleTenant.value, true)
  store.reset()
  assert.equal(store.singleTenant.value, false)
})

test('能力拉取失败保留上一次投影（不误关单租户外壳）', async () => {
  let mode: 'ok' | 'fail' = 'ok'
  const store = loadCapabilitiesStore(async () => {
    if (mode === 'fail') throw new Error('network')
    return okPayload(true)
  })
  await store.refresh()
  assert.equal(store.singleTenant.value, true)
  mode = 'fail'
  await store.refresh()
  assert.equal(store.singleTenant.value, true, '失败不得把已开启的外壳翻回 false')
})

// ---------- auth store / App.vue / 持久化（A5/A6） ----------

test('auth store 暴露 singleTenant 状态并严格按布尔写入（A5）', () => {
  assert.match(AUTH_SOURCE, /const singleTenant = ref\(false\)/)
  assert.match(
    AUTH_SOURCE,
    /const setSingleTenant = \(enabled: boolean\) => \{\s*const next = enabled === true[\s\S]{0,200}?if \(!next\) resetSingleTenantNormalization\(\)[\s\S]{0,120}?singleTenant\.value = next\s*\}/,
  )
  // 登出/重置路径归零。
  assert.match(AUTH_SOURCE, /singleTenant\.value = false/)
  // /auth/me 只认顶层 single_tenant；不再读 capabilities.single_tenant 回落。
  assert.match(
    AUTH_SOURCE,
    /const projectedSingleTenant = response\.data\?\.single_tenant[\s\S]{0,120}?typeof projectedSingleTenant === 'boolean'[\s\S]{0,80}?setSingleTenant\(projectedSingleTenant\)/,
  )
  // 对外 return 暴露状态与 setter。
  assert.match(AUTH_SOURCE, /^\s*singleTenant,\s*$/m)
  assert.match(AUTH_SOURCE, /^\s*setSingleTenant,\s*$/m)
})

test('App.vue 把 capabilities.singleTenant 镜像到 auth store（A6）', () => {
  // 回调允许写成表达式或代码块（P2 R8 C9-1 在块内加了 loaded 门槛，由 C9-1 单独断言）；
  // 镜像对象、严格布尔写入、immediate 三点不变。
  assert.match(
    APP_SOURCE,
    /watch\(\s*\(\) => capabilitiesStore\.singleTenant,\s*\(enabled\) => (?:authStore\.setSingleTenant\(enabled === true\)|\{[^}]{0,200}?authStore\.setSingleTenant\(enabled === true\)\s*\}),\s*\{ immediate: true \},?\s*\)/,
  )
})

test('登录响应不投影 single_tenant，覆盖判定以已确认投影为前提', () => {
  // 监管者/Codex FOLLOW-4F80：后端 LoginCapabilities 实际没有 single_tenant，
  // 登录响应不投影单租户；覆盖头只有在前端权威投影已确认后才判定。
  assert.ok(!/capabilities\?\.\s*single_tenant/.test(PERSISTENCE_SOURCE),
    '登录响应 LoginCapabilities 无 single_tenant，persistLoginResponseToStore 不得读取')
  assert.match(PERSISTENCE_SOURCE, /authStore\.singleTenantProjected/,
    'selected 覆盖判定必须以已确认的投影标记为前提')
  assert.match(PERSISTENCE_SOURCE, /authStore\.setSelectedTenant\(null, null\)/,
    '未确认投影/单租户下必须清掉覆盖，不写冗余 X-Tenant-ID')
})

test('只有 capabilities store 直接请求 /auth/capabilities（A6，组件不得自行请求）', () => {
  const offenders: string[] = []
  const walk = (dir: string) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (entry.name === 'node_modules' || entry.name === 'dist' || entry.name === 'e2e') continue
      const full = join(dir, entry.name)
      if (entry.isDirectory()) {
        walk(full)
        continue
      }
      if (!/\.(ts|vue)$/.test(entry.name) || /\.test\.ts$/.test(entry.name)) continue
      if (full.endsWith(join('src', 'stores', 'capabilities.ts'))) continue
      const text = readFileSync(full, 'utf8')
      // 注释里提到路由名是允许的；这里只找实际请求字面量。
      if (text.includes("get('/api/v1/auth/capabilities')") || text.includes('get("/api/v1/auth/capabilities")')) {
        offenders.push(full)
      }
    }
  }
  walk(FRONTEND_SRC)
  assert.deepEqual(offenders, [], '组件/页面不得各自请求能力接口')
})

/**
 * P2 fix_round 12 CP3 修复红阶段（R12-R5 / B4）。
 *
 * 来源：06-review-fixes.md「P2 R12-R5」B4；REVIEW-ALLSTARRAG-FULL-FEATURE
 * FE-L1。云之家登录成功（kind !== 'error' 且已持久化 token）时，main.ts
 * 只对 kind==='none' 调 refreshFromAuthMe；成功路径直接进客户侧首页，
 * 首屏会闪多空间外壳（空间切换/组织菜单/分享 tab）。
 *
 * main.ts 顶层直接 bootstrap，难以单测执行；这里用源码契约断言引导顺序：
 *   1. 旧的「仅 none 分支刷新」条件必须消失；
 *   2. 刷新守卫必须覆盖成功路径（kind !== 'error' 或 kind === 'success'）；
 *   3. refreshFromAuthMe 必须早于首屏成功跳转 / app.mount；
 *   4. error 分支仍先展示错误页并 return（不刷新）。
 *
 * 红阶段预期：1/2 当前不满足 → RED；3/4 已满足 → 绿。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const MAIN = new URL('./main.ts', import.meta.url)
const source = readFileSync(MAIN, 'utf8')

function indexOfOrFail(needle: string): number {
  const index = source.indexOf(needle)
  assert.ok(index >= 0, `main.ts 应包含 ${needle}`)
  return index
}

// B4-1（预期红）：不得只对 kind==='none' 刷新；成功路径也要先刷新。
test('B4-R5 云之家登录成功也先 refreshFromAuthMe', () => {
  assert.doesNotMatch(
    source,
    /yzjBoot\.kind\s*===\s*['"]none['"]\s*&&\s*localStorage\.getItem\(['"]weknora_token['"]\)/,
    '不得保留「仅 none 分支刷新」的旧条件；云之家成功登录同样需要先对账 /auth/me',
  )
  assert.match(
    source,
    /yzjBoot\.kind\s*!==\s*['"]error['"]|yzjBoot\.kind\s*===\s*['"]success['"]/,
    '刷新条件必须覆盖云之家登录成功路径（kind !== error 或 kind === success）',
  )
})

// B4 守卫（预期绿）：刷新早于首屏成功跳转与 app.mount。
test('B4-R5 守卫：refreshFromAuthMe 早于首屏挂载/成功跳转', () => {
  const refresh = indexOfOrFail('authStore.refreshFromAuthMe(')
  const mount = indexOfOrFail('app.mount("#app")')
  const successLanding = indexOfOrFail('defaultLandingPath(authStore, "/onboarding/workspace")')
  assert.ok(refresh < mount, 'refreshFromAuthMe 必须早于 app.mount("#app")')
  assert.ok(refresh < successLanding, 'refreshFromAuthMe 必须早于云之家成功首屏跳转')
})

// B4 守卫（预期绿）：错误分支仍先展示错误页并 return，不得落入刷新。
test('B4-R5 守卫：错误分支先展示错误页且不刷新', () => {
  const errorBranch = indexOfOrFail('if (yzjBoot.kind === "error")')
  const refresh = indexOfOrFail('authStore.refreshFromAuthMe(')
  assert.ok(errorBranch < refresh, 'error 分支必须先于刷新返回错误页')
})

/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M3）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json
 *   - router/singleTenantHiddenRoutes.ts:33（编码 key 绕过）
 *   - router/singleTenantHiddenRoutes.ts:51（fragment 被当成 query 值）
 *
 * F-M3：助手返回路径是完整 URL 字符串，`sectionFromQuery` 只做简单 split：
 *   1. `?%73ection=members` 的 key 未解码，与 'section' 不等 → 放行，
 *      但 Vue Router 会解码 key 成 section 并触发守卫 → 返回死链；
 *   2. `?section=members#details` 的 fragment 被并入值，`members#details`
 *      不在隐藏集合 → 放行，但路由解析后 section=members → 被重定向。
 *   期望：编码 key 与 fragment 都按路由同一口径判定为隐藏。
 *
 * 预期红（当前 HEAD）：F-M3-1/F-M3-2 返回 false。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { isHiddenSingleTenantPath } from './singleTenantHiddenRoutes.ts'

// F-M3-1（预期红）：编码后的 section key 不得绕过隐藏判定。
test('F-M3-1 编码 key %73ection=members 不得绕过', () => {
  for (const path of [
    '/platform/settings?%73ection=members',
    '/platform/settings?%73ection=tenant',
    '/platform/settings?foo=1&%73ection=members',
  ]) {
    assert.equal(isHiddenSingleTenantPath(path), true,
      `${path} 的 key 被 Vue Router 解码为 section，守卫会重定向，助手返回路径必须同样判定隐藏`)
  }
})

// F-M3-2（预期红）：fragment 不得被并入 section 值。
test('F-M3-2 带 fragment 的隐藏分区仍判定隐藏', () => {
  for (const path of [
    '/platform/settings?section=members#details',
    '/platform/settings?section=tenant#top',
    '/platform/settings?section=members&panel=users#details',
  ]) {
    assert.equal(isHiddenSingleTenantPath(path), true,
      `${path} 路由解析出的 section 仍是隐藏分区，fragment 不参与 query 值`)
  }
})

// 守卫（预期绿）：非隐藏分区、前缀相近值、关闭口径不受影响。
test('F-M3 守卫：非隐藏 section 与近似值不误伤', () => {
  for (const path of [
    '/platform/settings?section=models',
    '/platform/settings?section=membership',
    '/platform/settings?section=tenantx',
    '/platform/settings?section=',
    '/platform/knowledge-bases?section=members',
  ]) {
    assert.equal(isHiddenSingleTenantPath(path), false, `${path} 不应被判定隐藏`)
  }
})

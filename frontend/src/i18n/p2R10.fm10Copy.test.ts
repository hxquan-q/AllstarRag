/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，F-M10）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json
 *   - en-US.ts:9783（六个 locale 同构）
 *   - PlatformAccountForm.vue:89-91
 *
 * 平台建号在 `auth.default_tenant_mode=tenantless` 下不会立即成为本系统
 * 成员；文案不得承诺“创建即加入 / 作为游客加入”。
 *
 * 预期红（当前 HEAD）：六个 locale 的 platformUserDesc 都承诺加入。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import zhCN from './locales/zh-CN.ts'
import zhTW from './locales/zh-TW.ts'
import enUS from './locales/en-US.ts'
import jaJP from './locales/ja-JP.ts'
import koKR from './locales/ko-KR.ts'
import ruRU from './locales/ru-RU.ts'

const LOCALES: Record<string, any> = {
  'zh-CN': zhCN, 'zh-TW': zhTW, 'en-US': enUS, 'ja-JP': jaJP, 'ko-KR': koKR, 'ru-RU': ruRU,
}

// F-M10-1（预期红）：六个 locale 的 platformUserDesc 不得承诺创建即加入。
test('F-M10-1 tenantless 下平台建号文案不得承诺创建即加入', () => {
  const forbidden: Record<string, RegExp> = {
    'zh-CN': /加入本系统|作为游客加入/,
    'zh-TW': /加入本系統|以遊客身分加入/,
    'en-US': /joins this system|as a guest/i,
    'ja-JP': /参加します|ゲストとして参加/,
    'ko-KR': /참여합니다|게스트로 참여/,
    'ru-RU': /присоединяется|как гость/i,
  }
  for (const [locale, bundle] of Object.entries(LOCALES)) {
    const value = bundle.singleTenant?.userManagement?.platformUserDesc
    assert.equal(typeof value, 'string', `${locale} 缺少 singleTenant.userManagement.platformUserDesc`)
    assert.ok((value as string).trim().length > 0, `${locale} 文案为空`)
    assert.ok(!forbidden[locale].test(value as string),
      `${locale}.platformUserDesc 仍承诺创建即加入/成为游客，但 tenantless 下不会立即成为成员：${value}`)
  }
})

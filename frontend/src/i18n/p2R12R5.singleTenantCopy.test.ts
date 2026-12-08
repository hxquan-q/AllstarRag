/**
 * P2 fix_round 12 CP3 修复红阶段（R12-R5 / B5）。
 *
 * 来源：06-review-fixes.md「P2 R12-R5」B5；REVIEW-ALLSTARRAG-FULL-FEATURE
 * ★ low（FE-L6 / FE-L7 / FE-L8 / BIZ-L3）。单租户中文不再出现「空间」的
 * 指定位置；被移除用户文案改为「已无访问权限，请联系管理员」。
 *
 * 覆盖：
 *   - `inviteRegister.alreadyInSpace` 为多空间共享键，保留原文（含「空间」）；
 *     单租户跨空间链接由后端 410 拦为 invalidTitle（「链接已失效」）；
 *   - zh-CN `auth.workspaceOnboarding.accessRevoked` 改为权限口径；
 *   - ResourceOriginBadge 在 singleTenant=true 时不再优先展示库内租户名
 *     （可能含「空间」），回退「本系统」；
 *   - Login.vue 邀请 banner 标题在单租户下走单租户口径，不再直接拼库内
 *     租户名。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { fixture } from '../test-utils/vueFixture.ts'
import zhCN from './locales/zh-CN.ts'
import zhTW from './locales/zh-TW.ts'

const LOGIN_VUE = new URL('../views/auth/Login.vue', import.meta.url)

// B5-9（守卫）：alreadyInSpace 是多空间共享键，保留多空间原文（含「空间」）；
// 单租户跨空间链接现在由 B3/B3b 在后端拦为 410，前端落到 invalidTitle。
test('B5-R5 alreadyInSpace 保留多空间原文；单租户跨空间走 invalidTitle', () => {
  assert.match(zhCN.inviteRegister.alreadyInSpace, /空间/,
    `zh-CN alreadyInSpace 是多空间共享键，应保留原文（含「空间」），实际=${zhCN.inviteRegister.alreadyInSpace}`)
  assert.match(zhTW.inviteRegister.alreadyInSpace, /空間/,
    `zh-TW alreadyInSpace 是多空间共享键，应保留原文（含「空間」），实际=${zhTW.inviteRegister.alreadyInSpace}`)

  // 单租户跨空间分享链接：后端 LookupByToken 统一 410，匿名访客显示
  // invalidTitle（链接已失效），而不是 alreadyInSpace。
  assert.match(zhCN.inviteRegister.invalidTitle, /失效/,
    `失效提示应为「链接已失效」，实际=${zhCN.inviteRegister.invalidTitle}`)
  const source = readFileSync(LOGIN_VUE, 'utf8')
  assert.match(
    source,
    /if \(!authStore\.isLoggedIn\) \{\s*inviteLookupError\.value = t\('inviteRegister\.invalidTitle'\)/,
    '匿名访客跨空间邀请预览失败必须显示 invalidTitle（链接已失效），而不是 alreadyInSpace',
  )
})

// B5-2（预期红）：被移除用户文案改为权限口径。
test('B5-R5 被移除用户文案为「已无访问权限，请联系管理员」', () => {
  const text = zhCN.auth.workspaceOnboarding.accessRevoked
  assert.match(text, /已无访问权限/, `被移除用户文案应表达「已无访问权限」，实际=${text}`)
  assert.match(text, /请联系管理员/, `被移除用户文案应提示联系管理员，实际=${text}`)
})

// B5-3（预期红）：单租户资源徽标不优先显示可能含「空间」的库内租户名。
test('B5-R5 资源徽标单租户回退「本系统」', async (t: TestContext) => {
  const BADGE = new URL('../components/ResourceOriginBadge.vue', import.meta.url)
  const tStub = (key: string) => ({
    'singleTenant.resourceOrigin.tenant': '本系统',
    'resourceOrigin.tenant': '本空间',
    'singleTenant.resourceOrigin.tenantTooltip': '本系统其他成员创建',
    'resourceOrigin.tenantTooltip': '本空间其他成员创建',
  } as Record<string, string>)[key] ?? key
  // 同一个 test 内复用单个 fixture：fixture(t) 会启用 MockTimers，重复调用会
  // 触发「MockTimers is already enabled」。多次 mount 共用同一渲染器即可。
  const f = fixture(t)
  const mount = async (singleTenant: boolean, currentTenantName: string) => {
    const { vm } = f.component(BADGE, {
      'tdesign-vue-next': { Icon: {} },
      'vue-i18n': { useI18n: () => ({ t: tStub }) },
      '@/stores/auth': { useAuthStore: () => ({ singleTenant, currentTenantName }) },
    }, { variant: 'tenant' })
    await new Promise<void>(resolve => setImmediate(resolve))
    return vm
  }

  const on = await mount(true, '产品空间')
  assert.equal(on.displayText, '本系统',
    `单租户徽标不得显示可能含「空间」的库内租户名，实际=${on.displayText}`)
  const onEmpty = await mount(true, '')
  assert.equal(onEmpty.displayText, '本系统')

  // 守卫：多空间仍优先展示租户名（原行为不变）。
  const off = await mount(false, '产品空间')
  assert.equal(off.displayText, '产品空间')
})

// B5-4（预期红）：Login 邀请 banner 标题在单租户下走单租户口径。
test('B5-R5 Login 邀请 banner 单租户不再直接拼库内租户名', () => {
  const source = readFileSync(LOGIN_VUE, 'utf8')
  const bannerStart = source.indexOf('invite-banner__title')
  assert.ok(bannerStart >= 0, 'Login.vue 应包含邀请 banner 标题')
  const bannerBlock = source.slice(bannerStart, bannerStart + 400)
  assert.match(bannerBlock, /singleTenant/i,
    `单租户下邀请 banner 标题必须走单租户文案分支，不得直接展示库内租户名；片段=${bannerBlock}`)
  // 守卫：多空间分支仍保留 tenant_name 插值。
  assert.match(source, /inviteRegister\.bannerTitle['"],\s*\{\s*tenant:\s*inviteLookup\.tenant_name/,
    '多空间邀请 banner 应保留库内租户名插值')
})

// B3b 守卫（预期绿）：邀请预览（GET token）失效时前端显示本地化「链接已失效」。
// 后端 LookupByToken 对跨空间邀请统一返回 410/ErrInvitationTokenInvalid 后，
// 匿名访客的登录页必须落到 inviteRegister.invalidTitle，不能直出服务端英文。
test('B3b-R5 邀请预览失效时前端显示本地化「链接已失效」', () => {
  const source = readFileSync(LOGIN_VUE, 'utf8')
  assert.match(
    source,
    /if \(!authStore\.isLoggedIn\) \{\s*inviteLookupError\.value = t\('inviteRegister\.invalidTitle'\)/,
    '匿名访客邀请预览失败必须显示本地化 invalidTitle（链接已失效）',
  )
})

/**
 * P2 fix_round 10 前端红阶段（CP3-FIX-P2-R10-RED2，其余 low）。
 *
 * 来源：REVIEW-ALLSTARRAG-P2-EXT-frontend.json
 *   - UserActionDialogs.vue:65（交接成功 toast 仍说「空间已交接」）
 *   - MentionSelector.vue:274（“所属系统”可能显示分享人名字）
 *   - zh-CN.ts:9748（邀请收件箱承诺“按邀请角色”，后端只升不降）
 *   - singleTenantGuard.ts:7-11（无人使用的 re-export）
 *
 * 预期红（当前 HEAD）：前四条均未修。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import zhCN from './locales/zh-CN.ts'
import enUS from './locales/en-US.ts'

const USER_ACTION_DIALOGS = new URL('../views/user-management/UserActionDialogs.vue', import.meta.url)
const GUARD_SOURCE = readFileSync(new URL('../router/singleTenantGuard.ts', import.meta.url), 'utf8')

// L-R10-1（预期红）：交接成功 toast 走单租户中性文案。
test('L-R10-1 单租户交接成功 toast 不再说「空间已交接」', () => {
  const value = (zhCN.singleTenant?.userManagement as any)?.transferSuccess
  assert.equal(typeof value, 'string',
    '缺少 singleTenant.userManagement.transferSuccess；单租户下交接成功仍复用「空间已交接」')
  assert.ok((value as string).trim().length > 0, '交接成功文案为空')
  assert.ok(!(value as string).includes('空间'),
    `单租户交接成功文案不得出现「空间」：${value}`)
  const source = readFileSync(USER_ACTION_DIALOGS, 'utf8')
  assert.match(source, /singleTenant\.userManagement\.transferSuccess/,
    'UserActionDialogs 必须按 singleTenant 选择交接成功文案')
  // 旧 key 保留，关闭外壳恢复。
  assert.equal(zhCN.userManagement.toasts.transferSuccess, '空间已交接')
})

// L-R10-2（预期红）：“所属系统”可能把分享人名字标成系统。
test('L-R10-2 单租户来源标签不得把分享人标成系统', () => {
  const zh = zhCN.singleTenant.mention.belongsToOrg
  assert.ok(!String(zh).includes('所属系统'),
    `orgName 可为分享人用户名，标签不能叫「所属系统」：${zh}`)
  const en = enUS.singleTenant.mention.belongsToOrg
  assert.ok(!/organization|system/i.test(String(en)),
    `en-US 同一字段也依赖中性标签：${en}`)
  // 关闭外壳时的旧标签保留。
  assert.match(String(zhCN.mentionDetail.belongsToOrg), /空间/)
})

// L-R10-3（预期红）：收件箱不得承诺“按邀请角色”，后端只升不降。
test('L-R10-3 邀请收件箱描述不承诺固定角色结果', () => {
  const zh = zhCN.singleTenant.invitationInbox.description
  assert.ok(!/对应角色/.test(String(zh)),
    `后端保留更高现有角色，收件箱不得承诺以邀请角色加入：${zh}`)
  const en = enUS.singleTenant.invitationInbox.description
  assert.ok(!/with that role|as that role/i.test(String(en)),
    `en-US 收件箱描述同样不能承诺固定角色：${en}`)
})

// L-R10-4（预期红，静态）：singleTenantGuard 不再 re-export 辅助函数。
test('L-R10-4 singleTenantGuard 不保留无人使用的 re-export', () => {
  assert.ok(!/export\s*\{[\s\S]*?isHiddenSingleTenantPath[\s\S]*?\}\s*from\s*'\.\/singleTenantHiddenRoutes'/
    .test(GUARD_SOURCE),
    'singleTenantGuard 仍 re-export singleTenantHiddenRoutes 的辅助函数；调用方应直接引 hiddenRoutes')
  assert.ok(!/export\s*\{\s*normalizeSingleTenantSection/.test(GUARD_SOURCE),
    'normalizeSingleTenantSection 应保持私有于 helper 模块')
})

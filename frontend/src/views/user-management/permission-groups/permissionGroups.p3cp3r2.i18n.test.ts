/**
 * P3 CP3 修复轮 2（外部全量审查）红阶段文案：L7 / OQ-B。
 *
 * - L7：部门组删除确认说明「会被云之家同步重建，仅绑定丢失」；全员组说明为
 *   所有在职 viewer（active viewer），不是「在职成员」。
 * - OQ-B：部门组成员警告明确「云之家员工以同步为准」。
 *
 * 只校验 zh-CN / zh-TW 的中文语义；非中文 locale 由 ② 同步英文措辞。
 * 当前预期：L7 / OQ-B 均红。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import {
  LOCALE_BUNDLES,
  getLocaleValueAtPath,
  type LocaleName,
} from '../../../i18n/localeKeyAudit.ts'

const PREFIX = 'userManagement.permissionGroups.'

function zhValue(locale: LocaleName, path: string): string {
  const value = getLocaleValueAtPath(LOCALE_BUNDLES[locale], `${PREFIX}${path}`)
  assert.equal(typeof value, 'string', `${locale}:${path} 必须是字符串`)
  return value as string
}

test('L7 部门组删除确认：说明会被云之家同步重建、仅绑定丢失', () => {
  const cn = zhValue('zh-CN', 'deleteConfirm')
  assert.match(cn, /云之家/, 'zh-CN 删除确认必须说明云之家同步')
  assert.match(cn, /重建/, 'zh-CN 必须说明部门组会被同步重建')
  assert.match(cn, /绑定/, 'zh-CN 必须说明仅绑定丢失')
  assert.equal(cn.includes('成员与绑定会一并删除'), false,
    'zh-CN 不得再写「成员与绑定一并删除」')

  const tw = zhValue('zh-TW', 'deleteConfirm')
  assert.match(tw, /雲之家/, 'zh-TW 删除确认必须说明雲之家同步')
  assert.match(tw, /重建/, 'zh-TW 必须说明部门组会被同步重建')
  assert.match(tw, /綁定/, 'zh-TW 必须说明仅綁定丢失')
  assert.equal(tw.includes('成員與綁定會一併刪除'), false,
    'zh-TW 不得再写「成員與綁定一併刪除」')
})

test('L7 全员组说明：所有在职 viewer（active viewer），不是「在职成员」', () => {
  const cn = zhValue('zh-CN', 'allMembersExistsHint')
  assert.match(cn, /viewer/i, 'zh-CN 必须写 active viewer 口径')
  assert.equal(cn.includes('在职成员'), false, 'zh-CN 不得再写「在职成员」')

  const tw = zhValue('zh-TW', 'allMembersExistsHint')
  assert.match(tw, /viewer/i, 'zh-TW 必须写 active viewer 口径')
  assert.equal(tw.includes('在職成員'), false, 'zh-TW 不得再写「在職成員」')
})

test('OQ-B 部门组成员警告：明确「云之家员工以同步为准」', () => {
  const cn = zhValue('zh-CN', 'warnings.departmentMembers')
  assert.match(cn, /云之家员工/, 'zh-CN 必须明确云之家员工以同步为准')

  const tw = zhValue('zh-TW', 'warnings.departmentMembers')
  assert.match(tw, /雲之家員工/, 'zh-TW 必须明确雲之家員工以同步为准')
})

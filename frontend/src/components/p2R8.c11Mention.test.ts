/**
 * P2 R8 红阶段（C11，Codex #11）：单租户下组织提及不得渲染成可点击的死入口，
 * 应降级为普通来源文本。
 *
 * 预期红：模板里两处组织名仍绑定 @click.stop="handleOrgClick(...)"，
 * handleOrgClick 内部 return 只是让点击无效，仍有可点击外观。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const MENTION = new URL('./MentionSelector.vue', import.meta.url)

test('C11-5 单租户下组织提及降级为普通文本', () => {
  const source = readFileSync(MENTION, 'utf8')
  // 直接扫整份 SFC：模板里存在嵌套 <template>，用非贪婪标签切分会截断。
  // handleOrgClick 只出现在模板绑定里（函数定义是 `function handleOrgClick(`）。
  const clicks = [...source.matchAll(/@click\.stop="handleOrgClick\(/g)]
  assert.ok(clicks.length > 0, '应能定位组织提及的点击绑定')

  for (const click of clicks) {
    const index = click.index ?? 0
    const before = source.slice(Math.max(0, index - 260), index)
    assert.match(before, /!authStore\.singleTenant|singleTenant\s*\?|v-if="!authStore\.singleTenant"/,
      '组织提及的点击绑定必须在单租户下被移除（渲染为普通文本），而不是点击后静默 return')
  }
})

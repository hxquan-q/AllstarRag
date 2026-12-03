/**
 * P2 R8 红阶段（C9，Codex #9）：启动期单租户开关与 OIDC / 编辑器的时序。
 *
 * 契约：
 *   - 能力尚未 loaded 时，App.vue 不得用默认 false 覆盖已确认的 true；
 *   - OIDC 回调读 /auth/me 顶层 single_tenant（不是 capabilities 里的旧字段）；
 *   - 单租户开关迟到翻转时，已打开的分享分区要退回基础设置，不能留空白。
 *
 * 预期红：当前 App.vue 的 watch 立即镜像默认 false；OIDC 只读
 * capabilities.single_tenant；KB 编辑器没有监听开关翻转。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const APP = new URL('../App.vue', import.meta.url)
const KB_EDITOR = new URL('../views/knowledge/KnowledgeBaseEditorModal.vue', import.meta.url)

// 从 watch( 起按括号配对截出整个调用，对尾逗号、换行、缩进写法不敏感。
function extractWatchCall(source: string, start: RegExp): string | null {
  const m = start.exec(source)
  if (!m) return null
  let depth = 0
  for (let i = source.indexOf('(', m.index); i < source.length; i++) {
    if (source[i] === '(') depth++
    else if (source[i] === ')' && --depth === 0) return source.slice(m.index, i + 1)
  }
  return null
}

// C9-1（预期红）：能力 loaded 前不覆盖已确认的 singleTenant。
test('C9-1 能力 loaded 前不覆盖已确认的单租户状态', () => {
  const source = readFileSync(APP, 'utf8')
  const watchBlock = extractWatchCall(source, /watch\(\s*\(\)\s*=>\s*capabilitiesStore\.singleTenant\b/)
  if (watchBlock === null) assert.fail('App.vue 应保留 single_tenant 镜像 watch')
  assert.match(watchBlock, /capabilitiesStore\.loaded|loaded\.value|\.loaded\b/,
    '镜像 watch 必须先确认能力已 loaded，否则默认 false 会覆盖已确认的 true')
})

// C9-2（预期红）：OIDC 读 /auth/me 顶层 single_tenant。
test('C9-2 OIDC 回调读 /auth/me 顶层 single_tenant', () => {
  const source = readFileSync(APP, 'utf8')
  assert.match(source, /data\??\.single_tenant|data\s*:\s*\{[^}]*single_tenant|currentUserResponse\.data\.single_tenant|, single_tenant\s*[,}]/,
    'OIDC 必须先读响应顶层 single_tenant，再回落到 capabilities')
})

// C9-4（预期红）：分享分区在开关迟到翻转时退回基础设置。
test('C9-4 单租户开关翻转时分享分区退回基础设置', () => {
  const source = readFileSync(KB_EDITOR, 'utf8')
  assert.match(source, /watch\(\s*\(\)\s*=>\s*authStore\.singleTenant[\s\S]{0,300}?currentSection\.value\s*=\s*'basic'/,
    '编辑器必须监听 singleTenant 翻转，把已打开的 share 分区退回 basic（避免空白面板）')
})

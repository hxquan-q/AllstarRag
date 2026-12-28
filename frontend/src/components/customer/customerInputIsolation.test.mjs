import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

/**
 * 客户输入区与助手隔离（H2 / M2 / M7 / M8 / M9）。
 *
 * 这些都是组件内部的条件分支，node 环境不能挂载整个 Vue 页面，
 * 因此沿用仓库已有的「读源码 + 正则断言真实分支」做法；
 * 行为层由真实容器走查补证（05-tests.md R1 复验章节）。
 */

const inputField = readFileSync(new URL('../Input-field.vue', import.meta.url), 'utf8')
const attachmentUpload = readFileSync(new URL('../AttachmentUpload.vue', import.meta.url), 'utf8')
const menuVue = readFileSync(new URL('../menu.vue', import.meta.url), 'utf8')
const userMenu = readFileSync(new URL('../UserMenu.vue', import.meta.url), 'utf8')
const chatView = readFileSync(new URL('../../views/chat/index.vue', import.meta.url), 'utf8')
const platformView = readFileSync(new URL('../../views/platform/index.vue', import.meta.url), 'utf8')
const settingsView = readFileSync(new URL('../../views/settings/Settings.vue', import.meta.url), 'utf8')
const customerWelcome = readFileSync(new URL('./CustomerWelcome.vue', import.meta.url), 'utf8')
const productLineStore = readFileSync(new URL('../../stores/productLine.ts', import.meta.url), 'utf8')
const locales = ['zh-CN', 'zh-TW', 'en-US', 'ja-JP', 'ko-KR', 'ru-RU'].map((lang) => ({
  lang,
  source: readFileSync(new URL(`../../i18n/locales/${lang}.ts`, import.meta.url), 'utf8'),
}))

test('M7 customer send drops hidden KB / file / MCP selections but carries uploads', () => {
  // 客户版上传（AC-2）：发送时不再按 customerMode 清空图片/附件，走既有临时文档链路。
  assert.doesNotMatch(inputField, /const imageFiles = props\.customerMode \? \[\]/)
  assert.doesNotMatch(inputField, /const attachmentFiles = props\.customerMode \? \[\]/)
  assert.match(inputField, /const imageFiles = uploadedImages\.value\.map\(img => img\.file\)/)
  assert.match(inputField, /const attachmentFiles = uploadedAttachments\.value/)
  // 隐藏的 @ 提及仍清空（M7 原意保留）。
  assert.match(inputField, /const mentionSource = props\.customerMode \? \[\] : allSelectedItems\.value/)
  assert.match(
    inputField,
    /const steerMentions: MentionRequestItem\[\] = \(props\.embeddedMode \|\| props\.customerMode \? \[\]/,
  )
})

test('M8 customer allows paste, drag-drop and image upload / preview while keeping @ mentions disabled', () => {
  // 客户版上传（AC-1 / AC-2）：拖拽/粘贴/图片入队不再因 customerMode 直接拦截。
  assert.doesNotMatch(inputField, /const handleDroppedFiles = \(files: File\[\]\) => \{[\s\S]*?if \(props\.customerMode\) return;/)
  assert.doesNotMatch(inputField, /const onPaste = \(e: ClipboardEvent\) => \{[\s\S]*?if \(props\.customerMode\) return;/)
  assert.doesNotMatch(inputField, /const addImageFiles = \(files: File\[\]\) => \{[\s\S]*?if \(props\.customerMode\) return;/)
  assert.match(inputField, /const handleDroppedFiles = \(files: File\[\]\) => \{[\s\S]*?const imageFiles = files\.filter\(isImageFile\)/)
  assert.match(inputField, /const addImageFiles = \(files: File\[\]\) => \{[\s\S]*?if \(!isImageUploadEnabledByAgent\.value\) return;/)
  // 图片预览条与 AttachmentUpload 客户/管理员共用（AC-2）。
  assert.match(inputField, /v-if="uploadedImages\.length > 0" class="image-preview-bar"/)
  assert.doesNotMatch(inputField, /<AttachmentUpload v-if="!customerMode"/)
  assert.match(inputField, /<AttachmentUpload ref="attachmentUploadRef"/)
  // @ 提及仍禁用（客户版无知识库/文件/MCP/技能入口）。
  assert.match(inputField, /const isMentionDisabled = computed\(\(\) => \{[\s\S]*?if \(props\.customerMode\) return true;/)
  // @ 标签行仍不对客户渲染；管理员分支入口条件保留。
  assert.match(inputField, /v-if="!customerMode && \(\$slots\.chips \|\| \(!embeddedMode && allSelectedItems\.length > 0\)\)" class="selected-tags-inline"/)
})

test('U1 upload entries live inside the customer branch while admin toolbar stays intact (AC-1 / C6)', () => {
  // 客户分支（v-if="customerMode"）与管理员分支（v-else）各有一对图片/附件按钮。
  const customerBranch = inputField.slice(
    inputField.indexOf('<template v-if="customerMode">'),
    inputField.indexOf('<template v-else>', inputField.indexOf('<template v-if="customerMode">')),
  )
  assert.ok(customerBranch.length > 0, 'customer branch not found')
  assert.match(customerBranch, /<LineSelector\s+v-if="\(productLineStore\?\.lines\.length \?\? 0\) > 1"/)
  assert.match(customerBranch, /v-if="showImageUploadButton"[\s\S]*?class="control-btn image-upload-btn"/)
  assert.match(customerBranch, /class="control-btn attachment-upload-btn"[\s\S]*?attachmentUploadRef\?\.triggerFileSelect\(\)/)
  // 图片按钮沿用 showImageUploadButton（image_upload_enabled === true）；附件按钮对客户常显。
  assert.match(inputField, /const showImageUploadButton = computed\(\(\) => isImageUploadEnabledByAgent\.value\)/)
  assert.doesNotMatch(customerBranch, /AgentSelector|showModelSelector|kb-btn|atButtonRef/)
  // 管理员分支未动：仍保留各自上传按钮与其余工具栏入口。
  const adminBranch = inputField.slice(
    inputField.indexOf('<template v-else>', inputField.indexOf('<template v-if="customerMode">')),
    inputField.indexOf('<template v-if="!customerMode">'),
  )
  assert.ok(adminBranch.length > 0, 'admin branch not found')
  assert.match(adminBranch, /v-if="showImageUploadButton"[\s\S]*?class="control-btn image-upload-btn"/)
  assert.match(adminBranch, /class="control-btn attachment-upload-btn"/)
  assert.match(adminBranch, /class="control-btn kb-btn"/)
  // 两分支各一处，合计两处按钮（客户分支不重复渲染管理员分支）。
  assert.equal((inputField.match(/class="control-btn image-upload-btn"/g) ?? []).length, 2)
  assert.equal((inputField.match(/class="control-btn attachment-upload-btn"/g) ?? []).length, 2)
})

test('U2 allowedTypes / remaining slots are customerMode-gated and match the backend exact rule (AC-2 / AC-3)', () => {
  // 客户传 agent 允许类型；管理端传 undefined（C6 零变化）。
  assert.match(inputField, /:customer-mode="customerMode"/)
  assert.match(inputField, /:remaining-slots="customerMode \? customerRemainingSlots : undefined"/)
  assert.match(inputField, /:allowed-types="customerMode \? agentSupportedFileTypes : undefined"/)
  // 合计 5 个：客户图片入队按合计校验，提示 attachmentTotalTooMany。
  assert.match(inputField, /const CUSTOMER_MAX_TOTAL_ATTACHMENTS = 5;/)
  assert.match(
    inputField,
    /if \(props\.customerMode\) \{\s*if \(customerSelectedTotal\(\) >= CUSTOMER_MAX_TOTAL_ATTACHMENTS\) \{\s*MessagePlugin\.warning\(t\('chat\.attachmentTotalTooMany'/,
  )
  // AttachmentUpload 口径：normalizeExt 去点+小写+精确匹配（不做 jpg/jpeg 互认）；maxFiles 用 ?? 5。
  assert.match(attachmentUpload, /const maxFiles = computed\(\(\) => props\.maxFiles \?\? 5\)/)
  assert.match(attachmentUpload, /const normalizeExt = \(raw: string\) => '\.' \+ String\(raw \?\? ''\)\.trim\(\)\.toLowerCase\(\)\.replace\(\/\^\\\.\/, ''\)/)
  assert.match(attachmentUpload, /const allowedTypeSet = computed\(\(\) => \{[\s\S]*?props\.allowedTypes[\s\S]*?supportedTypes\.value\.map\(normalizeExt\)/)
  assert.match(attachmentUpload, /const typeAllowed = allowedTypeSet\.value \? allowedTypeSet\.value\.has\(ext\) : supportedTypes\.value\.includes\(ext\)/)
  assert.match(attachmentUpload, /:accept="acceptTypes\.join\(','\)"/)
  // 客户版超限文案用 attachmentTotalTooMany（不能弹 attachmentTooMany 误导剩余名额）。
  assert.match(
    attachmentUpload,
    /if \(props\.customerMode\) \{\s*MessagePlugin\.warning\(t\('chat\.attachmentTotalTooMany', \{ max: maxFiles\.value \}\)\)/,
  )
  // 不支持格式即时提示、不加入列表。
  assert.match(attachmentUpload, /MessagePlugin\.warning\(t\('chat\.attachmentTypeNotSupported', \{ name: file\.name \}\)\);\s*continue;/)
  assert.match(attachmentUpload, /if \(ext === '\.' \|\| !typeAllowed\) \{\s*MessagePlugin\.warning\(t\('chat\.attachmentTypeNotSupported'/)
})

test('U3 needs-text prompt is customer-gated, always rendered and present in six locales (AC-1b)', () => {
  // CP3 L2：失败附件不计入提示条件（与 customerSelectedTotal 同口径），仅 1 个失败附件且无文字时不显示提示。
  assert.match(
    inputField,
    /v-if="customerMode && !query\.trim\(\) && !composerLocked && \(uploadedImages\.length \+ uploadedAttachments\.filter\(item => item\.status !== 'failed'\)\.length\) > 0"[\s\S]*?class="attachment-needs-text" role="status"/,
  )
  assert.doesNotMatch(inputField, /\(uploadedImages\.length \+ uploadedAttachments\.length\) > 0"[\s\S]*?class="attachment-needs-text"/)
  assert.match(inputField, /\{\{ \$t\('input\.attachmentNeedsText'\) \}\}/)
  for (const { lang, source } of locales) {
    assert.match(source, /attachmentNeedsText["']?\s*:/, `${lang} must define input.attachmentNeedsText`)
  }
})

test('U4 CP3 R-1 customer drop is left to platform global handler; R-2 line watch clears only on real line change', () => {
  // R-1：客户页拖拽由 platform/index.vue 的 handleGlobalDrop 统一接收，Input-field 的 onDrop 在 preventDefault 后直接返回。
  assert.match(
    inputField,
    /const onDrop = \(e: DragEvent\) => \{\s*e\.preventDefault\(\);\s*(?:\/\/[^\n]*\n\s*)*if \(props\.customerMode\) \{\s*return;\s*\}\s*const files = e\.dataTransfer\?\.files;/,
  )
  // 管理员路径仍在 onDrop 里处理落下的文件。
  assert.match(inputField, /const onDrop = \(e: DragEvent\) => \{[\s\S]*?handleDroppedFiles\(Array\.from\(files\)\)/)
  // R-2：切助手清空改监听 productLineStore.currentLineId（与 chat/index.vue 切产线 watch 同口径），旧值 undefined/空串/相等不清。
  assert.match(
    inputField,
    /watch\(\(\) => productLineStore\.value\?\.currentLineId, \(lineId, prevLineId\) => \{\s*if \(!props\.customerMode\) return;\s*if \(prevLineId === undefined \|\| prevLineId === '' \|\| lineId === prevLineId\) return;\s*clearPendingUploads\(\);/,
  )
  // 旧 selectedAgentId watch 不再承担客户版清空（首次异步对齐误清的根因）。
  const agentWatchStart = inputField.indexOf('watch([selectedAgentId, agentKnowledgeBases, agentKBSelectionMode]')
  assert.ok(agentWatchStart >= 0, 'selectedAgentId watch not found')
  const agentWatchEnd = inputField.indexOf('}, { immediate: true });', agentWatchStart)
  assert.ok(agentWatchEnd > agentWatchStart, 'selectedAgentId watch end not found')
  assert.doesNotMatch(inputField.slice(agentWatchStart, agentWatchEnd), /clearPendingUploads/)
})

test('M9 session switching locks send and stop so nothing lands in the old session', () => {
  assert.match(chatView, /const sessionSwitching = ref\(false\)/)
  assert.match(chatView, /const composerLocked = computed\(\(\) =>[\s\S]*?sessionSwitching\.value/)
  assert.match(chatView, /const handleStopGeneration = \(\) => \{[\s\S]*?if \(sessionSwitching\.value\) return;/)
  assert.match(chatView, /const sendMsg = async[\s\S]*?if \(sessionSwitching\.value\) return;/)
  // 只有最后一次切换负责解锁，被顶掉的旧切换不会提前放行。
  assert.match(chatView, /if \(switchSeq === sessionSwitchSeq\) sessionSwitching\.value = false/)
})

test('H2 customer hides every WeKnora assistant entry point', () => {
  // 回答工具栏「就这条回答问助手」
  assert.match(chatView, /:can-ask-assistant="!embeddedMode && !isCustomer"/)
  assert.match(chatView, /function handleAskAssistant\(messageId\) \{[\s\S]*?if \(isCustomer\.value\) return/)
  // 助手面板 / 悬浮入口 / 页面桥接整体不挂载
  assert.match(
    platformView,
    /<template v-if="!isCustomer">[\s\S]*?<AssistantPanel \/>[\s\S]*?<AssistantLauncher \/>[\s\S]*?<AssistantPageBridge \/>/,
  )
  assert.match(platformView, /if \(customer && assistantStore\.visible\) assistantStore\.close\(\)/)
  // 侧栏助手按钮（桌面 + 窄屏）
  assert.equal((menuVue.match(/assistantStore\.entry === 'sidebar' && !isCustomer/g) ?? []).length, 2)
  // 设置里的助手分区
  assert.match(settingsView, /currentSection === 'assistant' && !isCustomerViewerActive/)
})

test('M2 customer avatar menu hides "all settings" but keeps personal settings', () => {
  assert.match(userMenu, /<div v-if="!isCustomer" class="menu-item" @click="handleSettings">/)
  assert.match(userMenu, /\{\{ \$t\('general\.allSettings'\) \}\}/)
  // 个人设置入口对客户保留（没有 v-if 门槛）。
  assert.match(userMenu, /<div class="menu-item" @click="handleQuickNav\('general'\)">/)
  const personalBlock = userMenu.slice(
    userMenu.indexOf("@click=\"handleQuickNav('general')\"") - 200,
    userMenu.indexOf("@click=\"handleQuickNav('general')\"") + 50,
  )
  assert.doesNotMatch(personalBlock, /v-if="!isCustomer"/)
})

test('AC-11 customer menu exposes a direct agent line settings entry', () => {
  // 入口在客户分支内：同一 div 上同时挂 v-if="isCustomer" 与 agentlines 快捷导航。
  assert.match(
    userMenu,
    /<div v-if="isCustomer" class="menu-item" @click="handleQuickNav\('agentlines'\)">/,
  )
  // 菜单文案用独立 key（E2E 反馈：菜单显示「绑定 agent」，分区标题仍为「产线」）。
  const customerEntryBlock = userMenu.match(
    /<div v-if="isCustomer" class="menu-item" @click="handleQuickNav\('agentlines'\)">[\s\S]*?<\/div>/,
  )
  assert.ok(customerEntryBlock, 'customer agentlines menu item block not found')
  assert.match(customerEntryBlock[0], /\{\{ \$t\('agentLineSettings\.menuLabel'\) \}\}/)
  assert.doesNotMatch(customerEntryBlock[0], /v-if="!isCustomer"/)
  // 管理员侧看不到：全文只有这一处 agentlines 快捷导航，且它只对客户渲染
  // （没有任何「不带 v-if 的同类 menu-item」）。
  assert.equal((userMenu.match(/handleQuickNav\('agentlines'\)/g) ?? []).length, 1)
  assert.doesNotMatch(userMenu, /<div class="menu-item" @click="handleQuickNav\('agentlines'\)">/)
  // handleQuickNav 把 section 拼进 query，落到产线分区（实现处）。
  assert.match(
    userMenu,
    /const handleQuickNav = \(section: string\) => \{[\s\S]*?router\.push\(\{ path: '\/platform\/settings', query: \{ section \} \}\)/,
  )
})

test('F1 customer sidebar gates line grouping on agents readiness (AC-8.2)', () => {
  // 未就绪时 customerLineGroups 必须返回空：分组助手会把产线清单之外的会话
  // 全部塌进「历史」组，所以 ready 闸要放在调用 groupSessionsByProductLine 之前。
  const groupsStart = menuVue.indexOf('const customerLineGroups = computed')
  const groupsCall = menuVue.indexOf('groupSessionsByProductLine(rows', groupsStart)
  assert.ok(groupsStart >= 0, 'customerLineGroups computed must exist')
  assert.ok(groupsCall > groupsStart, 'customerLineGroups must call the grouping helper')
  const groupsBlock = menuVue.slice(groupsStart, groupsCall)
  assert.match(
    groupsBlock,
    /if \(!productLineStore\.ready\) return \[\]/,
    'not-ready must yield no groups (no collapse into the history group)',
  )
  // 骨架闸：未就绪时会话区挂加载骨架，不落「暂无会话」空态；短路保证管理员不实例化 store（C6）。
  assert.match(
    menuVue,
    /const customerLinesNotReady = computed\(\(\) => isCustomer\.value && !useProductLineStore\(\)\.ready\)/,
  )
  assert.match(menuVue, /\|\| customerLinesNotReady\) && filteredGroupedSessions\.length === 0/)
})

test('F6 agents fetch failure surfaces a retry in the welcome area (AC-10)', () => {
  // store：失败可观测（loadFailed 置位）且可重试（清 promise 再拉新请求）。
  assert.match(productLineStore, /const loadFailed = ref\(false\)/)
  assert.match(productLineStore, /\.catch\(\(error\) => \{[\s\S]*?loadFailed\.value = true/)
  assert.match(
    productLineStore,
    /function retryBootstrapAgents\(\): void \{[\s\S]*?bootstrapPromise = null[\s\S]*?bootstrapAgents\(\)/,
  )
  // 欢迎区：loadFailed 且没有任何产线时渲染「加载失败 + 重试」，重试走 store。
  // F13：必须同时要求 !ready，与空态（ready && 0 条）在 ready 维度互斥，
  // 否则「agents 已预取成功后二次 ensure 失败」会双空态块同现（role=status + role=alert）。
  assert.match(
    customerWelcome,
    /const showLoadFailed = computed\(\s*\(\) => productLineStore\.loadFailed && !productLineStore\.ready && lines\.value\.length === 0,?\s*\)/,
  )
  assert.match(customerWelcome, /v-if="showLoadFailed"[^>]*role="alert"/)
  assert.match(customerWelcome, /\{\{ t\('brand\.welcome\.loadFailed'\) \}\}/)
  assert.match(customerWelcome, /\{\{ t\('brand\.welcome\.retry'\) \}\}/)
  assert.match(
    customerWelcome,
    /function retryLoadAgents\(\): void \{[\s\S]*?productLineStore\.retryBootstrapAgents\(\)/,
  )
})

test('F6 welcome loadFailed / retry i18n keys exist in all six locales', () => {
  // 键位对齐由 npm run check-i18n 兜底；这里直接钉住六个语言文件里
  // brand.welcome 块（以 chooseAgent 为锚，避开其他同名 welcome 块）都补齐了两个新 key。
  // 块边界用索引定位而不是 [^}]*：文案值里就有字面量 }（如「欢迎使用{name}」）。
  for (const { lang, source } of locales) {
    const anchor = source.indexOf('chooseAgent')
    assert.ok(anchor >= 0, `${lang}: brand.welcome.chooseAgent not found`)
    const blockStart = source.lastIndexOf('welcome: {', anchor)
    // welcome 是扁平块：闭合处是行首 4 空格缩进的 },
    const blockEnd = source.indexOf('\n    },', anchor)
    assert.ok(blockStart >= 0 && blockEnd > anchor, `${lang}: brand.welcome block not found`)
    const block = source.slice(blockStart, blockEnd)
    assert.match(block, /loadFailed["']?\s*:/, `${lang} must define brand.welcome.loadFailed`)
    assert.match(block, /retry["']?\s*:/, `${lang} must define brand.welcome.retry`)
  }
})

test('R3-3 cold-start hydration (empty -> agent id) does not navigate away', () => {
  // agents 异步返回后 reconcile 把 '' 改成绑定 agent id；这不是用户主动切线，
  // watcher 必须跳过，否则冷启动直达历史会话会被弹回新对话页。
  assert.match(
    chatView,
    /prevLineId === undefined \|\| prevLineId === '' \|\| lineId === prevLineId/,
  )
})

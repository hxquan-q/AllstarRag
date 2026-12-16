/**
 * P2 CP3 修复轮红阶段（A2）：单租户下全局命令面板不得渲染「打开共享空间」。
 *
 * 直接执行 GlobalCommandPalette.vue 里真实的 `allCommands` 过滤逻辑：
 * singleTenant=true 时 open-organizations 必须被过滤；关闭外壳时保留（守卫）。
 * 点击该命令会 router.push('/platform/organizations')，被 guard 重定向首页，
 * 可见入口即 AC-2 禁止的死链。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'

const FILE = new URL('./GlobalCommandPalette.vue', import.meta.url)

function scriptText(): string {
  const source = readFileSync(FILE, 'utf8')
  const matched = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)
  assert.ok(matched, 'GlobalCommandPalette.vue 应有 script setup')
  return matched[1]!
}

function extract(names: string[]): string {
  const ast = ts.createSourceFile('palette.ts', scriptText(), ts.ScriptTarget.Latest, true)
  const chunks: string[] = []
  for (const name of names) {
    const statement = ast.statements.find(s => {
      if (ts.isVariableStatement(s)) {
        return s.declarationList.declarations.some(
          d => ts.isIdentifier(d.name) && d.name.text === name,
        )
      }
      return ts.isFunctionDeclaration(s) && s.name?.text === name
    })
    assert.ok(statement, `应定义 ${name}`)
    chunks.push(statement.getText(ast))
  }
  return chunks.join('\n')
}

function commandIds(singleTenant: boolean): string[] {
  const code = `${extract(['CUSTOMER_COMMAND_IDS', 'isCustomerPalette', 'allCommands'])}
exports.__result = allCommands`
  const exports: any = {}
  runInNewContext(ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports,
    console,
    computed: vue.computed,
    isCustomerViewer: () => false,
    buildCommands: () => [
      { id: 'open-agents', run() {} },
      { id: 'open-organizations', run() {} },
      { id: 'open-settings', run() {} },
    ],
    authStore: { hasRole: () => true, singleTenant },
    deploymentCapabilities: { isSupported: () => true },
    commandPaletteStore: { closePalette() {} },
    router: { push() {} },
    t: (key: string) => key,
  })
  return (exports.__result.value as { id: string }[]).map(c => c.id)
}

test('A2 命令面板：singleTenant=true 不产出 open-organizations', () => {
  const ids = commandIds(true)
  assert.equal(ids.includes('open-organizations'), false, '单租户不得渲染共享空间命令')
  assert.equal(ids.includes('open-agents'), true, '其他命令不受影响')
})

test('A2 命令面板：singleTenant=false 保留 open-organizations（守卫）', () => {
  assert.equal(commandIds(false).includes('open-organizations'), true)
})

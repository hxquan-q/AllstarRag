/**
 * P2 CP3 修复轮红阶段（A2）：MentionSelector 的组织点击在单租户下不得跳死链。
 *
 * 组织提及来自历史共享数据；点击 handleOrgClick 会 router.push
 * ('/platform/organizations')，单租户下被 guard 重定向首页。红阶段要求
 * singleTenant=true 时不再跳转；关闭外壳保持原行为（守卫）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'

const FILE = new URL('./MentionSelector.vue', import.meta.url)

function loadHandleOrgClick(singleTenant: boolean) {
  const source = readFileSync(FILE, 'utf8')
  const matched = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)
  assert.ok(matched, 'MentionSelector.vue 应有 script setup')
  const ast = ts.createSourceFile('mention.ts', matched[1]!, ts.ScriptTarget.Latest, true)
  const statement = ast.statements.find(
    s => ts.isFunctionDeclaration(s) && s.name?.text === 'handleOrgClick',
  )
  assert.ok(statement, '应定义 handleOrgClick')

  const pushes: unknown[] = []
  const router = {
    push(target: unknown) {
      pushes.push(target)
      return Promise.resolve()
    },
  }
  const authStore = { singleTenant }
  const exports: any = {}
  const code = `${statement.getText(ast)}\nexports.__result = handleOrgClick`
  runInNewContext(ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports,
    console,
    router,
    authStore,
    useAuthStore: () => authStore,
  })
  return { handle: exports.__result as (name?: string) => void, pushes }
}

test('A2 MentionSelector：singleTenant=true 不跳 /platform/organizations', () => {
  const { handle, pushes } = loadHandleOrgClick(true)
  handle('历史共享组织')
  assert.deepEqual(pushes, [], '单租户下组织提及不得跳转组织页死链')
})

test('A2 MentionSelector：singleTenant=false 保留原跳转（守卫）', () => {
  const { handle, pushes } = loadHandleOrgClick(false)
  handle('历史共享组织')
  assert.deepEqual(pushes, ['/platform/organizations'])
})

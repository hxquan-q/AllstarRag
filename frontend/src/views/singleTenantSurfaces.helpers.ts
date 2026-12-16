/**
 * T09/P2 单租户入口验收的共享测试工具（拆分自 singleTenantSurfaces.test.ts，
 * 断言与实现不变，只为满足 C3 文件行数上限）。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { compile } from '@vue/compiler-dom'
import { parse as parseSfc } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'

export type VNode = { type: unknown; props?: Record<string, any> | null; children: unknown }

const resolvingVue = { ...vue, resolveComponent: (name: string) => ({ name }) }

export function compileTemplate(file: URL, source: string) {
  const { descriptor } = parseSfc(source, { filename: file.pathname })
  assert.ok(descriptor.template, `${file.pathname} 应包含模板`)
  const { code } = compile(descriptor.template.content, {
    mode: 'function', prefixIdentifiers: true, filename: file.pathname,
  })
  return new Function('Vue', code)(resolvingVue) as (ctx: any, cache: unknown[]) => VNode
}

export function flatten(vnode: unknown, out: VNode[] = []): VNode[] {
  if (vnode == null || typeof vnode === 'boolean') return out
  if (Array.isArray(vnode)) { for (const item of vnode) flatten(item, out); return out }
  const node = vnode as VNode
  out.push(node)
  let children: unknown = node.children
  if (typeof children === 'function' && children.length === 0) children = children()
  if (Array.isArray(children)) flatten(children, out)
  else if (children && typeof children === 'object') {
    for (const slot of Object.values(children as Record<string, unknown>)) {
      if (typeof slot === 'function' && slot.length === 0) flatten(slot(), out)
    }
  }
  return out
}

export function renderWith(vm: any, renderer: (ctx: any, cache: unknown[]) => VNode): VNode[] {
  const ctx = new Proxy(vm, {
    get(target, key: string) {
      if (key === '$t') return (k: string) => k
      const props = target.$props
      if (props && key in props) return props[key]
      return target[key]
    },
    set(target, key: string, value: unknown) { target[key] = value; return true },
  })
  const originalWarn = console.warn
  console.warn = () => {}
  try { return flatten(renderer(ctx, [])) } finally { console.warn = originalWarn }
}

function hasClass(node: VNode, className: string): boolean {
  const value = node.props?.class
  const matches = (raw: unknown): boolean =>
    typeof raw === 'string' && raw.split(/\s+/).includes(className)
  if (Array.isArray(value)) return value.some(matches)
  if (value && typeof value === 'object') return (value as Record<string, boolean>)[className] === true
  return matches(value)
}

export const classPresent = (nodes: VNode[], className: string) =>
  nodes.some(n => hasClass(n, className))
export const texts = (nodes: VNode[]) =>
  nodes.map(n => n.children).filter(c => typeof c === 'string') as string[]

export function scriptText(file: URL) {
  const source = readFileSync(file, 'utf8')
  const matched = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)
  assert.ok(matched, `${file.pathname} 应有 script setup`)
  return matched[1]!
}

export function extractDeclarations(file: URL, names: string[]): string {
  const ast = ts.createSourceFile('extract.ts', scriptText(file), ts.ScriptTarget.Latest, true)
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
    assert.ok(statement, `${file.pathname} 应定义 ${name}`)
    chunks.push(statement.getText(ast))
  }
  return ts.transpileModule(chunks.join('\n'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

export function evaluate(file: URL, names: string[], expression: string, deps: Record<string, unknown>) {
  const code = `${extractDeclarations(file, names)}\nexports.__result = (${expression})`
  const exports: any = {}
  runInNewContext(code, { exports, console, ...deps })
  return exports.__result
}

export const authWith = (singleTenant: boolean, extra: Record<string, unknown> = {}) => ({
  singleTenant,
  ...extra,
})

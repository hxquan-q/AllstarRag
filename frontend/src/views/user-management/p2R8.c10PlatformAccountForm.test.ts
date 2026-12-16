/**
 * P2 R8 红阶段（C10 前端，Codex #10）：单租户下平台账号表单默认
 * platformUser，并且不再展示必然 403 的「开通空间」动作。
 *
 * 预期红：当前 mode 默认 'provision'，且两个模式按钮都渲染。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { fixture } from '../../test-utils/vueFixture.ts'
import { compileTemplate, flatten, renderWith } from '../singleTenantSurfaces.helpers.ts'

const FORM = new URL('./PlatformAccountForm.vue', import.meta.url)
const SOURCE = readFileSync(FORM, 'utf8')

function mountForm(t: any, singleTenant: boolean) {
  const f = fixture(t)
  const auth = vue.reactive({ singleTenant })
  const { vm } = f.component(FORM, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': {
      MessagePlugin: { error() {}, success() {} },
    },
    '@/api/user-management': {
      provisionOwnerSpace: async () => ({ success: true }),
      resolveUserManagementError: (error: unknown) => String(error),
    },
    '@/api/system': {
      createSystemUser: async () => ({ success: true }),
      listAllUsers: async () => ({ users: [] }),
    },
    '@/stores/auth': { useAuthStore: () => auth },
  }, { visible: false })
  return { vm, auth }
}

function hasProvisionRadio(vm: any): boolean {
  const render = compileTemplate(FORM, SOURCE)
  return flatten(renderWith(vm, render)).some(
    node => node.props && (node.props.value === 'provision' || node.props['value'] === 'provision'),
  )
}

// C10-3（预期红）：单租户时默认 platformUser。
test('C10-3 单租户平台账号表单默认 platformUser', async t => {
  const { vm } = mountForm(t, true)
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  assert.equal(vm.mode, 'platformUser',
    '单租户下默认模式必须是 platformUser（开通空间入口在单租户下必然 403）')
})

// C10-4（预期红）：单租户不渲染开通空间模式。
test('C10-4 单租户表单不渲染开通空间动作', async t => {
  const { vm } = mountForm(t, true)
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  assert.equal(hasProvisionRadio(vm), false,
    '单租户下不得保留「开通空间」单选项（必 403 的建空间动作）')
})

// 守卫：关闭外壳时保留开通空间能力与默认模式。
test('C10-4 守卫：关闭外壳保留开通空间模式', async t => {
  const { vm } = mountForm(t, false)
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
  assert.equal(vm.mode, 'provision', '关闭外壳时保持原默认模式')
  assert.equal(hasProvisionRadio(vm), true, '关闭外壳时必须保留开通空间入口')
})

/**
 * P3 终态审查修复红阶段：L5。
 *
 * 来源：REVIEW-ALLSTARRAG-P3-FINAL-2026-12-10-SUMMARY.md
 *   - L5：保存失败后重拉列表也失败时，PermissionGroupsTab 的 catch 不得清空
 *     groups（否则编辑器卸载、未保存勾选丢失）。只写测试，不改生产实现。
 */
import assert from 'node:assert/strict'
import test from 'node:test'
import { flush } from '../../../test-utils/vueFixture.ts'
import {
  TAB_RENDER, allGroup, deptGroup, find, makeApi, mountTab, plain, renderFrom,
} from './permissionGroupsTestKit.ts'

test('L5 保存后重拉失败不得清空 groups 或卸载编辑器', async (t) => {
  const { api } = makeApi()
  let listCalls = 0
  api.listPermissionGroups = async () => {
    listCalls += 1
    if (listCalls === 1) return [deptGroup, allGroup]
    throw new Error('p3 final fake: 保存后重拉失败')
  }

  const { vm } = await mountTab(t, api)
  assert.equal(plain(vm.groups).length, 2, '首次加载应拿到两个组')

  vm.selectGroup(deptGroup)
  await flush()
  assert.equal(vm.selectedGroup?.id, deptGroup.id, '选中组后编辑器应挂载')

  const before = renderFrom(TAB_RENDER, vm)
  assert.ok(find(before, 'PermissionGroupEditor'),
    '首次加载后编辑器必须已渲染')

  // 编辑器保存成功会触发父层 load()；这里模拟保存后重拉失败。
  await vm.load()
  await flush()

  assert.equal(plain(vm.groups).length, 2,
    'L5：catch 不得清空 groups，否则编辑器被卸载、草稿丢失')
  assert.equal(vm.selectedGroup?.id, deptGroup.id,
    'L5：重拉失败后仍须保留 selectedGroup')
  assert.ok(vm.loadError, 'L5：仍要展示重拉失败错误')

  const after = renderFrom(TAB_RENDER, vm)
  assert.ok(find(after, 'PermissionGroupEditor'),
    'L5：重拉失败后编辑器必须保持挂载，未保存勾选不得丢失')
})

/**
 * P3 终态审查修复红阶段：S3。
 *
 * 来源：REVIEW-ALLSTARRAG-P3-FINAL-2026-12-10-SUMMARY.md
 *   - S3：OperationLog 的 actionLabel 删除无消费者的 `typeof label === 'string'`
 *     回落，直接取「主管理员」文案键（静态）。
 *
 * 只写测试，不改生产实现。
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const OPERATION_LOG = new URL('./OperationLog.vue', import.meta.url)

test('S3 actionLabel 不再保留 typeof label === string 回落', () => {
  const source = readFileSync(OPERATION_LOG, 'utf8')
  assert.doesNotMatch(source, /typeof\s+label\s*===/,
    'S3：tm() 返回的已是编译期字符串，不得再保留 typeof string 回落')
})

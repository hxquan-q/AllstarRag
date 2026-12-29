import assert from 'node:assert/strict'
import test from 'node:test'
import { uploadLocalAttachments } from './localAttachmentUpload'

// T02 红阶段：契约由测试先行固定（T01 实现 localAttachmentUpload.ts 对齐）：
// uploadLocalAttachments({
//   attachments, upload(file, attachment) => Promise<{ documentId: string, status: string }>,
//   remove(documentId) => Promise<void>, uploadedImageDocumentIds?: string[],
//   preexistingDocumentIds?: string[]
// }) => Promise<{ ok: boolean }>
// 内部 Promise.allSettled；全部成功返回 { ok: true }，附件各自写入 documentId 并把
// upload 返回的 status 写回附件；任一失败：清理本轮所有已成功临时文档
// （附件 + uploadedImageDocumentIds + preexistingDocumentIds），同一 id 只删一次，
// 把传入的每个附件还原为 status='local'、documentId 清空，返回 { ok: false, ... }；
// remove 失败只吞掉/console.error，不影响返回结果。
// CP3-FIX R1（F7/F2）：status 改为必填并断言成功分支写回；新增 preexistingDocumentIds
// 参数断言——失败时并入清理 Set 去重，成功时不删。

function makeAttachment(id: string, name: string) {
  return {
    file: new File(['content-' + id], name, { type: 'application/pdf' }),
    id,
    name,
    size: 10,
    type: 'application/pdf',
    status: 'local' as string,
    documentId: undefined as string | undefined,
  }
}

function deferredUpload(docId: string, status: string = 'completed') {
  return { documentId: docId, status }
}

test('全部成功：附件各自写入 documentId，不调用删除', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removed: string[] = []
  const uploadedFiles: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    uploadedImageDocumentIds: ['img-doc-1'],
    upload: async (file, attachment) => {
      uploadedFiles.push(file.name)
      return deferredUpload(`doc-${attachment.id}`)
    },
    remove: async (documentId) => {
      removed.push(documentId)
    },
  })

  assert.equal(result.ok, true)
  assert.deepEqual(uploadedFiles, ['a.pdf', 'b.pdf'])
  assert.equal(attachments[0].documentId, 'doc-a1')
  assert.equal(attachments[1].documentId, 'doc-a2')
  assert.deepEqual(removed, [])
})

test('A 失败、B 迟到才成功：B 与图片临时文档都被清理，A/B 还原为 local 且无 documentId', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removed: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    uploadedImageDocumentIds: ['img-doc-1'],
    upload: async (_file, attachment) => {
      if (attachment.id === 'a1') {
        throw new Error('A upload failed')
      }
      // B 晚于 A 的失败才 resolve（模拟在途请求迟到成功）
      await new Promise<void>((resolve) => setTimeout(resolve, 20))
      return deferredUpload('doc-b-late')
    },
    remove: async (documentId) => {
      removed.push(documentId)
    },
  })

  assert.equal(result.ok, false)
  assert.ok(removed.includes('doc-b-late'), 'B 迟到成功的临时文档必须被删除')
  assert.ok(removed.includes('img-doc-1'), '已上传图片的临时文档必须被删除')
  assert.equal(removed.length, 2)
  assert.equal(attachments[0].status, 'local')
  assert.equal(attachments[0].documentId, undefined)
  assert.equal(attachments[1].status, 'local')
  assert.equal(attachments[1].documentId, undefined)
})

test('失败后同一批附件再跑一次（上传改成功）仍可重新上传成功', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removed: string[] = []
  let failRound = true

  const upload = async (_file: unknown, attachment: { id: string }) => {
    if (failRound && attachment.id === 'a1') {
      throw new Error('first round failed')
    }
    return deferredUpload(`doc-${attachment.id}-${failRound ? 'r1' : 'r2'}`)
  }
  const remove = async (documentId: string) => {
    removed.push(documentId)
  }

  const first = await uploadLocalAttachments({
    attachments,
    upload,
    remove,
    uploadedImageDocumentIds: [],
  })
  assert.equal(first.ok, false)
  assert.ok(removed.includes('doc-a2-r1'), '第一轮 B 成功的临时文档必须被清理')
  assert.equal(attachments[0].status, 'local')
  assert.equal(attachments[0].documentId, undefined)
  assert.equal(attachments[1].status, 'local')
  assert.equal(attachments[1].documentId, undefined)

  failRound = false
  const removedBeforeRetry = removed.length
  const second = await uploadLocalAttachments({
    attachments,
    upload,
    remove,
    uploadedImageDocumentIds: [],
  })

  assert.equal(second.ok, true)
  assert.equal(attachments[0].documentId, 'doc-a1-r2')
  assert.equal(attachments[1].documentId, 'doc-a2-r2')
  assert.equal(removed.length, removedBeforeRetry, '重试成功不应触发清理')
})

test('删除接口报错不影响返回结果，附件仍还原为 local', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removeAttempts: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    uploadedImageDocumentIds: ['img-doc-1'],
    upload: async (_file, attachment) => {
      if (attachment.id === 'a1') {
        throw new Error('A upload failed')
      }
      return deferredUpload('doc-b')
    },
    remove: async (documentId) => {
      removeAttempts.push(documentId)
      throw new Error('remove failed: ' + documentId)
    },
  })

  assert.equal(result.ok, false)
  assert.ok(removeAttempts.includes('doc-b'))
  assert.ok(removeAttempts.includes('img-doc-1'))
  assert.equal(attachments[0].status, 'local')
  assert.equal(attachments[0].documentId, undefined)
  assert.equal(attachments[1].status, 'local')
  assert.equal(attachments[1].documentId, undefined)
})

test('全部成功：upload 返回的 status 写回各自附件（F7）', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removed: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    upload: async (_file, attachment) =>
      deferredUpload(`doc-${attachment.id}`, attachment.id === 'a1' ? 'ready' : 'uploaded'),
    remove: async (documentId) => {
      removed.push(documentId)
    },
  })

  assert.equal(result.ok, true)
  assert.equal(attachments[0].documentId, 'doc-a1')
  assert.equal(attachments[0].status, 'ready')
  assert.equal(attachments[1].documentId, 'doc-a2')
  assert.equal(attachments[1].status, 'uploaded')
  assert.deepEqual(removed, [])
})

test('失败：preexistingDocumentIds 与本轮成功附件、图片文档合并去重后一起清理（F2）', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf'), makeAttachment('a2', 'b.pdf')]
  const removed: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    uploadedImageDocumentIds: ['img-doc-1'],
    preexistingDocumentIds: ['pre-old-1', 'pre-old-2', 'img-doc-1', 'doc-a2'],
    upload: async (_file, attachment) => {
      if (attachment.id === 'a1') {
        throw new Error('A upload failed')
      }
      return deferredUpload('doc-a2')
    },
    remove: async (documentId) => {
      removed.push(documentId)
    },
  })

  assert.equal(result.ok, false)
  assert.equal(removed.length, 4, '同一 id 只删一次，应恰好删除 4 个不同 id')
  assert.deepEqual([...removed].sort(), ['doc-a2', 'img-doc-1', 'pre-old-1', 'pre-old-2'])
  assert.equal(attachments[0].status, 'local')
  assert.equal(attachments[0].documentId, undefined)
  assert.equal(attachments[1].status, 'local')
  assert.equal(attachments[1].documentId, undefined)
})

test('全部成功：preexistingDocumentIds 不被删除（F2）', async () => {
  const attachments = [makeAttachment('a1', 'a.pdf')]
  const removed: string[] = []

  const result = await uploadLocalAttachments({
    attachments,
    uploadedImageDocumentIds: ['img-doc-1'],
    preexistingDocumentIds: ['pre-old-1', 'pre-old-2'],
    upload: async (_file, attachment) => deferredUpload(`doc-${attachment.id}`, 'ready'),
    remove: async (documentId) => {
      removed.push(documentId)
    },
  })

  assert.equal(result.ok, true)
  assert.equal(attachments[0].documentId, 'doc-a1')
  assert.equal(attachments[0].status, 'ready')
  assert.deepEqual(removed, [], '成功分支不应删除任何临时文档（含预存文档）')
})

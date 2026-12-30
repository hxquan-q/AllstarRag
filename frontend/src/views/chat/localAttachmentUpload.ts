/** 本函数只关心本轮临时上传用到的字段，便于纯函数单测传入普通对象。 */
export interface LocalAttachmentItem {
  file: File
  id: string
  status: string
  documentId?: string
  progress?: number
  error?: string
}

export interface LocalAttachmentUploadResult {
  documentId: string
  /** 后端临时附件状态（uploaded/processing/ready/failed）。 */
  status: string
}

export interface UploadLocalAttachmentsParams<TAttachment extends LocalAttachmentItem = LocalAttachmentItem> {
  attachments: TAttachment[]
  upload: (file: File, attachment: TAttachment) => Promise<LocalAttachmentUploadResult>
  remove: (documentId: string) => Promise<void>
  uploadedImageDocumentIds?: string[]
  /** 本次发送前已带 documentId 的附件（会话内已自动上传成功），失败时一并清理。 */
  preexistingDocumentIds?: string[]
}

export interface UploadLocalAttachmentsResult {
  ok: boolean
  /** 首个失败原因，供调用方弹既有错误提示（成功时无）。 */
  error?: unknown
}

/**
 * 上传本轮本地附件（首条发送、新会话页带过来的文件等）。
 *
 * 用 Promise.allSettled 等全部请求结算后再做决定：全部成功则把 documentId 与 status
 * 写回各自附件并返回成功；任一失败则把本轮已产生的临时文档（本轮成功的附件 + 已上传
 * 图片 + 发送前已带 documentId 的附件）逐个删除（同一 id 只删一次，删除失败只记日志），
 * 附件全部还原为待上传的 'local' 状态并清空 documentId，返回失败。这样迟到的成功请求
 * 也会被纳入清理，不会把旧临时文档 id 留给下一次重试。
 */
export async function uploadLocalAttachments<TAttachment extends LocalAttachmentItem>(
  params: UploadLocalAttachmentsParams<TAttachment>,
): Promise<UploadLocalAttachmentsResult> {
  const {
    attachments,
    upload,
    remove,
    uploadedImageDocumentIds = [],
    preexistingDocumentIds = [],
  } = params
  const settled = await Promise.allSettled(attachments.map(async (attachment) => {
    attachment.status = 'uploading'
    // 只为拿到 document id；后台解析由后端在发消息时等待。
    const result = await upload(attachment.file, attachment)
    attachment.documentId = result.documentId
    return result
  }))

  const failed = settled.find((item): item is PromiseRejectedResult => item.status === 'rejected')
  if (!failed) {
    settled.forEach((item, index) => {
      if (item.status !== 'fulfilled') return
      attachments[index].status = item.value.status
    })
    return { ok: true }
  }

  const documentIds = new Set<string>(
    [...uploadedImageDocumentIds, ...preexistingDocumentIds].filter(Boolean),
  )
  attachments.forEach((attachment) => {
    if (attachment.documentId) documentIds.add(attachment.documentId)
  })
  await Promise.all([...documentIds].map(async (documentId) => {
    try {
      await remove(documentId)
    } catch (error) {
      console.error('[Attachment] Failed to remove temporary document:', documentId, error)
    }
  }))

  // 所有附件（含失败与迟到成功的）都回到待上传态，便于用户直接重试。
  attachments.forEach((attachment) => {
    attachment.status = 'local'
    attachment.documentId = undefined
    attachment.progress = 0
    attachment.error = undefined
  })
  return { ok: false, error: failed.reason }
}

import {
  createProjectComment,
  deleteProjectComment,
  listProjectComments,
  updateProjectComment,
  type UnifiedComment,
  type UnifiedCommentTarget,
} from '@/lib/api-client/comments'
import type {
  CreateDocumentCommentRequest,
  DocumentReviewComment,
  DocumentReviewMutationResult,
  DocumentReviewTarget,
  DocumentReviewThread,
} from './types'

const DOCUMENT_THREAD_ID = 'document-review'

function toUnifiedTarget(target: DocumentReviewTarget): UnifiedCommentTarget {
  if (target.kind === 'lore_item') {
    return { kind: 'lore', lore_id: target.id, field: target.field }
  }
  return { kind: 'file', path: target.id }
}

function fromUnifiedComment(item: UnifiedComment): DocumentReviewComment | null {
  let target: DocumentReviewTarget
  if (item.target.kind === 'lore' && item.target.lore_id) {
    target = { kind: 'lore_item', id: item.target.lore_id, field: 'content' }
  } else if (item.target.kind === 'file' && item.target.path) {
    target = { kind: 'workspace_file', id: item.target.path }
  } else {
    return null
  }
  return {
    id: item.id,
    thread_id: DOCUMENT_THREAD_ID,
    target,
    body: item.body,
    anchor: {
      kind: item.anchor.kind === 'text-block' ? 'text-block' : 'text-range',
      encoding: 'utf8-bytes-v1',
      revision: item.anchor.content_sha256 || '',
      start: item.anchor.start ?? 0,
      end: item.anchor.end ?? 0,
      quote: item.anchor.quote || '',
      prefix: item.anchor.prefix,
      suffix: item.anchor.suffix,
      display_quote: item.anchor.display_quote || item.anchor.quote || '',
      editor_from: item.anchor.editor_from,
      editor_to: item.anchor.editor_to,
    },
    created_at: item.created_at,
    updated_at: item.updated_at,
  }
}

function toThread(items: UnifiedComment[]): DocumentReviewThread {
  const comments = items
    .map(fromUnifiedComment)
    .filter((comment): comment is DocumentReviewComment => Boolean(comment))
  return { id: DOCUMENT_THREAD_ID, comments }
}

export async function getDocumentReview(projectId: string): Promise<DocumentReviewThread> {
  const data = await listProjectComments(projectId)
  return toThread(data.comments)
}

export async function createDocumentComment(projectId: string, request: CreateDocumentCommentRequest): Promise<DocumentReviewMutationResult> {
  const data = await createProjectComment(projectId, {
    target: toUnifiedTarget(request.target),
    body: request.body,
    anchor: {
      kind: request.anchor.kind,
      encoding: request.anchor.encoding,
      content_sha256: request.anchor.revision.startsWith('sha256:') ? request.anchor.revision : undefined,
      start: request.anchor.start,
      end: request.anchor.end,
      quote: request.anchor.quote,
      prefix: request.anchor.prefix,
      suffix: request.anchor.suffix,
      display_quote: request.anchor.display_quote,
      editor_from: request.anchor.editor_from,
      editor_to: request.anchor.editor_to,
    },
  })
  const comment = fromUnifiedComment(data.comment)
  if (!comment) throw new Error('Invalid document review comment response')
  return { workspace: data.workspace, reviewThread: toThread(data.comments), comment }
}

export async function updateDocumentComment(projectId: string, id: string, body: string): Promise<DocumentReviewMutationResult> {
  const data = await updateProjectComment(projectId, id, body)
  const comment = fromUnifiedComment(data.comment)
  if (!comment) throw new Error('Invalid document review comment response')
  return { workspace: data.workspace, reviewThread: toThread(data.comments), comment }
}

export async function deleteDocumentComment(projectId: string, id: string): Promise<DocumentReviewMutationResult> {
  const data = await deleteProjectComment(projectId, id)
  const comment = fromUnifiedComment(data.comment)
  if (!comment) throw new Error('Invalid document review comment response')
  return { workspace: data.workspace, reviewThread: toThread(data.comments), comment }
}

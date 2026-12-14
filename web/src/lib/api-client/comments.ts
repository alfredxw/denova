import { requestJSON, sendJSON } from './client'
import { assertProjectScope, projectAPIPath } from './project-scope'

export type UnifiedCommentKind = 'file' | 'lore' | 'diff'
export interface UnifiedCommentTarget { kind: UnifiedCommentKind; path?: string; lore_id?: string; field?: string; snapshot_id?: string; side?: 'before' | 'after' }
export interface UnifiedCommentAnchor {
  kind?: string; encoding?: 'utf8-bytes-v1'; content_sha256?: string
  start_line?: number; end_line?: number; start: number; end: number
  quote?: string; prefix?: string; suffix?: string; display_quote?: string
  editor_from?: number; editor_to?: number
}
export interface UnifiedComment {
  id: string; session_id?: string; target: UnifiedCommentTarget; anchor: UnifiedCommentAnchor
  body: string; created_at: string; updated_at: string; consumed_effect_id?: string; consumed_at?: string
}
export interface ListCommentsOptions { kind?: UnifiedCommentKind; path?: string; loreId?: string; snapshotId?: string; sessionId?: string; includeConsumed?: boolean }
export interface CreateCommentRequest { session_id?: string; target: UnifiedCommentTarget; anchor: UnifiedCommentAnchor; body: string }
interface CommentsEnvelope { project_id: string; workspace?: string; comment?: UnifiedComment; comments?: UnifiedComment[] }

export async function listProjectComments(projectId: string, options: ListCommentsOptions = {}): Promise<{ workspace: string; comments: UnifiedComment[] }> {
  const params = new URLSearchParams()
  if (options.kind) params.set('kind', options.kind)
  if (options.path) params.set('path', options.path)
  if (options.loreId) params.set('lore_id', options.loreId)
  if (options.snapshotId) params.set('snapshot_id', options.snapshotId)
  if (options.sessionId) params.set('session_id', options.sessionId)
  if (options.includeConsumed) params.set('include_consumed', '1')
  const data = await requestJSON<CommentsEnvelope>(`${projectAPIPath(projectId, 'comments')}${params.size ? `?${params}` : ''}`)
  assertProjectScope(projectId, data.project_id, 'Project comments')
  return { workspace: data.workspace || '', comments: Array.isArray(data.comments) ? data.comments : [] }
}

function normalizeMutation(projectId: string, data: CommentsEnvelope) {
  assertProjectScope(projectId, data.project_id, 'Project comment')
  if (!data.comment?.id) throw new Error('Invalid review comment response')
  return { workspace: data.workspace || '', comment: data.comment, comments: Array.isArray(data.comments) ? data.comments : [] }
}

export const createProjectComment = async (projectId: string, request: CreateCommentRequest) =>
  normalizeMutation(projectId, await sendJSON<CommentsEnvelope>(projectAPIPath(projectId, 'comments'), 'POST', request))
export const updateProjectComment = async (projectId: string, id: string, body: string) =>
  normalizeMutation(projectId, await sendJSON<CommentsEnvelope>(projectAPIPath(projectId, `comments/${encodeURIComponent(id)}`), 'PATCH', { body }))
export const deleteProjectComment = async (projectId: string, id: string) =>
  normalizeMutation(projectId, await sendJSON<CommentsEnvelope>(projectAPIPath(projectId, `comments/${encodeURIComponent(id)}`), 'DELETE'))

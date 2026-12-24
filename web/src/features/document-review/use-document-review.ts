import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { isProjectChangeForProject, type WorkspaceChangeEvent } from '@/features/changes/types'
import { withErrorLogID } from '@/lib/api-client'
import { createProjectComment, deleteProjectComment, listProjectComments, updateProjectComment, type UnifiedComment } from '@/lib/api-client/comments'
import { toast } from '@/lib/toast'
import type { CreateDocumentCommentRequest, DocumentReviewComment, DocumentReviewTarget, DocumentReviewThread } from './types'

const THREAD_ID = 'document-review', UPDATED_EVENT = 'nova:document-review-updated'
const EMPTY_THREAD: DocumentReviewThread = { id: '', comments: [] }, projectHiddenIDs = new Map<string, ReadonlySet<string>>()
let sourceSeq = 0
interface UpdatedDetail { projectId: string; source: number; action: 'refresh' | 'submit' | 'restore'; commentIDs?: string[] }

function fromUnifiedComment(item: UnifiedComment): DocumentReviewComment | null {
  const target: DocumentReviewTarget | null = item.target.kind === 'lore' && item.target.lore_id ? { kind: 'lore_item', id: item.target.lore_id, field: 'content' } : item.target.kind === 'file' && item.target.path ? { kind: 'workspace_file', id: item.target.path } : null
  if (!target) return null
  const a = item.anchor
  return {
    id: item.id, thread_id: THREAD_ID, target, body: item.body, created_at: item.created_at, updated_at: item.updated_at,
    anchor: { kind: a.kind === 'text-block' ? 'text-block' : 'text-range', encoding: 'utf8-bytes-v1', revision: a.content_sha256 || '', start: a.start ?? 0, end: a.end ?? 0, quote: a.quote || '', prefix: a.prefix, suffix: a.suffix, display_quote: a.display_quote || a.quote || '', editor_from: a.editor_from, editor_to: a.editor_to },
  }
}
const toThread = (items: UnifiedComment[]): DocumentReviewThread => ({ id: THREAD_ID, comments: items.flatMap(i => { const c = fromUnifiedComment(i); return c ? [c] : [] }) })
const notify = (projectId: string, source: number, action: UpdatedDetail['action'], commentIDs?: string[]) => { if (projectId) window.dispatchEvent(new CustomEvent<UpdatedDetail>(UPDATED_EVENT, { detail: { projectId, source, action, commentIDs } })) }

/** Owns author-created text-resource comments and their one-shot Agent queue. */
export function useDocumentReview({ projectId, agentVisible, onShowAgent }: { projectId: string; agentVisible: boolean; onShowAgent: () => void }) {
  const { t } = useTranslation(), [thread, setThread] = useState<DocumentReviewThread>(EMPTY_THREAD), [hiddenIDs, setHiddenIDs] = useState<ReadonlySet<string>>(() => new Set())
  const epochRef = useRef(0), [source] = useState(() => ++sourceSeq)

  const patchHidden = useCallback((fn: (cur: ReadonlySet<string>) => ReadonlySet<string>) => { setHiddenIDs(cur => { const next = fn(cur); if (projectId) projectHiddenIDs.set(projectId, next); return next }) }, [projectId])
  const updateHidden = useCallback((mode: 'hide' | 'show', ids: string[]) => {
    if (mode === 'hide') patchHidden(cur => new Set([...cur, ...ids]))
    else { const set = new Set(ids); patchHidden(cur => new Set([...cur].filter(id => !set.has(id)))) }
  }, [patchHidden])

  const refresh = useCallback(async () => {
    const epoch = ++epochRef.current
    if (!projectId) { setThread(EMPTY_THREAD); return EMPTY_THREAD }
    try {
      const next = toThread((await listProjectComments(projectId)).comments)
      if (epochRef.current === epoch) { setThread(next); patchHidden(cur => new Set([...cur].filter(id => next.comments.some(c => c.id === id)))) }
      return next
    } catch (error) {
      console.error('[features/document-review/use-document-review.ts] failed to load document review comments', { projectId, error })
      if (epochRef.current === epoch) setThread(EMPTY_THREAD)
      return EMPTY_THREAD
    }
  }, [projectId, patchHidden])

  useEffect(() => { setThread(EMPTY_THREAD); setHiddenIDs(new Set(projectHiddenIDs.get(projectId) ?? [])); void refresh(); return () => { epochRef.current += 1 } }, [projectId, refresh])
  useEffect(() => {
    const onUpdated = (e: Event) => {
      const d = (e as CustomEvent<UpdatedDetail>).detail
      if (!d || d.projectId !== projectId || d.source === source) return
      if (d.action === 'submit' || d.action === 'restore') updateHidden(d.action === 'submit' ? 'hide' : 'show', d.commentIDs ?? [])
      else void refresh()
    }
    const onWorkspace = (e: Event) => { const d = (e as CustomEvent<WorkspaceChangeEvent>).detail; if (d?.action === 'review_feedback_consumed' && isProjectChangeForProject(d, projectId)) void refresh() }
    window.addEventListener(UPDATED_EVENT, onUpdated); window.addEventListener('nova:workspace-change', onWorkspace)
    return () => { window.removeEventListener(UPDATED_EVENT, onUpdated); window.removeEventListener('nova:workspace-change', onWorkspace) }
  }, [projectId, refresh, source, updateHidden])

  const commit = useCallback((data: { comment: UnifiedComment; comments: UnifiedComment[] }, unhideId?: string) => {
    const comment = fromUnifiedComment(data.comment); if (!comment) throw new Error('Invalid document review comment response')
    setThread(toThread(data.comments)); if (unhideId) updateHidden('show', [unhideId]); notify(projectId, source, 'refresh'); return comment
  }, [projectId, source, updateHidden])

  const addComment = useCallback(async ({ target, body, anchor: { revision, ...rest } }: CreateDocumentCommentRequest) => {
    const data = await createProjectComment(projectId, { target: target.kind === 'lore_item' ? { kind: 'lore', lore_id: target.id, field: target.field } : { kind: 'file', path: target.id }, body, anchor: { ...rest, content_sha256: revision.startsWith('sha256:') ? revision : undefined } })
    const comment = commit(data, data.comment.id); if (!agentVisible) onShowAgent(); return comment
  }, [agentVisible, commit, onShowAgent, projectId])

  const editComment = useCallback(async (c: DocumentReviewComment, body: string) => commit(await updateProjectComment(projectId, c.id, body)), [commit, projectId])
  const removeComment = useCallback(async (c: DocumentReviewComment) => commit(await deleteProjectComment(projectId, c.id), c.id), [commit, projectId])
  const removeFeedback = useCallback((commentID: string) => {
    const comment = thread.comments.find(c => c.id === commentID); if (!comment) return
    void removeComment(comment).catch(error => { console.error('[features/document-review/use-document-review.ts] failed to delete document review comment', { projectId, commentID, error }); toast.error(withErrorLogID(t('editor.review.deleteFailed'), error)) })
  }, [projectId, removeComment, t, thread.comments])

  const visibleComments = useMemo(() => thread.comments.filter(c => !hiddenIDs.has(c.id)), [hiddenIDs, thread.comments])
  const feedback = useMemo<ReviewFeedbackSelection | null>(() => (thread.id && visibleComments.length ? { source: 'document', reviewThreadId: thread.id, comments: visibleComments } : null), [thread.id, visibleComments])
  const toggleFeedback = useCallback((mode: 'hide' | 'show', s: ReviewFeedbackSelection) => { if (s.source !== 'document') return; const ids = s.comments.map(c => c.id); updateHidden(mode, ids); notify(projectId, source, mode === 'hide' ? 'submit' : 'restore', ids) }, [projectId, source, updateHidden])
  const submitFeedback = useCallback((s: ReviewFeedbackSelection) => toggleFeedback('hide', s), [toggleFeedback])
  const restoreFeedback = useCallback((s: ReviewFeedbackSelection) => toggleFeedback('show', s), [toggleFeedback])

  return { thread, visibleComments, feedback, refresh, addComment, editComment, removeComment, removeFeedback, submitFeedback, restoreFeedback }
}

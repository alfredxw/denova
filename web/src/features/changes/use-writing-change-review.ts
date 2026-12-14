import { useCallback, useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { deleteProjectChangeComment, logWorkspaceChangeError } from './api'
import type { ReviewFeedbackSelection } from './agent/ReviewFeedbackTray'
import type { WorkspaceChangeComment } from './types'
import { invalidateProjectChangeQueries } from './use-change-review'

export interface ChangeReviewScopeRequest { id: number; threadID: string; groupID: string }

/** Coordinates the snapshot diff Review surface with durable unified comments. */
export function useWritingChangeReview({
  projectId = '', workspace, contextKey, hostActive, selectedFile, agentVisible, onBeforeOpen, onShowAgent,
}: {
  projectId?: string
  workspace: string
  contextKey: string
  hostActive: boolean
  selectedFile: string | null
  agentVisible: boolean
  onBeforeOpen: () => boolean | Promise<boolean>
  onShowAgent: () => void
}) {
  const queryClient = useQueryClient()
  const [activeReviewRequest, setActiveReviewRequest] = useState<ChangeReviewScopeRequest | null>(null)
  const [reviewFeedback, setReviewFeedback] = useState<ReviewFeedbackSelection | null>(null)
  const [submittedReviewCommentIDs, setSubmittedReviewCommentIDs] = useState<ReadonlySet<string>>(() => new Set())
  const selectedFileRef = useRef(selectedFile)
  const reviewRequestIDRef = useRef(0)

  useEffect(() => {
    if (selectedFileRef.current !== selectedFile) setActiveReviewRequest(null)
    selectedFileRef.current = selectedFile
  }, [selectedFile])

  useEffect(() => { setActiveReviewRequest(null); setReviewFeedback(null); setSubmittedReviewCommentIDs(new Set()) }, [contextKey, workspace])
  useEffect(() => { if (!hostActive) setActiveReviewRequest(null) }, [hostActive])

  const openChangeReview = useCallback(async (threadID: string, groupID = '') => {
    if (!threadID || !(await onBeforeOpen())) return false
    setActiveReviewRequest({ id: ++reviewRequestIDRef.current, threadID, groupID })
    return true
  }, [onBeforeOpen])

  const closeChangeReview = useCallback(() => setActiveReviewRequest(null), [])

  const selectReviewFeedback = useCallback((reviewThreadId: string, comments: WorkspaceChangeComment[]) => {
    const pending = comments.filter((c) => !c.deleted && !submittedReviewCommentIDs.has(c.id))
    setReviewFeedback(pending.length ? { source: 'workspace_change', reviewThreadId, comments: pending } : null)
    if (pending.length && !agentVisible) onShowAgent()
  }, [agentVisible, onShowAgent, submittedReviewCommentIDs])

  const removeReviewFeedback = useCallback((commentID: string) => {
    setReviewFeedback((cur) => {
      const comments = cur?.comments.filter((c) => c.id !== commentID) ?? []
      return cur && comments.length ? { ...cur, comments } : null
    })
    if (!projectId) return
    void deleteProjectChangeComment(projectId, commentID)
      .then(() => invalidateProjectChangeQueries(queryClient, projectId))
      .catch((error) => logWorkspaceChangeError('Failed to delete diff review comment', error))
  }, [projectId, queryClient])

  const submitReviewFeedback = useCallback((feedback: ReviewFeedbackSelection) => {
    setSubmittedReviewCommentIDs((cur) => new Set([...cur, ...feedback.comments.map((c) => c.id)]))
    setReviewFeedback((cur) => (cur?.reviewThreadId === feedback.reviewThreadId ? null : cur))
  }, [])

  const restoreReviewFeedback = useCallback((feedback: ReviewFeedbackSelection) => {
    const restored = new Set(feedback.comments.map((c) => c.id))
    setSubmittedReviewCommentIDs((cur) => new Set([...cur].filter((id) => !restored.has(id))))
    setReviewFeedback((cur) => (cur?.reviewThreadId === feedback.reviewThreadId ? cur : feedback))
  }, [])

  return {
    activeReviewRequest, activeReviewThreadID: activeReviewRequest?.threadID || '', reviewFeedback, submittedReviewCommentIDs,
    openChangeReview, closeChangeReview, selectReviewFeedback, removeReviewFeedback, submitReviewFeedback, restoreReviewFeedback,
  }
}

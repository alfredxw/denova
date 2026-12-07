import { useCallback, useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { deleteProjectChangeComment } from './api'
import type { ReviewFeedbackSelection } from './agent/ReviewFeedbackTray'
import { logWorkspaceChangeError } from './errors'
import type { WorkspaceChangeComment } from './types'
import { invalidateProjectChangeQueries } from './use-change-review'

export interface ChangeReviewScopeRequest {
  id: number
  threadID: string
  groupID: string
}

interface WritingChangeReviewOptions {
  projectId?: string
  workspace: string
  contextKey: string
  hostActive: boolean
  selectedFile: string | null
  agentVisible: boolean
  onBeforeOpen: () => boolean | Promise<boolean>
  onShowAgent: () => void
}

/** Coordinates the snapshot diff Review surface with durable unified comments. */
export function useWritingChangeReview({
  projectId = '',
  workspace,
  contextKey,
  hostActive,
  selectedFile,
  agentVisible,
  onBeforeOpen,
  onShowAgent,
}: WritingChangeReviewOptions) {
  const queryClient = useQueryClient()
  const [activeReviewRequest, setActiveReviewRequest] = useState<ChangeReviewScopeRequest | null>(null)
  const [reviewFeedback, setReviewFeedback] = useState<ReviewFeedbackSelection | null>(null)
  const [submittedReviewCommentIDs, setSubmittedReviewCommentIDs] = useState<ReadonlySet<string>>(() => new Set())
  const selectedFileRef = useRef(selectedFile)
  const reviewRequestIDRef = useRef(0)
  const activeReviewThreadID = activeReviewRequest?.threadID || ''

  useEffect(() => {
    if (selectedFileRef.current !== selectedFile) setActiveReviewRequest(null)
    selectedFileRef.current = selectedFile
  }, [selectedFile])

  useEffect(() => {
    setActiveReviewRequest(null)
    setReviewFeedback(null)
    setSubmittedReviewCommentIDs(new Set())
  }, [contextKey, workspace])

  useEffect(() => {
    if (!hostActive) setActiveReviewRequest(null)
  }, [hostActive])

  const openChangeReview = useCallback(async (reviewThreadID: string, groupID = '') => {
    if (!reviewThreadID || !(await onBeforeOpen())) return false
    reviewRequestIDRef.current += 1
    setActiveReviewRequest({ id: reviewRequestIDRef.current, threadID: reviewThreadID, groupID })
    return true
  }, [onBeforeOpen])

  const closeChangeReview = useCallback(() => setActiveReviewRequest(null), [])

  const selectReviewFeedback = useCallback((reviewThreadID: string, comments: WorkspaceChangeComment[]) => {
    const pending = comments.filter((comment) => !comment.deleted && !submittedReviewCommentIDs.has(comment.id))
    setReviewFeedback(pending.length ? { source: 'workspace_change', reviewThreadId: reviewThreadID, comments: pending } : null)
    if (pending.length && !agentVisible) onShowAgent()
  }, [agentVisible, onShowAgent, submittedReviewCommentIDs])

  // Matches useDocumentReview: clicking × permanently deletes the comment so it
  // does not reappear after reload.
  const removeReviewFeedback = useCallback((commentID: string) => {
    setReviewFeedback((current) => {
      if (!current) return null
      const comments = current.comments.filter((comment) => comment.id !== commentID)
      return comments.length ? { ...current, comments } : null
    })
    if (!projectId) return
    void deleteProjectChangeComment(projectId, commentID)
      .then(() => invalidateProjectChangeQueries(queryClient, projectId))
      .catch((error) => {
        logWorkspaceChangeError('Failed to delete diff review comment', error)
      })
  }, [projectId, queryClient])

  const submitReviewFeedback = useCallback((feedback: ReviewFeedbackSelection) => {
    setSubmittedReviewCommentIDs((current) => new Set([...current, ...feedback.comments.map((comment) => comment.id)]))
    setReviewFeedback((current) => (current?.reviewThreadId === feedback.reviewThreadId ? null : current))
  }, [])

  const restoreReviewFeedback = useCallback((feedback: ReviewFeedbackSelection) => {
    const restoredIDs = new Set(feedback.comments.map((comment) => comment.id))
    setSubmittedReviewCommentIDs((current) => new Set([...current].filter((id) => !restoredIDs.has(id))))
    setReviewFeedback((current) => (current?.reviewThreadId === feedback.reviewThreadId ? current : feedback))
  }, [])

  return {
    activeReviewRequest,
    activeReviewThreadID,
    reviewFeedback,
    submittedReviewCommentIDs,
    openChangeReview,
    closeChangeReview,
    selectReviewFeedback,
    removeReviewFeedback,
    submitReviewFeedback,
    restoreReviewFeedback,
  }
}

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, Check, ExternalLink, FileDiff, Loader2, Undo2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { Button } from '@/components/ui/button'
import { CodeDiffSurface } from '@/features/diff/CodeDiffSurface'
import type { DiffLayout } from '@/features/diff/types'
import { useMultiFileDiffNavigation } from '@/features/diff/use-multi-file-diff-navigation'
import { versionQueryKeys } from '@/lib/api-client/versions'
import { lineDiffStats } from '../diff-stats'
import { logWorkspaceChangeError, workspaceChangeErrorMessage } from '../errors'
import {
  createProjectChangeComment,
  deleteProjectChangeComment,
  dismissProjectChangeGroup,
  undoProjectChangeGroup,
  updateProjectChangeComment,
} from '../api'
import type {
  CreateWorkspaceChangeCommentRequest,
  ReviewThread,
  WorkspaceChangeComment,
} from '../types'
import { invalidateProjectChangeQueries, useProjectChangeReviewThread } from '../use-change-review'
import type { ChangeReviewScopeRequest } from '../use-writing-change-review'
import { reviewFileNavigationItems } from './ReviewFileNavigator'
import { ReviewToolbar } from './ReviewToolbar'
import { Utf8OffsetIndex } from './utf8-offset-index'
import { useReviewDiffAnnotations } from './use-review-diff-annotations'

const REVIEW_LAYOUT_STORAGE_KEY = 'nova:change-review-layout'

interface ChangeReviewWorkspaceProps {
  projectId: string
  threadID: string
  scopeRequest?: ChangeReviewScopeRequest | null
  disabled?: boolean
  selectedPath?: string | null
  agentVisible?: boolean
  onToggleAgent?: () => void
  onClose?: () => void
  onOpenFile?: (path: string) => void | Promise<void>
  onWorkspaceChanged?: (paths: string[]) => void | Promise<void>
  onFeedbackCommentsChange?: (threadID: string, comments: WorkspaceChangeComment[]) => void
  hiddenCommentIDs?: ReadonlySet<string>
}

type CommentVariables =
  | { action: 'create'; projectId: string; request: CreateWorkspaceChangeCommentRequest }
  | { action: 'update'; projectId: string; comment: WorkspaceChangeComment; body: string }
  | { action: 'delete'; projectId: string; comment: WorkspaceChangeComment }

/** Full-width snapshot diff review surface backed by unified /snapshots and /comments APIs. */
export function ChangeReviewWorkspace({
  projectId,
  threadID,
  disabled = false,
  selectedPath,
  agentVisible = false,
  onToggleAgent,
  onClose,
  onOpenFile,
  onWorkspaceChanged,
  onFeedbackCommentsChange,
  hiddenCommentIDs,
}: ChangeReviewWorkspaceProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const threadQuery = useProjectChangeReviewThread(projectId, threadID)
  const [layout, setLayout] = useState<DiffLayout>(readReviewLayout)
  const [error, setError] = useState('')
  const thread = threadQuery.data
  const selectedGroup = thread?.groups[0] ?? null
  const reviewFiles = useMemo(() => thread?.files ?? [], [thread?.files])
  const reviewPaths = useMemo(() => reviewFiles.map((file) => file.path), [reviewFiles])
  const navigatorFiles = useMemo(() => reviewFileNavigationItems(reviewFiles), [reviewFiles])
  const navigation = useMultiFileDiffNavigation({
    identity: `${projectId}:${threadID}`,
    paths: reviewPaths,
    preferredPath: selectedPath,
  })
  const reviewTotals = useMemo(
    () => reviewFiles.reduce((totals, file) => {
      const stats = file.additions === undefined || file.deletions === undefined
        ? lineDiffStats(file.before_content, file.after_content)
        : { additions: file.additions, deletions: file.deletions }
      totals.additions += stats.additions
      totals.deletions += stats.deletions
      return totals
    }, { additions: 0, deletions: 0 }),
    [reviewFiles],
  )
  const reviewComments = useMemo(
    () => (thread?.comments ?? []).filter((comment) => !hiddenCommentIDs?.has(comment.id)),
    [hiddenCommentIDs, thread?.comments],
  )
  const feedbackComments = useMemo(
    () => (thread ? deriveFeedbackComments(thread) : []),
    [thread],
  )
  const activeProjectRef = useRef(projectId)
  const feedbackCallbackRef = useRef(onFeedbackCommentsChange)
  activeProjectRef.current = projectId
  feedbackCallbackRef.current = onFeedbackCommentsChange

  useEffect(() => {
    try {
      window.localStorage.setItem(REVIEW_LAYOUT_STORAGE_KEY, layout)
    } catch {
      // Browser privacy settings may disable storage.
    }
  }, [layout])

  useEffect(() => {
    setError('')
  }, [projectId, threadID])

  useEffect(() => {
    if (!thread) return
    feedbackCallbackRef.current?.(thread.id, feedbackComments)
  }, [feedbackComments, thread])

  useEffect(() => {
    if (threadQuery.isError) logWorkspaceChangeError('Failed to load snapshot review diff', threadQuery.error)
  }, [threadQuery.error, threadQuery.isError])

  const showError = useCallback((reason: unknown, expectedProjectId: string) => {
    const message = workspaceChangeErrorMessage(t, reason)
    logWorkspaceChangeError('Snapshot review request failed', reason)
    if (activeProjectRef.current !== expectedProjectId) return
    setError(message)
    toast.error(t('changes.operationFailed'), { description: message })
  }, [t])

  const dismissMutation = useMutation({
    mutationFn: (targetProjectId: string) => dismissProjectChangeGroup(targetProjectId, selectedGroup?.id || threadID),
    onSuccess: async (_result, targetProjectId) => {
      await invalidateProjectChangeQueries(queryClient, targetProjectId)
      if (activeProjectRef.current === targetProjectId) {
        setError('')
        toast.success(t('changes.accepted'))
      }
    },
    onError: (reason, targetProjectId) => showError(reason, targetProjectId),
  })

  const undoMutation = useMutation({
    mutationFn: (vars: { projectId: string; paths?: string[] }) => undoProjectChangeGroup(
      vars.projectId,
      selectedGroup?.id || threadID,
      vars.paths,
    ),
    onSuccess: async (result, vars) => {
      await Promise.all([
        invalidateProjectChangeQueries(queryClient, vars.projectId),
        queryClient.invalidateQueries({ queryKey: versionQueryKeys.all }),
      ])
      if (activeProjectRef.current !== vars.projectId) return
      setError('')
      toast.success(t('changes.undoSuccess'))
      const paths = Array.from(new Set(result.affected_paths ?? vars.paths ?? []))
      if (paths.length) await onWorkspaceChanged?.(paths)
    },
    onError: (reason, vars) => showError(reason, vars.projectId),
  })

  const commentMutation = useMutation({
    mutationFn: (variables: CommentVariables) => {
      switch (variables.action) {
        case 'create':
          return createProjectChangeComment(variables.projectId, variables.request)
        case 'update':
          return updateProjectChangeComment(variables.projectId, variables.comment.id, variables.body)
        case 'delete':
          return deleteProjectChangeComment(variables.projectId, variables.comment.id)
      }
    },
    onSuccess: async (_result, variables) => {
      await invalidateProjectChangeQueries(queryClient, variables.projectId)
      if (activeProjectRef.current === variables.projectId) setError('')
    },
    onError: (reason, variables) => showError(reason, variables.projectId),
  })

  const busy = disabled || dismissMutation.isPending || undoMutation.isPending || commentMutation.isPending
  const reviewAnnotations = useReviewDiffAnnotations({
    identity: `${projectId}:${threadID}`,
    files: reviewFiles,
    comments: reviewComments,
    busy,
    onCreate: (request) => commentMutation.mutateAsync({ action: 'create', projectId, request }).then(() => undefined),
    onUpdate: (comment, body) => commentMutation.mutateAsync({ action: 'update', projectId, comment, body }).then(() => undefined),
    onDelete: (comment) => commentMutation.mutateAsync({ action: 'delete', projectId, comment }).then(() => undefined),
  })
  const reviewLocked = busy || reviewAnnotations.hasDraft

  if (threadQuery.isLoading) {
    return <ReviewSurfaceState onClose={onClose} icon={<Loader2 className="h-5 w-5 animate-spin" />} label={t('changes.loading')} />
  }
  if (threadQuery.isError) {
    return (
      <ReviewSurfaceState
        onClose={onClose}
        icon={<AlertTriangle className="h-5 w-5 text-[var(--nova-danger)]" />}
        label={workspaceChangeErrorMessage(t, threadQuery.error, 'changes.loadFailed')}
        action={<Button type="button" size="sm" variant="outline" onClick={() => void threadQuery.refetch()}>{t('changes.retry')}</Button>}
      />
    )
  }
  if (!thread) return <ReviewSurfaceState onClose={onClose} icon={<FileDiff className="h-5 w-5" />} label={t('changes.noHistoryTitle')} />

  return (
    <section data-change-review-workspace={thread.id} className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-xs text-[var(--nova-text-muted)]" aria-label={t('changes.title')}>
      <ReviewToolbar
        selectedGroup={selectedGroup}
        fileCount={reviewFiles.length}
        additions={reviewTotals.additions}
        deletions={reviewTotals.deletions}
        layout={layout}
        busy={reviewLocked}
        refreshing={threadQuery.isFetching}
        allDiffsCollapsed={navigation.allDiffsCollapsed}
        navigatorVisible={navigation.navigatorVisible}
        agentVisible={agentVisible}
        onLayoutChange={setLayout}
        onUndo={() => undoMutation.mutate({ projectId })}
        onDismiss={() => dismissMutation.mutate(projectId)}
        onRefresh={() => { void threadQuery.refetch() }}
        onToggleAllDiffs={navigation.toggleAllDiffs}
        onToggleNavigator={() => navigation.setNavigatorVisible((visible) => !visible)}
        onToggleAgent={onToggleAgent}
        onClose={onClose}
      />

      {error && <div role="alert" className="shrink-0 border-b border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[11px] text-[var(--nova-danger)]">{error}</div>}

      <CodeDiffSurface
        files={reviewFiles}
        navigatorFiles={navigatorFiles}
        navigation={navigation}
        layout={layout}
        ariaLabel={t('changes.viewDiff')}
        annotationsByPath={reviewAnnotations.annotationsByPath}
        annotationRevisionByPath={reviewAnnotations.annotationRevisionByPath}
        renderAnnotation={reviewAnnotations.renderAnnotation}
        onLineSelectionEnd={reviewAnnotations.onLineSelectionEnd}
        renderHeaderMeta={(file) => (
          reviewAnnotations.draftPaths.has(file.path)
            ? <span className="mr-2 hidden text-[10px] text-[var(--nova-accent-blue)] sm:inline">{t('changes.commentDraft')}</span>
            : null
        )}
        renderHeaderAction={(file) => (
          <div className="flex items-center gap-0.5">
            {selectedGroup?.can_undo ? (
              <Button
                type="button"
                size="icon-xs"
                variant="ghost"
                disabled={reviewLocked}
                onClick={() => undoMutation.mutate({ projectId, paths: [file.path] })}
                aria-label={t('changes.undoFile')}
              >
                <Undo2 />
              </Button>
            ) : null}
            {onOpenFile && file.after_exists !== false ? (
              <Button type="button" size="icon-xs" variant="ghost" disabled={reviewLocked} onClick={() => void onOpenFile(file.path)} aria-label={t('changes.openFile')}>
                <ExternalLink />
              </Button>
            ) : null}
          </div>
        )}
        empty={<ReviewState icon={<Check className="h-5 w-5 text-[var(--nova-success)]" />} label={t('changes.noPendingTitle')} />}
      />
    </section>
  )
}

/** Derives UI-only path/line metadata while reusing one Utf8OffsetIndex per file side. */
export function deriveFeedbackComments(thread: ReviewThread): WorkspaceChangeComment[] {
  const indexCache = new Map<string, Utf8OffsetIndex>()
  const getIndex = (key: string, text: string) => {
    let idx = indexCache.get(key)
    if (!idx) {
      idx = new Utf8OffsetIndex(text)
      indexCache.set(key, idx)
    }
    return idx
  }
  return thread.comments
    .filter((comment) => !comment.deleted)
    .map((comment) => {
      const targetPath = comment.review_path || comment.change_set_id
      const file = targetPath
        ? thread.files.find((candidate) => candidate.path === targetPath)
        : thread.files.find((candidate) => Boolean(comment.anchor?.revision)
            && (comment.anchor?.revision === candidate.base_revision || comment.anchor?.revision === candidate.revision))
      if (!file) return comment
      const anchor = comment.anchor
      if (!anchor) return { ...comment, review_path: file.path }
      if (comment.review_line !== undefined && comment.review_line > 0) {
        return { ...comment, review_path: file.path }
      }
      const side = anchor.side ?? (anchor.revision === file.base_revision ? 'before' : 'after')
      const text = side === 'before' ? file.before_content : file.after_content
      const revision = side === 'before' ? file.base_revision : file.revision
      const index = getIndex(`${file.path}:${side}`, text)
      const anchoredStart = anchor.start ?? 0
      const anchoredEnd = anchor.end ?? anchoredStart
      let start: number | undefined
      if ((!anchor.encoding || anchor.encoding === 'utf8-bytes-v1')
        && (!anchor.revision || anchor.revision === revision)
        && (!anchor.quote || index.sliceBytes(anchoredStart, anchoredEnd) === anchor.quote)) {
        start = anchoredStart
      } else if (anchor.quote) {
        const first = text.indexOf(anchor.quote)
        if (first >= 0 && text.lastIndexOf(anchor.quote) === first) {
          start = index.byteOffsetAtUtf16Offset(first)
        }
      }
      if (start === undefined) {
        return { ...comment, review_path: file.path, review_line: undefined }
      }
      return {
        ...comment,
        review_path: file.path,
        review_line: index.positionAtByteOffset(start).lineNumber,
      }
    })
}

function readReviewLayout(): DiffLayout {
  try {
    const stored = window.localStorage.getItem(REVIEW_LAYOUT_STORAGE_KEY)
    return stored === 'split' || stored === 'unified' ? stored : 'unified'
  } catch {
    return 'unified'
  }
}

function ReviewState({ icon, label, action }: { icon: React.ReactNode; label: string; action?: React.ReactNode }) {
  return (
    <div className="flex h-full min-h-40 flex-1 flex-col items-center justify-center gap-3 bg-[var(--nova-bg)] px-6 text-center text-xs text-[var(--nova-text-faint)]">
      {icon}
      <p className="max-w-md">{label}</p>
      {action}
    </div>
  )
}

function ReviewSurfaceState({ onClose, ...state }: { onClose?: () => void; icon: React.ReactNode; label: string; action?: React.ReactNode }) {
  const { t } = useTranslation()
  return (
    <section className="relative flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-xs text-[var(--nova-text-muted)]">
      {onClose ? (
        <Button type="button" size="icon-xs" variant="ghost" onClick={onClose} className="absolute right-2 top-2 z-10" aria-label={t('common.close')}><X /></Button>
      ) : null}
      <ReviewState {...state} />
    </section>
  )
}

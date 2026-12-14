import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle, Bot, Check, ChevronsDownUp, ChevronsUpDown, Columns2, ExternalLink, FileDiff,
  Loader2, PanelRightClose, PanelRightOpen, RefreshCw, Rows3, Undo2, X,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { Button } from '@/components/ui/button'
import { CodeDiffSurface } from '@/features/diff/CodeDiffSurface'
import { diffFileKind, type DiffLayout } from '@/features/diff/types'
import { useMultiFileDiffNavigation } from '@/features/diff/use-multi-file-diff-navigation'
import { versionQueryKeys } from '@/lib/api-client/versions'
import { lineDiffStats } from '../diff-stats'
import {
  createProjectChangeComment, deleteProjectChangeComment, dismissProjectChangeGroup,
  logWorkspaceChangeError, undoProjectChangeGroup, updateProjectChangeComment, workspaceChangeErrorMessage,
} from '../api'
import type { CreateWorkspaceChangeCommentRequest, ReviewThread, WorkspaceChangeComment } from '../types'
import { invalidateProjectChangeQueries, useProjectChangeReviewThread } from '../use-change-review'
import type { ChangeReviewScopeRequest } from '../use-writing-change-review'
import { Utf8OffsetIndex } from './utf8-offset-index'
import { resolveCommentAnchor, useReviewDiffAnnotations } from './use-review-diff-annotations'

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

type CommentVars =
  | { action: 'create'; projectId: string; request: CreateWorkspaceChangeCommentRequest }
  | { action: 'update'; projectId: string; comment: WorkspaceChangeComment; body: string }
  | { action: 'delete'; projectId: string; comment: WorkspaceChangeComment }

function readReviewLayout(): DiffLayout {
  try { const v = window.localStorage.getItem(REVIEW_LAYOUT_STORAGE_KEY); return v === 'split' || v === 'unified' ? v : 'unified' }
  catch { return 'unified' }
}

/** Full-width snapshot diff review surface backed by unified /snapshots and /comments APIs. */
export function ChangeReviewWorkspace({
  projectId, threadID, disabled = false, selectedPath, agentVisible = false,
  onToggleAgent, onClose, onOpenFile, onWorkspaceChanged, onFeedbackCommentsChange, hiddenCommentIDs,
}: ChangeReviewWorkspaceProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const threadQuery = useProjectChangeReviewThread(projectId, threadID)
  const [layout, setLayout] = useState<DiffLayout>(readReviewLayout)
  const [error, setError] = useState('')
  const thread = threadQuery.data
  const selectedGroup = thread?.groups[0] ?? null
  const reviewFiles = useMemo(() => thread?.files ?? [], [thread?.files])
  const navigatorFiles = useMemo(() => reviewFiles.map((file) => ({
    path: file.path, kind: diffFileKind(file),
    conflicted: file.continuity !== 'continuous' || file.apply_state === 'conflicted',
    accepted: file.review_status === 'accepted',
  })), [reviewFiles])
  const navigation = useMultiFileDiffNavigation({ identity: `${projectId}:${threadID}`, paths: useMemo(() => reviewFiles.map((f) => f.path), [reviewFiles]), preferredPath: selectedPath })
  const reviewTotals = useMemo(() => reviewFiles.reduce((acc, f) => {
    const stats = f.additions === undefined || f.deletions === undefined ? lineDiffStats(f.before_content, f.after_content) : { additions: f.additions, deletions: f.deletions }
    return { additions: acc.additions + stats.additions, deletions: acc.deletions + stats.deletions }
  }, { additions: 0, deletions: 0 }), [reviewFiles])
  const reviewComments = useMemo(() => (thread?.comments ?? []).filter((c) => !hiddenCommentIDs?.has(c.id)), [hiddenCommentIDs, thread?.comments])
  const feedbackComments = useMemo(() => (thread ? deriveFeedbackComments(thread) : []), [thread])
  const activeProjectRef = useRef(projectId)
  const feedbackCallbackRef = useRef(onFeedbackCommentsChange)
  activeProjectRef.current = projectId
  feedbackCallbackRef.current = onFeedbackCommentsChange

  useEffect(() => { try { window.localStorage.setItem(REVIEW_LAYOUT_STORAGE_KEY, layout) } catch { /* ignore */ } }, [layout])
  useEffect(() => { setError('') }, [projectId, threadID])
  useEffect(() => { if (thread) feedbackCallbackRef.current?.(thread.id, feedbackComments) }, [feedbackComments, thread])
  useEffect(() => { if (threadQuery.isError) logWorkspaceChangeError('Failed to load snapshot review diff', threadQuery.error) }, [threadQuery.error, threadQuery.isError])

  const showError = useCallback((reason: unknown, expectedProjectId: string) => {
    const message = workspaceChangeErrorMessage(t, reason)
    logWorkspaceChangeError('Snapshot review request failed', reason)
    if (activeProjectRef.current !== expectedProjectId) return
    setError(message)
    toast.error(t('changes.operationFailed'), { description: message })
  }, [t])

  const dismissMutation = useMutation({
    mutationFn: (targetProjectId: string) => dismissProjectChangeGroup(targetProjectId, selectedGroup?.id || threadID),
    onSuccess: async (_r, targetProjectId) => {
      await invalidateProjectChangeQueries(queryClient, targetProjectId)
      if (activeProjectRef.current === targetProjectId) { setError(''); toast.success(t('changes.accepted')) }
    },
    onError: showError,
  })
  const undoMutation = useMutation({
    mutationFn: (vars: { projectId: string; paths?: string[] }) => undoProjectChangeGroup(vars.projectId, selectedGroup?.id || threadID, vars.paths),
    onSuccess: async (result, vars) => {
      await Promise.all([invalidateProjectChangeQueries(queryClient, vars.projectId), queryClient.invalidateQueries({ queryKey: versionQueryKeys.all })])
      if (activeProjectRef.current !== vars.projectId) return
      setError('')
      toast.success(t('changes.undoSuccess'))
      const paths = [...new Set(result.affected_paths ?? vars.paths ?? [])]
      if (paths.length) await onWorkspaceChanged?.(paths)
    },
    onError: (reason, vars) => showError(reason, vars.projectId),
  })
  const commentMutation = useMutation({
    mutationFn: (v: CommentVars) => v.action === 'create' ? createProjectChangeComment(v.projectId, v.request)
      : v.action === 'update' ? updateProjectChangeComment(v.projectId, v.comment.id, v.body)
      : deleteProjectChangeComment(v.projectId, v.comment.id),
    onSuccess: async (_r, v) => { await invalidateProjectChangeQueries(queryClient, v.projectId); if (activeProjectRef.current === v.projectId) setError('') },
    onError: (reason, v) => showError(reason, v.projectId),
  })

  const busy = disabled || dismissMutation.isPending || undoMutation.isPending || commentMutation.isPending
  const annotations = useReviewDiffAnnotations({
    identity: `${projectId}:${threadID}`, files: reviewFiles, comments: reviewComments, busy,
    onCreate: (request) => commentMutation.mutateAsync({ action: 'create', projectId, request }).then(() => undefined),
    onUpdate: (comment, body) => commentMutation.mutateAsync({ action: 'update', projectId, comment, body }).then(() => undefined),
    onDelete: (comment) => commentMutation.mutateAsync({ action: 'delete', projectId, comment }).then(() => undefined),
  })
  const reviewLocked = busy || annotations.hasDraft

  if (threadQuery.isLoading) return <ReviewSurfaceState onClose={onClose} icon={<Loader2 className="h-5 w-5 animate-spin" />} label={t('changes.loading')} />
  if (threadQuery.isError) return <ReviewSurfaceState onClose={onClose} icon={<AlertTriangle className="h-5 w-5 text-[var(--nova-danger)]" />} label={workspaceChangeErrorMessage(t, threadQuery.error, 'changes.loadFailed')} action={<Button type="button" size="sm" variant="outline" onClick={() => void threadQuery.refetch()}>{t('changes.retry')}</Button>} />
  if (!thread) return <ReviewSurfaceState onClose={onClose} icon={<FileDiff className="h-5 w-5" />} label={t('changes.noHistoryTitle')} />

  const CollapseIcon = navigation.allDiffsCollapsed ? ChevronsUpDown : ChevronsDownUp
  const NavigatorIcon = navigation.navigatorVisible ? PanelRightClose : PanelRightOpen

  return (
    <section data-change-review-workspace={thread.id} className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-xs text-[var(--nova-text-muted)]" aria-label={t('changes.title')}>
      <header className="shrink-0 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs text-[var(--nova-text-muted)]">
        <div className="flex min-h-9 flex-wrap items-center gap-1.5 px-2.5 py-1">
          <div className="flex min-w-0 flex-1 items-center gap-1.5">
            <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)]">
              {t('changes.filesChanged', { count: reviewFiles.length })}
            </span>
            <span className="font-mono text-[10px] tabular-nums text-[var(--nova-success)]">+{reviewTotals.additions}</span>
            <span className="font-mono text-[10px] tabular-nums text-[var(--nova-danger)]">−{reviewTotals.deletions}</span>
          </div>
          <div role="group" aria-label={t('changes.viewDiff')} className="flex h-7 items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-bg)] p-0.5">
            {([['unified', Rows3, 'changes.diff.unified'], ['split', Columns2, 'changes.diff.split']] as const).map(([mode, Icon, key]) => (
              <button key={mode} type="button" data-review-layout={mode} aria-pressed={layout === mode} onClick={() => setLayout(mode)}
                className={`flex h-6 items-center gap-1 rounded-[calc(var(--nova-radius)-2px)] px-2 text-[10px] ${layout === mode ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]'}`}>
                <Icon className="h-3 w-3" />{t(key)}
              </button>
            ))}
          </div>
          <Button type="button" size="icon-xs" variant="ghost" disabled={reviewFiles.length === 0} onClick={navigation.toggleAllDiffs} aria-label={t(navigation.allDiffsCollapsed ? 'changes.expandAllDiffs' : 'changes.collapseAllDiffs')}><CollapseIcon /></Button>
          <Button type="button" size="icon-xs" variant="ghost" onClick={() => navigation.setNavigatorVisible((v) => !v)} aria-pressed={navigation.navigatorVisible} aria-label={t(navigation.navigatorVisible ? 'changes.hideFileNavigator' : 'changes.showFileNavigator')}><NavigatorIcon /></Button>
          <Button type="button" size="icon-xs" variant="ghost" disabled={reviewLocked || threadQuery.isFetching} onClick={() => void threadQuery.refetch()} aria-label={t('changes.refresh')}><RefreshCw className={threadQuery.isFetching ? 'animate-spin' : ''} /></Button>
          {onToggleAgent && <Button type="button" size="icon-xs" variant="ghost" onClick={onToggleAgent} aria-pressed={agentVisible} aria-label={t(agentVisible ? 'router.hideAgent' : 'router.showAgent')} className={agentVisible ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : undefined}><Bot /></Button>}
          {onClose && <Button type="button" size="icon-xs" variant="ghost" onClick={onClose} aria-label={t('common.close')}><X /></Button>}
        </div>
        {selectedGroup && (
          <div className="flex min-h-8 flex-wrap items-center justify-end gap-1 border-t border-[var(--nova-border-soft)] px-2.5 py-0.5">
            <span className="mr-auto text-[10px] text-[var(--nova-text-faint)]">{t('changes.scope.group', { count: selectedGroup.paths?.length ?? reviewFiles.length })}</span>
            <Button type="button" size="xs" variant="outline" disabled={reviewLocked || selectedGroup.can_undo !== true} onClick={() => undoMutation.mutate({ projectId })} className="border-[var(--nova-danger-border)] text-[var(--nova-danger)]"><Undo2 />{t('changes.undo')}</Button>
            {!selectedGroup.dismissed && <Button type="button" size="xs" variant="outline" disabled={reviewLocked} onClick={() => dismissMutation.mutate(projectId)} className="border-[var(--nova-success)]/40 text-[var(--nova-success)]"><Check />{t('changes.acceptAll')}</Button>}
          </div>
        )}
      </header>
      {error && <div role="alert" className="shrink-0 border-b border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[11px] text-[var(--nova-danger)]">{error}</div>}
      <CodeDiffSurface
        files={reviewFiles} navigatorFiles={navigatorFiles} navigation={navigation} layout={layout} ariaLabel={t('changes.viewDiff')}
        annotationsByPath={annotations.annotationsByPath} annotationRevisionByPath={annotations.annotationRevisionByPath}
        renderAnnotation={annotations.renderAnnotation} onLineSelectionEnd={annotations.onLineSelectionEnd}
        renderHeaderMeta={(file) => (annotations.draftPaths.has(file.path) ? <span className="mr-2 hidden text-[10px] text-[var(--nova-accent-blue)] sm:inline">{t('changes.commentDraft')}</span> : null)}
        renderHeaderAction={(file) => (
          <div className="flex items-center gap-0.5">
            {selectedGroup?.can_undo && <Button type="button" size="icon-xs" variant="ghost" disabled={reviewLocked} onClick={() => undoMutation.mutate({ projectId, paths: [file.path] })} aria-label={t('changes.undoFile')}><Undo2 /></Button>}
            {onOpenFile && file.after_exists !== false && <Button type="button" size="icon-xs" variant="ghost" disabled={reviewLocked} onClick={() => void onOpenFile(file.path)} aria-label={t('changes.openFile')}><ExternalLink /></Button>}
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
  return thread.comments.filter((c) => !c.deleted).map((comment) => {
    const targetPath = comment.review_path || comment.change_set_id
    const file = targetPath
      ? thread.files.find((f) => f.path === targetPath)
      : thread.files.find((f) => Boolean(comment.anchor?.revision) && (comment.anchor?.revision === f.base_revision || comment.anchor?.revision === f.revision))
    if (!file) return comment
    if (!comment.anchor || (comment.review_line !== undefined && comment.review_line > 0)) return { ...comment, review_path: file.path }
    const resolved = resolveCommentAnchor(file, comment.anchor, (side, text) => {
      const key = `${file.path}:${side}`
      let idx = indexCache.get(key)
      if (!idx) { idx = new Utf8OffsetIndex(text); indexCache.set(key, idx) }
      return idx
    }, true)
    return { ...comment, review_path: file.path, review_line: resolved ? resolved.index.positionAtByteOffset(resolved.start).lineNumber : undefined }
  })
}

function ReviewState({ icon, label, action }: { icon: ReactNode; label: string; action?: ReactNode }) {
  return <div className="flex h-full min-h-40 flex-1 flex-col items-center justify-center gap-3 bg-[var(--nova-bg)] px-6 text-center text-xs text-[var(--nova-text-faint)]">{icon}<p className="max-w-md">{label}</p>{action}</div>
}

function ReviewSurfaceState({ onClose, ...state }: { onClose?: () => void; icon: ReactNode; label: string; action?: ReactNode }) {
  const { t } = useTranslation()
  return (
    <section className="relative flex h-full min-h-0 flex-col bg-[var(--nova-bg)] text-xs text-[var(--nova-text-muted)]">
      {onClose && <Button type="button" size="icon-xs" variant="ghost" onClick={onClose} className="absolute right-2 top-2 z-10" aria-label={t('common.close')}><X /></Button>}
      <ReviewState {...state} />
    </section>
  )
}

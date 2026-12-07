import { useCallback, useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, FileDiff, Loader2, RotateCcw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { versionQueryKeys } from '@/lib/api-client/versions'
import { undoProjectChangeGroup } from '../api'
import { logWorkspaceChangeError, workspaceChangeErrorMessage } from '../errors'
import type { WorkspaceChangeGroupSummary } from '../types'
import { invalidateProjectChangeQueries, prefetchProjectChangeReviewThread } from '../use-change-review'

interface AgentChangeSummaryCardProps {
  projectId: string
  summary: WorkspaceChangeGroupSummary
  disabled?: boolean
  eagerPreload?: boolean
  onReview: (reviewThreadID: string, groupID: string) => void
  onWorkspaceChanged?: (paths: string[]) => void | Promise<void>
}

interface FileChangeSummary {
  path: string
  additions: number
  deletions: number
}

/** Durable summary for one Agent turn checkpoint, rendered without eager full-file fetches. */
export function AgentChangeSummaryCard({
  projectId,
  summary,
  disabled = false,
  onReview,
  onWorkspaceChanged,
}: AgentChangeSummaryCardProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [expanded, setExpanded] = useState(false)
  const [openingReview, setOpeningReview] = useState(false)

  const files = useMemo<FileChangeSummary[]>(
    () => (summary.files ?? []).map((file) => ({
      path: file.path,
      additions: file.additions,
      deletions: file.deletions,
    })),
    [summary.files],
  )
  const filesByPath = useMemo(() => new Map(files.map((file) => [file.path, file])), [files])
  const visiblePaths = useMemo(
    () => (files.length ? files.map((file) => file.path) : (summary.paths ?? [])),
    [files, summary.paths],
  )
  const totals = useMemo(
    () => files.reduce(
      (result, file) => ({ additions: result.additions + file.additions, deletions: result.deletions + file.deletions }),
      { additions: 0, deletions: 0 },
    ),
    [files],
  )
  const snapshotID = summary.review_thread_id || summary.run_id || summary.id

  const preloadReview = useCallback(async () => {
    if (disabled || !projectId || !snapshotID) return
    try {
      await prefetchProjectChangeReviewThread(queryClient, projectId, snapshotID)
    } catch (error) {
      console.warn('[AgentChangeSummaryCard.tsx] failed to preload snapshot diff; click will retry', {
        projectId,
        snapshotID,
        error,
      })
    }
  }, [disabled, projectId, queryClient, snapshotID])

  const undoMutation = useMutation({
    mutationFn: () => undoProjectChangeGroup(projectId, summary.id),
    onSuccess: async (result) => {
      await Promise.all([
        invalidateProjectChangeQueries(queryClient, projectId),
        queryClient.invalidateQueries({ queryKey: versionQueryKeys.all }),
      ])
      const paths = Array.from(new Set(result.affected_paths ?? []))
      if (paths.length) await onWorkspaceChanged?.(paths)
      toast.success(t('changes.undoSuccess'))
    },
    onError: (error) => {
      logWorkspaceChangeError('Failed to undo Agent turn snapshot', error)
      toast.error(t('changes.operationFailed'), { description: workspaceChangeErrorMessage(t, error) })
    },
  })

  const fileCount = visiblePaths.length || summary.change_set_count || 0
  const openReview = async () => {
    if (disabled || openingReview) return
    setOpeningReview(true)
    await preloadReview()
    onReview(snapshotID, summary.id)
    setOpeningReview(false)
  }

  const renderFileRow = (path: string) => {
    const file = filesByPath.get(path)
    return (
      <button
        key={path}
        type="button"
        disabled={disabled || openingReview}
        onClick={() => void openReview()}
        className="flex w-full items-center gap-3 border-b border-[var(--nova-border-soft)] px-3 py-2 text-left last:border-b-0 enabled:hover:bg-[var(--nova-hover)]"
      >
        <span className="min-w-0 flex-1 truncate">{path}</span>
        {file ? (
          <>
            <span className="shrink-0 font-mono text-[var(--nova-success)]">+{file.additions}</span>
            <span className="shrink-0 font-mono text-[var(--nova-danger)]">−{file.deletions}</span>
          </>
        ) : null}
      </button>
    )
  }

  return (
    <section
      data-change-summary-card={summary.id}
      onPointerEnter={() => void preloadReview()}
      onFocusCapture={() => void preloadReview()}
      className="overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-xs text-[var(--nova-text)]"
      aria-label={t('changes.summary.title', { count: fileCount })}
    >
      <header className="flex min-h-16 items-center gap-3 px-3 py-3">
        <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg bg-[var(--nova-bg)] text-[var(--nova-text-muted)]">
          <FileDiff className="h-4 w-4" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-semibold">{t('changes.summary.title', { count: fileCount })}</div>
          {files.length > 0 ? (
            <div className="mt-0.5 flex gap-2 font-mono text-xs">
              <span className="text-[var(--nova-success)]">+{totals.additions}</span>
              <span className="text-[var(--nova-danger)]">−{totals.deletions}</span>
            </div>
          ) : null}
        </div>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={!canUndoAgentChange(summary, disabled) || undoMutation.isPending}
          onClick={() => undoMutation.mutate()}
          className="shrink-0"
        >
          {undoMutation.isPending ? <Loader2 className="animate-spin" /> : <RotateCcw />}
          {t('changes.undo')}
        </Button>
        <Button type="button" size="sm" variant="outline" disabled={disabled || openingReview} onClick={() => void openReview()} className="shrink-0">
          {openingReview ? <Loader2 className="animate-spin" /> : null}
          {t('changes.review')}
        </Button>
      </header>

      {visiblePaths.length > 0 && (
        <Collapsible open={expanded} onOpenChange={setExpanded} className="border-t border-[var(--nova-border)]">
          {visiblePaths.slice(0, 3).map(renderFileRow)}
          {visiblePaths.length > 3 && (
            <>
              <CollapsibleContent className="nova-change-summary-files">
                {visiblePaths.slice(3).map(renderFileRow)}
              </CollapsibleContent>
              <CollapsibleTrigger
                type="button"
                className="group/files flex w-full items-center gap-2 border-t border-[var(--nova-border)] px-3 py-2 text-left text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]"
              >
                {expanded ? t('changes.summary.showLess') : t('changes.summary.showMore', { count: visiblePaths.length - 3 })}
                <ChevronDown aria-hidden="true" className="size-3.5 transition-transform duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)] group-data-[state=open]/files:rotate-180" />
              </CollapsibleTrigger>
            </>
          )}
        </Collapsible>
      )}
    </section>
  )
}

export function canUndoAgentChange(summary: WorkspaceChangeGroupSummary, disabled: boolean): boolean {
  return !disabled && summary.can_undo === true
}

import { Bot, Check, ChevronsDownUp, ChevronsUpDown, Columns2, PanelRightClose, PanelRightOpen, RefreshCw, Rows3, Undo2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import type { DiffLayout } from '@/features/diff/types'
import type { WorkspaceChangeGroupSummary } from '../types'

interface ReviewToolbarProps {
  selectedGroup: WorkspaceChangeGroupSummary | null
  fileCount: number
  additions: number
  deletions: number
  layout: DiffLayout
  busy: boolean
  refreshing: boolean
  allDiffsCollapsed: boolean
  navigatorVisible: boolean
  agentVisible: boolean
  onLayoutChange: (layout: DiffLayout) => void
  onUndo: () => void
  onDismiss: () => void
  onRefresh: () => void
  onToggleAllDiffs: () => void
  onToggleNavigator: () => void
  onToggleAgent?: () => void
  onClose?: () => void
}

export function ReviewToolbar({
  selectedGroup,
  fileCount,
  additions,
  deletions,
  layout,
  busy,
  refreshing,
  allDiffsCollapsed,
  navigatorVisible,
  agentVisible,
  onLayoutChange,
  onUndo,
  onDismiss,
  onRefresh,
  onToggleAllDiffs,
  onToggleNavigator,
  onToggleAgent,
  onClose,
}: ReviewToolbarProps) {
  const { t } = useTranslation()
  const canDismiss = Boolean(selectedGroup && !selectedGroup.dismissed)
  const CollapseIcon = allDiffsCollapsed ? ChevronsUpDown : ChevronsDownUp
  const NavigatorIcon = navigatorVisible ? PanelRightClose : PanelRightOpen

  return (
    <header className="shrink-0 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs text-[var(--nova-text-muted)]">
      <div className="flex min-h-9 flex-wrap items-center gap-1.5 px-2.5 py-1">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)]">
            {t('changes.filesChanged', { count: fileCount })}
          </span>
          <span className="font-mono text-[10px] tabular-nums text-[var(--nova-success)]">+{additions}</span>
          <span className="font-mono text-[10px] tabular-nums text-[var(--nova-danger)]">−{deletions}</span>
        </div>

        <div role="group" aria-label={t('changes.viewDiff')} className="flex h-7 items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-bg)] p-0.5">
          <button
            type="button"
            data-review-layout="unified"
            aria-pressed={layout === 'unified'}
            onClick={() => onLayoutChange('unified')}
            className={`flex h-6 items-center gap-1 rounded-[calc(var(--nova-radius)-2px)] px-2 text-[10px] ${layout === 'unified' ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]'}`}
          >
            <Rows3 className="h-3 w-3" />{t('changes.diff.unified')}
          </button>
          <button
            type="button"
            data-review-layout="split"
            aria-pressed={layout === 'split'}
            onClick={() => onLayoutChange('split')}
            className={`flex h-6 items-center gap-1 rounded-[calc(var(--nova-radius)-2px)] px-2 text-[10px] ${layout === 'split' ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]'}`}
          >
            <Columns2 className="h-3 w-3" />{t('changes.diff.split')}
          </button>
        </div>

        <Button
          type="button"
          size="icon-xs"
          variant="ghost"
          disabled={fileCount === 0}
          onClick={onToggleAllDiffs}
          aria-label={t(allDiffsCollapsed ? 'changes.expandAllDiffs' : 'changes.collapseAllDiffs')}
        >
          <CollapseIcon />
        </Button>
        <Button
          type="button"
          size="icon-xs"
          variant="ghost"
          onClick={onToggleNavigator}
          aria-pressed={navigatorVisible}
          aria-label={t(navigatorVisible ? 'changes.hideFileNavigator' : 'changes.showFileNavigator')}
        >
          <NavigatorIcon />
        </Button>
        <Button type="button" size="icon-xs" variant="ghost" disabled={busy || refreshing} onClick={onRefresh} aria-label={t('changes.refresh')}>
          <RefreshCw className={refreshing ? 'animate-spin' : ''} />
        </Button>
        {onToggleAgent && (
          <Button
            type="button"
            size="icon-xs"
            variant="ghost"
            onClick={onToggleAgent}
            aria-pressed={agentVisible}
            aria-label={t(agentVisible ? 'router.hideAgent' : 'router.showAgent')}
            className={agentVisible ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : undefined}
          >
            <Bot />
          </Button>
        )}
        {onClose ? (
          <Button type="button" size="icon-xs" variant="ghost" onClick={onClose} aria-label={t('common.close')}>
            <X />
          </Button>
        ) : null}
      </div>

      {selectedGroup && (
        <div className="flex min-h-8 flex-wrap items-center justify-end gap-1 border-t border-[var(--nova-border-soft)] px-2.5 py-0.5">
          <span className="mr-auto text-[10px] text-[var(--nova-text-faint)]">
            {t('changes.scope.group', { count: selectedGroup.paths?.length ?? fileCount })}
          </span>
          <Button
            type="button"
            size="xs"
            variant="outline"
            disabled={busy || selectedGroup.can_undo !== true}
            onClick={onUndo}
            className="border-[var(--nova-danger-border)] text-[var(--nova-danger)]"
          >
            <Undo2 />{t('changes.undo')}
          </Button>
          {canDismiss && (
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={busy}
              className="border-[var(--nova-success)]/40 text-[var(--nova-success)]"
              onClick={onDismiss}
            >
              <Check />{t('changes.acceptAll')}
            </Button>
          )}
        </div>
      )}
    </header>
  )
}

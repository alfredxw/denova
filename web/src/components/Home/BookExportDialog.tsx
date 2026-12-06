import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import {
  Check,
  ChevronDown,
  ChevronRight,
  ChevronsDownUp,
  ChevronsUpDown,
  Download,
  FileText,
  Folder,
  Loader2,
  Search,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { formatNumber } from '@/components/workbench/workbench-utils'
import {
  downloadBookExport,
  exportProjectBook,
  getProjectBookSummary,
  type BookExportScope,
  type BookRecord,
  type WorkspaceSummary,
} from '@/lib/api'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import {
  ALL_RANGE_CONTAINER,
  ancestorPathsOf,
  buildExportOutlineIndex,
  computeNodeStats,
  computeRangeStats,
  deriveDefaultRange,
  deriveInitialRangeForNode,
  flattenVisibleOutlineRows,
  getRangeEndpoints,
  type BookExportMode,
  type ExportOutlineNode,
  type ExportSelectionStats,
} from './book-export-scope'

export type BookExportTarget = Pick<BookRecord, 'project_id' | 'name'> & {
  initialTargetPath?: string
}

interface BookExportDialogProps {
  book: BookExportTarget | null
  onClose: () => void
  onBeforeExport?: () => Promise<boolean>
}

const MODES: BookExportMode[] = ['full', 'node', 'range']
const AUTO_EXPAND_NODE_LIMIT = 30
const SEARCH_INPUT_NODE_THRESHOLD = 8
const SELECT_TRIGGER_CLS = 'w-full min-w-0 overflow-hidden [&_[data-slot=select-value]]:block [&_[data-slot=select-value]]:min-w-0 [&_[data-slot=select-value]]:flex-1 [&_[data-slot=select-value]]:truncate [&_[data-slot=select-value]]:text-left'
const RADIO_ITEM_CLS = 'border-[var(--nova-text-faint)]/60 data-[state=checked]:border-[var(--nova-text)] data-[state=checked]:text-[var(--nova-text)]'
const SELECT_CONTENT_CLS = 'max-h-60 max-w-[var(--radix-select-trigger-width)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]'

/**
 * Dialog for exporting a Writing book to TXT as a full book, any directory/chapter/section
 * subtree, or an inclusive start/end range in manuscript reading order.
 */
export function BookExportDialog({ book, onClose, onBeforeExport }: BookExportDialogProps) {
  const { t } = useTranslation()
  const idPrefix = useId()
  const [summary, setSummary] = useState<WorkspaceSummary | null>(null)
  const [loading, setLoading] = useState(false)
  const [exporting, setExporting] = useState(false)
  const [error, setError] = useState('')
  const [mode, setMode] = useState<BookExportMode>('full')
  const [selectedNodePath, setSelectedNodePath] = useState('')
  const [expandedPaths, setExpandedPaths] = useState<Set<string>>(() => new Set())
  const [searchQuery, setSearchQuery] = useState('')
  const [containerPath, setContainerPath] = useState(ALL_RANGE_CONTAINER)
  const [fromPath, setFromPath] = useState('')
  const [toPath, setToPath] = useState('')
  const [rangeCustomized, setRangeCustomized] = useState(false)
  const loadRequestRef = useRef(0)
  const scrolledInitialRef = useRef(false)
  const onBeforeExportRef = useRef(onBeforeExport)
  onBeforeExportRef.current = onBeforeExport

  const busy = loading || exporting
  const projectId = book?.project_id ?? ''
  const initialTargetPath = book?.initialTargetPath ?? ''

  const index = useMemo(
    () => (summary ? buildExportOutlineIndex(summary) : null),
    [summary],
  )
  const isSections = summary?.structure === 'sections'

  const initializeSelection = useCallback((loaded: WorkspaceSummary, presetTarget: string) => {
    const nextIndex = buildExportOutlineIndex(loaded)
    const hasPreset = Boolean(presetTarget && nextIndex.byPath.has(presetTarget))
    const defaultNode = hasPreset
      ? presetTarget
      : (nextIndex.roots.find((node) => node.nonEmptyCount > 0)?.path ?? nextIndex.roots[0]?.path ?? '')

    const initialExpanded = new Set<string>()
    if (nextIndex.totalNodes <= AUTO_EXPAND_NODE_LIMIT) {
      for (const dir of nextIndex.expandableDirectories) initialExpanded.add(dir.path)
    } else if (hasPreset) {
      for (const ancestor of ancestorPathsOf(nextIndex, presetTarget)) initialExpanded.add(ancestor)
    }

    const initialRange = hasPreset
      ? deriveInitialRangeForNode(nextIndex, presetTarget)
      : deriveDefaultRange(nextIndex)

    setMode(hasPreset ? 'node' : 'full')
    setSelectedNodePath(defaultNode)
    setExpandedPaths(initialExpanded)
    setSearchQuery('')
    setContainerPath(initialRange.containerPath)
    setFromPath(initialRange.fromPath)
    setToPath(initialRange.toPath)
    setRangeCustomized(false)
    scrolledInitialRef.current = !hasPreset
  }, [])

  useEffect(() => {
    if (!projectId) {
      loadRequestRef.current += 1
      setSummary(null)
      setError('')
      setLoading(false)
      setExporting(false)
      return
    }
    const requestID = ++loadRequestRef.current
    setLoading(true)
    setError('')
    setSummary(null)
    void (async () => {
      try {
        if (onBeforeExportRef.current && !(await onBeforeExportRef.current())) {
          if (requestID !== loadRequestRef.current) return
          setError(t('bookStructure.flushBeforeMutate'))
          return
        }
        const loaded = await getProjectBookSummary(projectId)
        if (requestID !== loadRequestRef.current) return
        setSummary(loaded)
        initializeSelection(loaded, initialTargetPath)
      } catch (cause) {
        if (requestID !== loadRequestRef.current) return
        console.error('[BookExportDialog] failed to load manuscript summary', { projectId, cause })
        setError(cause instanceof Error ? cause.message : String(cause))
      } finally {
        if (requestID === loadRequestRef.current) setLoading(false)
      }
    })()
    return () => {
      loadRequestRef.current += 1
    }
  }, [initializeSelection, initialTargetPath, projectId, t])

  const visibleRows = useMemo(() => {
    if (!index) return []
    return flattenVisibleOutlineRows(index, expandedPaths, selectedNodePath, searchQuery)
  }, [expandedPaths, index, searchQuery, selectedNodePath])

  const allDirectoriesExpanded = Boolean(
    index
    && index.expandableDirectories.length > 0
    && index.expandableDirectories.every((dir) => expandedPaths.has(dir.path)),
  )

  const toggleExpanded = useCallback((path: string) => {
    setExpandedPaths((prev) => {
      const next = new Set(prev)
      if (next.has(path)) next.delete(path)
      else next.add(path)
      return next
    })
  }, [])

  const toggleExpandAll = useCallback(() => {
    if (!index) return
    if (allDirectoriesExpanded) {
      setExpandedPaths(new Set())
      return
    }
    setExpandedPaths(new Set(index.expandableDirectories.map((dir) => dir.path)))
  }, [allDirectoriesExpanded, index])

  const rangeEndpoints = useMemo(
    () => (index ? getRangeEndpoints(index, containerPath) : []),
    [containerPath, index],
  )

  const handleModeChange = (next: string) => {
    if (busy || (next !== 'full' && next !== 'node' && next !== 'range')) return
    setError('')
    if (next === 'range' && mode === 'node' && index && selectedNodePath && !rangeCustomized) {
      const derived = deriveInitialRangeForNode(index, selectedNodePath)
      setContainerPath(derived.containerPath)
      setFromPath(derived.fromPath)
      setToPath(derived.toPath)
    }
    if (next === 'node' && index && !selectedNodePath && index.roots.length > 0) {
      setSelectedNodePath(index.roots.find((node) => node.nonEmptyCount > 0)?.path ?? index.roots[0].path)
    }
    setMode(next)
  }

  const handleContainerChange = (nextContainer: string) => {
    if (!index) return
    setContainerPath(nextContainer)
    const endpoints = getRangeEndpoints(index, nextContainer)
    setFromPath(endpoints[0]?.path ?? '')
    setToPath(endpoints[endpoints.length - 1]?.path ?? '')
    setRangeCustomized(true)
    setError('')
  }

  const handleFromChange = (nextFrom: string) => {
    setFromPath(nextFrom)
    const fromIdx = rangeEndpoints.findIndex((item) => item.path === nextFrom)
    const toIdx = rangeEndpoints.findIndex((item) => item.path === toPath)
    if (fromIdx !== -1 && (toIdx === -1 || fromIdx > toIdx)) {
      setToPath(nextFrom)
    }
    setRangeCustomized(true)
    setError('')
  }

  const handleToChange = (nextTo: string) => {
    setToPath(nextTo)
    const fromIdx = rangeEndpoints.findIndex((item) => item.path === fromPath)
    const toIdx = rangeEndpoints.findIndex((item) => item.path === nextTo)
    if (toIdx !== -1 && (fromIdx === -1 || toIdx < fromIdx)) {
      setFromPath(nextTo)
    }
    setRangeCustomized(true)
    setError('')
  }

  const selectionStats: ExportSelectionStats = useMemo(() => {
    if (!index) return { leafCount: 0, nonEmptyCount: 0, emptyCount: 0, words: 0 }
    switch (mode) {
      case 'full':
        return {
          leafCount: index.totalLeaves,
          nonEmptyCount: index.totalNonEmpty,
          emptyCount: Math.max(0, index.totalLeaves - index.totalNonEmpty),
          words: index.totalWords,
        }
      case 'node':
        return computeNodeStats(index, selectedNodePath)
      case 'range':
        return computeRangeStats(index, fromPath, toPath)
    }
  }, [fromPath, index, mode, selectedNodePath, toPath])

  const canExport = Boolean(
    book
    && !busy
    && index
    && selectionStats.nonEmptyCount > 0
    && (mode === 'full' || (mode === 'node' && selectedNodePath) || (mode === 'range' && fromPath && toPath)),
  )

  const handleExport = async () => {
    if (!book || !canExport) return
    setExporting(true)
    setError('')
    try {
      if (onBeforeExportRef.current && !(await onBeforeExportRef.current())) {
        setError(t('bookStructure.flushBeforeMutate'))
        return
      }
      const scope: BookExportScope = mode === 'node'
        ? { target: selectedNodePath }
        : mode === 'range'
          ? { from: fromPath, to: toPath }
          : {}
      const file = await exportProjectBook(book.project_id, { format: 'txt', ...scope })
      downloadBookExport(file)
      toast.success(t('home.exportStarted', { filename: file.filename }))
      onClose()
    } catch (cause) {
      console.error('[BookExportDialog] book export failed', { projectId: book.project_id, mode, cause })
      const message = cause instanceof Error ? cause.message : String(cause)
      setError(message)
      toast.error(t('home.exportError'), { description: message })
    } finally {
      setExporting(false)
    }
  }

  const formatNodeStats = (node: ExportOutlineNode): string => {
    if (node.nonEmptyCount === 0) return t('bookStructure.status.empty')
    if (!node.directory) return t('common.words', { count: formatNumber(node.words) })
    return isSections
      ? t('bookStructure.sectionCount', { count: node.nonEmptyCount })
      : t('home.exportChapterCount', { count: node.nonEmptyCount })
  }

  const formatSummaryStats = (stats: ExportSelectionStats): string => (
    isSections
      ? t('bookStructure.statsSections', { chapters: formatNumber(stats.nonEmptyCount), words: formatNumber(stats.words) })
      : t('home.exportStatsChapters', { count: formatNumber(stats.nonEmptyCount), words: formatNumber(stats.words) })
  )

  const scrollSelectedIntoView = useCallback((element: HTMLElement | null) => {
    if (!element || scrolledInitialRef.current) return
    scrolledInitialRef.current = true
    if (typeof element.scrollIntoView === 'function') {
      element.scrollIntoView({ block: 'nearest' })
    }
  }, [])

  const hasAnyNonEmpty = Boolean(index && index.totalNonEmpty > 0)
  const hasAnyNodes = Boolean(index && index.totalNodes > 0)
  const showSearch = Boolean(index && index.totalNodes > SEARCH_INPUT_NODE_THRESHOLD)
  const showContainerSelector = Boolean(index && index.rangeContainers.length > 0)
  const allRangeLabel = isSections ? t('home.exportRangeAllSections') : t('home.exportRangeAllChapters')
  const showBreadcrumbInRange = containerPath === ALL_RANGE_CONTAINER && showContainerSelector

  return (
    <Dialog open={Boolean(book)} onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t('home.exportTxt')}</DialogTitle>
          <DialogDescription className={book?.name ? 'truncate' : 'sr-only'}>
            {book?.name || t('home.unnamedBook')}
          </DialogDescription>
        </DialogHeader>

        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto overflow-x-hidden">
          {loading ? (
            <div className="flex items-center justify-center gap-2 rounded-md border border-[var(--nova-border)] px-3 py-8 text-xs text-muted-foreground">
              <Loader2 className="size-3.5 animate-spin" />
              <span>{t('common.loading')}</span>
            </div>
          ) : index ? (
            !hasAnyNodes ? (
              <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-8 text-center text-xs text-muted-foreground">
                {t('home.exportNoChapters')}
              </div>
            ) : (
              <>
                <FieldSet disabled={busy}>
                  <FieldLegend variant="label">{t('home.exportScope')}</FieldLegend>
                  <ToggleGroup
                    type="single"
                    variant="outline"
                    size="sm"
                    value={mode}
                    disabled={busy}
                    className="w-full flex-wrap items-stretch"
                    aria-label={t('home.exportScope')}
                    onValueChange={handleModeChange}
                  >
                    {MODES.map((item) => (
                      <ToggleGroupItem
                        key={item}
                        value={item}
                        disabled={item === 'range' && index.leaves.length === 0}
                        className="h-auto min-w-0 flex-1 basis-full whitespace-normal py-2 sm:basis-0"
                      >
                        {mode === item ? <Check className="size-3 shrink-0" /> : null}
                        {t(
                          item === 'full'
                            ? 'home.exportModeFull'
                            : item === 'node'
                              ? 'home.exportModeNode'
                              : 'home.exportModeRange',
                        )}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                </FieldSet>

                {mode === 'node' ? (
                  <div className="flex min-h-0 flex-col gap-2">
                    {(showSearch || index.expandableDirectories.length > 0) ? (
                      <div className="flex min-w-0 items-center gap-1.5">
                        {showSearch ? (
                          <div className="relative min-w-0 flex-1">
                            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
                            <Input
                              value={searchQuery}
                              disabled={busy}
                              placeholder={t('home.exportSearchPlaceholder')}
                              aria-label={t('home.exportSearchPlaceholder')}
                              className="h-8 pl-8 text-xs"
                              onChange={(event) => setSearchQuery(event.target.value)}
                            />
                          </div>
                        ) : (
                          <span className="min-w-0 flex-1 truncate text-xs font-medium text-muted-foreground">
                            {t('bookStructure.manuscript')}
                          </span>
                        )}
                        {index.expandableDirectories.length > 0 ? (
                          <TooltipIconButton
                            label={t(allDirectoriesExpanded ? 'common.collapseAll' : 'common.expandAll')}
                            disabled={busy}
                            className="shrink-0"
                            onClick={toggleExpandAll}
                          >
                            {allDirectoriesExpanded
                              ? <ChevronsDownUp className="size-3.5" />
                              : <ChevronsUpDown className="size-3.5" />}
                          </TooltipIconButton>
                        ) : null}
                      </div>
                    ) : null}

                    {visibleRows.length === 0 ? (
                      <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">
                        {t('home.exportSearchEmpty')}
                      </div>
                    ) : (
                      <RadioGroup
                        value={selectedNodePath}
                        onValueChange={(value) => {
                          setSelectedNodePath(value)
                          setError('')
                        }}
                        aria-label={t('home.exportModeNode')}
                        className="flex max-h-64 min-w-0 flex-col gap-0.5 overflow-y-auto overflow-x-hidden rounded-md border border-[var(--nova-border)] p-1.5"
                      >
                        {visibleRows.map(({ node, hasChildren, expanded, withinSelected }) => {
                          const isSelected = selectedNodePath === node.path
                          const radioId = `${idPrefix}-${node.entry}`
                          const indentPx = 6 + Math.min(node.depth, 6) * 14
                          const rowCls = cn(
                            'flex min-w-0 items-center gap-1.5 rounded-md border py-1 pr-2 text-xs transition-colors',
                            isSelected
                              ? 'border-[var(--nova-accent)] bg-[var(--nova-active)] text-[var(--nova-text)]'
                              : withinSelected
                                ? 'border-transparent bg-[var(--nova-active)]/40 text-[var(--nova-text)]'
                                : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]',
                          )
                          const statsLabel = formatNodeStats(node)

                          if (hasChildren) {
                            return (
                              <div
                                key={node.path}
                                ref={isSelected ? scrollSelectedIntoView : undefined}
                                className={rowCls}
                                style={{ paddingInlineStart: indentPx }}
                              >
                                <label
                                  htmlFor={radioId}
                                  className="flex size-6 shrink-0 cursor-pointer items-center justify-center rounded hover:bg-[var(--nova-surface-2)]"
                                >
                                  <RadioGroupItem
                                    id={radioId}
                                    value={node.path}
                                    disabled={busy}
                                    aria-label={node.title}
                                    className={RADIO_ITEM_CLS}
                                  />
                                </label>
                                <button
                                  type="button"
                                  disabled={busy}
                                  aria-expanded={expanded}
                                  className="flex min-h-0 min-w-0 flex-1 items-center gap-1.5 py-0.5 text-left"
                                  title={node.breadcrumb}
                                  onClick={() => toggleExpanded(node.path)}
                                >
                                  {expanded
                                    ? <ChevronDown className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                                    : <ChevronRight className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                                  <Folder className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                                  <span className="min-w-0 flex-1 truncate font-medium text-[var(--nova-text)]">
                                    {node.title}
                                  </span>
                                  <span className="shrink-0 whitespace-nowrap text-[11px] tabular-nums text-[var(--nova-text-faint)]">
                                    {statsLabel}
                                  </span>
                                </button>
                              </div>
                            )
                          }

                          return (
                            <label
                              key={node.path}
                              ref={isSelected ? scrollSelectedIntoView : undefined}
                              htmlFor={radioId}
                              className={cn(rowCls, 'cursor-pointer')}
                              style={{ paddingInlineStart: indentPx }}
                              title={node.breadcrumb}
                            >
                              <span className="flex size-6 shrink-0 items-center justify-center">
                                <RadioGroupItem
                                  id={radioId}
                                  value={node.path}
                                  disabled={busy}
                                  aria-label={node.title}
                                  className={RADIO_ITEM_CLS}
                                />
                              </span>
                              <span className="size-3.5 shrink-0" aria-hidden="true" />
                              {node.directory
                                ? <Folder className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                                : <FileText className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />}
                              <span className="min-w-0 flex-1 truncate text-[var(--nova-text)]">
                                {node.title}
                              </span>
                              <span className="shrink-0 whitespace-nowrap text-[11px] tabular-nums text-[var(--nova-text-faint)]">
                                {statsLabel}
                              </span>
                            </label>
                          )
                        })}
                      </RadioGroup>
                    )}
                  </div>
                ) : null}

                {mode === 'range' ? (
                  <div className="flex min-w-0 flex-col gap-3">
                    {showContainerSelector ? (
                      <Field>
                        <FieldLabel htmlFor={`${idPrefix}-container`}>{t('home.exportRangeContainer')}</FieldLabel>
                        <Select value={containerPath} disabled={busy} onValueChange={handleContainerChange}>
                          <SelectTrigger id={`${idPrefix}-container`} className={SELECT_TRIGGER_CLS}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent className={SELECT_CONTENT_CLS}>
                            <SelectGroup>
                              <SelectItem value={ALL_RANGE_CONTAINER} className="text-xs">
                                {allRangeLabel}
                              </SelectItem>
                              {index.rangeContainers.map((dir) => (
                                <SelectItem key={dir.path} value={dir.path} className="text-xs">
                                  {dir.breadcrumb}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                      </Field>
                    ) : null}

                    <div className="grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-2">
                      <Field>
                        <FieldLabel htmlFor={`${idPrefix}-from`}>{t('home.exportRangeStart')}</FieldLabel>
                        <Select value={fromPath} disabled={busy || rangeEndpoints.length === 0} onValueChange={handleFromChange}>
                          <SelectTrigger id={`${idPrefix}-from`} className={SELECT_TRIGGER_CLS}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent className={SELECT_CONTENT_CLS}>
                            <SelectGroup>
                              {rangeEndpoints.map((item) => (
                                <SelectItem key={item.path} value={item.path} className="text-xs">
                                  {showBreadcrumbInRange ? item.breadcrumb : item.title}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                      </Field>
                      <Field>
                        <FieldLabel htmlFor={`${idPrefix}-to`}>{t('home.exportRangeEnd')}</FieldLabel>
                        <Select value={toPath} disabled={busy || rangeEndpoints.length === 0} onValueChange={handleToChange}>
                          <SelectTrigger id={`${idPrefix}-to`} className={SELECT_TRIGGER_CLS}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent className={SELECT_CONTENT_CLS}>
                            <SelectGroup>
                              {rangeEndpoints.map((item) => (
                                <SelectItem key={item.path} value={item.path} className="text-xs">
                                  {showBreadcrumbInRange ? item.breadcrumb : item.title}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                      </Field>
                    </div>
                  </div>
                ) : null}

                <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs">
                  {selectionStats.nonEmptyCount > 0 ? (
                    <>
                      <span className="font-medium tabular-nums text-[var(--nova-text)]">
                        {formatSummaryStats(selectionStats)}
                      </span>
                      {selectionStats.emptyCount > 0 ? (
                        <span className="text-[11px] text-[var(--nova-text-faint)]">
                          {t('home.exportSkippedEmpty', { count: selectionStats.emptyCount })}
                        </span>
                      ) : null}
                    </>
                  ) : (
                    <span className="text-[var(--nova-text-faint)]">
                      {!hasAnyNonEmpty
                        ? t('home.exportNoChapters')
                        : mode === 'node' && !selectedNodePath
                          ? t('home.exportSelectNodeHint')
                          : t('home.exportNoContentInScope')}
                    </span>
                  )}
                </div>
              </>
            )
          ) : null}

          {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" disabled={busy} onClick={onClose}>
            {t('common.cancel')}
          </Button>
          <Button type="button" disabled={!canExport} onClick={() => void handleExport()}>
            {exporting
              ? <Loader2 data-icon="inline-start" className="animate-spin" />
              : <Download data-icon="inline-start" />}
            {t(exporting ? 'home.exporting' : 'home.exportTxt')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

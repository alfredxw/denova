import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, Download, FileText, Folder, Loader2, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { formatNumber } from '@/components/workbench/workbench-utils'
import { downloadBookExport, exportProjectBook, getProjectBookSummary, type BookExportScope, type BookRecord, type ChapterSummary, type ManuscriptNode, type WorkspaceSummary } from '@/lib/api'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'

export type BookExportTarget = Pick<BookRecord, 'project_id' | 'name'> & { initialTargetPath?: string }
export const ALL_RANGE_CONTAINER = '__all__'

type BookExportMode = 'full' | 'node' | 'range'
interface ExportOutlineNode { path: string; title: string; directory: boolean; depth: number; parentPath: string | null; breadcrumb: string; entry: number; exit: number; leafCount: number; nonEmptyCount: number; words: number; children: ExportOutlineNode[] }
interface ExportOutlineIndex { roots: ExportOutlineNode[]; byPath: Map<string, ExportOutlineNode>; containers: ExportOutlineNode[]; leaves: ExportOutlineNode[]; totalNodes: number; totalLeaves: number; totalNonEmpty: number; totalWords: number }
interface ExportSelectionStats { leafCount: number; nonEmptyCount: number; emptyCount: number; words: number }

const EMPTY_STATS: ExportSelectionStats = { leafCount: 0, nonEmptyCount: 0, emptyCount: 0, words: 0 }
const SELECT_TRIGGER_CLS = 'w-full min-w-0 overflow-hidden [&_[data-slot=select-value]]:block [&_[data-slot=select-value]]:min-w-0 [&_[data-slot=select-value]]:flex-1 [&_[data-slot=select-value]]:truncate [&_[data-slot=select-value]]:text-left'
const RADIO_CLS = 'border-[var(--nova-text-faint)]/60 data-[state=checked]:border-[var(--nova-text)] data-[state=checked]:text-[var(--nova-text)]'
const SELECT_CONTENT_CLS = 'max-h-60 max-w-[var(--radix-select-trigger-width)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]'

function fallbackManuscript(chapters: ChapterSummary[]): ManuscriptNode[] {
  const roots: ManuscriptNode[] = [], dirs = new Map<string, ManuscriptNode>()
  for (const ch of chapters) {
    let list = roots
    for (const anc of ch.ancestors ?? []) {
      let dir = dirs.get(anc.path)
      if (!dir) { dir = { path: anc.path, title: anc.title, directory: true, children: [] }; dirs.set(anc.path, dir); list.push(dir) }
      list = dir.children!
    }
    list.push({ path: ch.path, title: ch.display_title, index: ch.index, directory: false })
  }
  return roots
}

export function buildExportOutlineIndex(summary: Pick<WorkspaceSummary, 'manuscript' | 'chapters'>): ExportOutlineIndex {
  const byChapter = new Map(summary.chapters.map((c) => [c.path, c])), byPath = new Map<string, ExportOutlineNode>()
  const containers: ExportOutlineNode[] = [], leaves: ExportOutlineNode[] = []
  let seq = 0
  const visit = (items: ManuscriptNode[], depth: number, parentPath: string | null, titles: string[]): ExportOutlineNode[] => items.map((item) => {
    const entry = ++seq, parts = [...titles, item.title]
    const children = item.directory && Array.isArray(item.children) ? visit(item.children, depth + 1, item.path, parts) : []
    const words = item.directory ? children.reduce((s, c) => s + c.words, 0) : (byChapter.get(item.path)?.words ?? 0)
    const leafCount = item.directory ? children.reduce((s, c) => s + c.leafCount, 0) : 1
    const nonEmptyCount = item.directory ? children.reduce((s, c) => s + c.nonEmptyCount, 0) : (words > 0 ? 1 : 0)
    const node: ExportOutlineNode = { path: item.path, title: item.title, directory: item.directory, depth, parentPath, breadcrumb: parts.join(' / '), entry, exit: seq, leafCount, nonEmptyCount, words, children }
    byPath.set(node.path, node)
    if (!node.directory) leaves.push(node)
    return node
  })
  const roots = visit(Array.isArray(summary.manuscript) ? summary.manuscript : fallbackManuscript(summary.chapters), 0, null, [])
  const collect = (items: ExportOutlineNode[]) => { for (const n of items) if (n.directory && n.children.length) { containers.push(n); collect(n.children) } }
  collect(roots)
  return { roots, byPath, containers, leaves, totalNodes: byPath.size, totalLeaves: roots.reduce((s, r) => s + r.leafCount, 0), totalNonEmpty: roots.reduce((s, r) => s + r.nonEmptyCount, 0), totalWords: roots.reduce((s, r) => s + r.words, 0) }
}

export function flattenVisibleOutlineRows(index: ExportOutlineIndex, expandedPaths: ReadonlySet<string>, selectedPath: string, query: string) {
  const q = query.trim().toLowerCase(), sel = selectedPath ? index.byPath.get(selectedPath) : undefined
  const rows: Array<{ node: ExportOutlineNode; hasChildren: boolean; expanded: boolean; withinSelected: boolean }> = []
  const matches = (n: ExportOutlineNode) => n.title.toLowerCase().includes(q) || n.path.toLowerCase().includes(q)
  const cache = new Map<string, boolean>()
  const hasDesc = (n: ExportOutlineNode): boolean => {
    const cached = cache.get(n.path); if (cached !== undefined) return cached
    const hit = n.children.some((c) => matches(c) || hasDesc(c)); cache.set(n.path, hit); return hit
  }
  const walk = (items: ExportOutlineNode[], ancMatch: boolean) => {
    for (const node of items) {
      const own = !q || matches(node), child = Boolean(q && hasDesc(node))
      if (q && !ancMatch && !own && !child) continue
      const hasChildren = node.directory && node.children.length > 0, expanded = hasChildren && (child || expandedPaths.has(node.path))
      rows.push({ node, hasChildren, expanded, withinSelected: Boolean(sel && node.path !== sel.path && node.entry > sel.entry && node.entry <= sel.exit) })
      if (expanded) walk(node.children, ancMatch || own)
    }
  }
  walk(index.roots, false)
  return rows
}

export function computeRangeStats(index: ExportOutlineIndex, fromPath: string, toPath: string): ExportSelectionStats {
  const from = fromPath ? index.byPath.get(fromPath) : undefined, to = toPath ? index.byPath.get(toPath) : undefined
  if (!from || !to) return EMPTY_STATS
  if (from.path !== to.path && (from.entry > to.entry || (from.entry <= to.entry && to.exit <= from.exit) || (to.entry <= from.entry && from.exit <= to.exit))) return EMPTY_STATS
  let leafCount = 0, nonEmptyCount = 0, words = 0
  for (const leaf of index.leaves) {
    if (leaf.entry < from.entry) continue
    if (leaf.entry > to.exit) break
    leafCount += 1; if (leaf.words > 0) { nonEmptyCount += 1; words += leaf.words }
  }
  return { leafCount, nonEmptyCount, emptyCount: Math.max(0, leafCount - nonEmptyCount), words }
}

export function deriveInitialRangeForNode(index: ExportOutlineIndex, nodePath: string) {
  const node = nodePath ? index.byPath.get(nodePath) : undefined
  if (!node) return { containerPath: ALL_RANGE_CONTAINER, fromPath: index.leaves[0]?.path ?? '', toPath: index.leaves.at(-1)?.path ?? '' }
  if (node.directory && node.children.length) return { containerPath: node.path, fromPath: node.children[0].path, toPath: node.children.at(-1)!.path }
  return { containerPath: node.parentPath && index.byPath.has(node.parentPath) ? node.parentPath : ALL_RANGE_CONTAINER, fromPath: node.path, toPath: node.path }
}

function RangeSelect({ id, label, value, disabled, options, onChange }: { id: string; label: string; value: string; disabled: boolean; options: Array<{ value: string; label: string }>; onChange: (v: string) => void }) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Select value={value} disabled={disabled} onValueChange={onChange}>
        <SelectTrigger id={id} className={SELECT_TRIGGER_CLS}><SelectValue /></SelectTrigger>
        <SelectContent className={SELECT_CONTENT_CLS}><SelectGroup>{options.map((o) => <SelectItem key={o.value} value={o.value} className="text-xs">{o.label}</SelectItem>)}</SelectGroup></SelectContent>
      </Select>
    </Field>
  )
}

/** Dialog for exporting a Writing book to TXT as full book, subtree, or inclusive range. */
export function BookExportDialog({ book, onClose, onBeforeExport }: { book: BookExportTarget | null; onClose: () => void; onBeforeExport?: () => Promise<boolean> }) {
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
  const reqRef = useRef(0), scrolledRef = useRef(false), onBeforeRef = useRef(onBeforeExport)
  onBeforeRef.current = onBeforeExport

  const busy = loading || exporting, projectId = book?.project_id ?? '', initialTargetPath = book?.initialTargetPath ?? ''
  const index = useMemo(() => (summary ? buildExportOutlineIndex(summary) : null), [summary])
  const isSections = summary?.structure === 'sections'

  useEffect(() => {
    if (!projectId) { reqRef.current += 1; setSummary(null); setError(''); setLoading(false); setExporting(false); return }
    const id = ++reqRef.current
    setLoading(true); setError(''); setSummary(null)
    void (async () => {
      try {
        if (onBeforeRef.current && !(await onBeforeRef.current())) { if (id === reqRef.current) setError(t('bookStructure.flushBeforeMutate')); return }
        const loaded = await getProjectBookSummary(projectId)
        if (id !== reqRef.current) return
        const idx = buildExportOutlineIndex(loaded), hasPreset = Boolean(initialTargetPath && idx.byPath.has(initialTargetPath))
        const expanded = new Set<string>()
        if (idx.totalNodes <= 30) idx.containers.forEach((d) => expanded.add(d.path))
        else if (hasPreset) for (let cur = idx.byPath.get(initialTargetPath)?.parentPath ?? null; cur; cur = idx.byPath.get(cur)?.parentPath ?? null) expanded.add(cur)
        const range = deriveInitialRangeForNode(idx, hasPreset ? initialTargetPath : '')
        setSummary(loaded); setMode(hasPreset ? 'node' : 'full')
        setSelectedNodePath(hasPreset ? initialTargetPath : (idx.roots.find((n) => n.nonEmptyCount > 0)?.path ?? idx.roots[0]?.path ?? ''))
        setExpandedPaths(expanded); setSearchQuery(''); setContainerPath(range.containerPath); setFromPath(range.fromPath); setToPath(range.toPath)
        setRangeCustomized(false); scrolledRef.current = !hasPreset
      } catch (cause) {
        if (id !== reqRef.current) return
        console.error('[BookExportDialog] failed to load manuscript summary', { projectId, cause })
        setError(cause instanceof Error ? cause.message : String(cause))
      } finally { if (id === reqRef.current) setLoading(false) }
    })()
    return () => { reqRef.current += 1 }
  }, [initialTargetPath, projectId, t])

  const visibleRows = useMemo(() => (index ? flattenVisibleOutlineRows(index, expandedPaths, selectedNodePath, searchQuery) : []), [expandedPaths, index, searchQuery, selectedNodePath])
  const allExpanded = Boolean(index && index.containers.length > 0 && index.containers.every((d) => expandedPaths.has(d.path)))
  const rangeEndpoints = useMemo(() => (!index ? [] : containerPath === ALL_RANGE_CONTAINER ? index.leaves : (index.byPath.get(containerPath)?.children ?? [])), [containerPath, index])

  const updateEndpoint = (which: 'from' | 'to', val: string) => {
    const nf = which === 'from' ? val : fromPath, nt = which === 'to' ? val : toPath
    const fi = rangeEndpoints.findIndex((i) => i.path === nf), ti = rangeEndpoints.findIndex((i) => i.path === nt)
    setFromPath(which === 'to' && ti !== -1 && (fi === -1 || ti < fi) ? val : nf)
    setToPath(which === 'from' && fi !== -1 && (ti === -1 || fi > ti) ? val : nt)
    setRangeCustomized(true); setError('')
  }

  const stats = useMemo<ExportSelectionStats>(() => {
    if (!index) return EMPTY_STATS
    if (mode === 'full') return { leafCount: index.totalLeaves, nonEmptyCount: index.totalNonEmpty, emptyCount: Math.max(0, index.totalLeaves - index.totalNonEmpty), words: index.totalWords }
    if (mode === 'node') { const n = selectedNodePath ? index.byPath.get(selectedNodePath) : undefined; return n ? { leafCount: n.leafCount, nonEmptyCount: n.nonEmptyCount, emptyCount: Math.max(0, n.leafCount - n.nonEmptyCount), words: n.words } : EMPTY_STATS }
    return computeRangeStats(index, fromPath, toPath)
  }, [fromPath, index, mode, selectedNodePath, toPath])

  const canExport = Boolean(book && !busy && index && stats.nonEmptyCount > 0 && (mode === 'full' || (mode === 'node' && selectedNodePath) || (mode === 'range' && fromPath && toPath)))

  const handleExport = async () => {
    if (!book || !canExport) return
    setExporting(true); setError('')
    try {
      if (onBeforeRef.current && !(await onBeforeRef.current())) { setError(t('bookStructure.flushBeforeMutate')); return }
      const scope: BookExportScope = mode === 'node' ? { target: selectedNodePath } : mode === 'range' ? { from: fromPath, to: toPath } : {}
      const file = await exportProjectBook(book.project_id, { format: 'txt', ...scope })
      downloadBookExport(file); toast.success(t('home.exportStarted', { filename: file.filename })); onClose()
    } catch (cause) {
      console.error('[BookExportDialog] book export failed', { projectId: book.project_id, mode, cause })
      const msg = cause instanceof Error ? cause.message : String(cause)
      setError(msg); toast.error(t('home.exportError'), { description: msg })
    } finally { setExporting(false) }
  }

  const scrollSelected = useCallback((el: HTMLElement | null) => { if (el && !scrolledRef.current) { scrolledRef.current = true; el.scrollIntoView?.({ block: 'nearest' }) } }, [])
  const showContainers = Boolean(index && index.containers.length > 0)
  const endpointOptions = rangeEndpoints.map((item) => ({ value: item.path, label: containerPath === ALL_RANGE_CONTAINER && showContainers ? item.breadcrumb : item.title }))

  return (
    <Dialog open={Boolean(book)} onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t('home.exportTxt')}</DialogTitle>
          <DialogDescription className={book?.name ? 'truncate' : 'sr-only'}>{book?.name || t('home.unnamedBook')}</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto overflow-x-hidden">
          {loading ? (
            <div className="flex items-center justify-center gap-2 rounded-md border border-[var(--nova-border)] px-3 py-8 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" /><span>{t('common.loading')}</span></div>
          ) : index ? (
            index.totalNodes === 0 ? (
              <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-8 text-center text-xs text-muted-foreground">{t('home.exportNoChapters')}</div>
            ) : (
              <>
                <FieldSet disabled={busy}>
                  <FieldLegend variant="label">{t('home.exportScope')}</FieldLegend>
                  <ToggleGroup type="single" variant="outline" size="sm" value={mode} disabled={busy} className="w-full flex-wrap items-stretch" aria-label={t('home.exportScope')} onValueChange={(next) => {
                    if (busy || (next !== 'full' && next !== 'node' && next !== 'range')) return
                    setError('')
                    if (next === 'range' && mode === 'node' && selectedNodePath && !rangeCustomized) {
                      const d = deriveInitialRangeForNode(index, selectedNodePath); setContainerPath(d.containerPath); setFromPath(d.fromPath); setToPath(d.toPath)
                    }
                    if (next === 'node' && !selectedNodePath && index.roots.length) setSelectedNodePath(index.roots.find((n) => n.nonEmptyCount > 0)?.path ?? index.roots[0].path)
                    setMode(next)
                  }}>
                    {(['full', 'node', 'range'] as const).map((item) => (
                      <ToggleGroupItem key={item} value={item} disabled={item === 'range' && !index.leaves.length} className="h-auto min-w-0 flex-1 basis-full whitespace-normal py-2 sm:basis-0">
                        {mode === item && <Check className="size-3 shrink-0" />}
                        {t(item === 'full' ? 'home.exportModeFull' : item === 'node' ? 'home.exportModeNode' : 'home.exportModeRange')}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                </FieldSet>

                {mode === 'node' && (
                  <div className="flex min-h-0 flex-col gap-2">
                    {(index.totalNodes > 8 || showContainers) && (
                      <div className="flex min-w-0 items-center gap-1.5">
                        {index.totalNodes > 8 ? (
                          <div className="relative min-w-0 flex-1">
                            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
                            <Input value={searchQuery} disabled={busy} placeholder={t('home.exportSearchPlaceholder')} aria-label={t('home.exportSearchPlaceholder')} className="h-8 pl-8 text-xs" onChange={(e) => setSearchQuery(e.target.value)} />
                          </div>
                        ) : <span className="min-w-0 flex-1 truncate text-xs font-medium text-muted-foreground">{t('bookStructure.manuscript')}</span>}
                        {showContainers && (
                          <TooltipIconButton label={t(allExpanded ? 'common.collapseAll' : 'common.expandAll')} disabled={busy} className="shrink-0" onClick={() => setExpandedPaths(allExpanded ? new Set() : new Set(index.containers.map((d) => d.path)))}>
                            {allExpanded ? <ChevronsDownUp className="size-3.5" /> : <ChevronsUpDown className="size-3.5" />}
                          </TooltipIconButton>
                        )}
                      </div>
                    )}
                    {!visibleRows.length ? (
                      <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">{t('home.exportSearchEmpty')}</div>
                    ) : (
                      <RadioGroup value={selectedNodePath} onValueChange={(v) => { setSelectedNodePath(v); setError('') }} aria-label={t('home.exportModeNode')} className="flex max-h-64 min-w-0 flex-col gap-0.5 overflow-y-auto overflow-x-hidden rounded-md border border-[var(--nova-border)] p-1.5">
                        {visibleRows.map(({ node, hasChildren, expanded, withinSelected }) => {
                          const isSel = selectedNodePath === node.path, radioId = `${idPrefix}-${node.entry}`, indent = 6 + Math.min(node.depth, 6) * 14
                          const rowCls = cn('flex min-w-0 items-center gap-1.5 rounded-md border py-1 pr-2 text-xs transition-colors', isSel ? 'border-[var(--nova-accent)] bg-[var(--nova-active)] text-[var(--nova-text)]' : withinSelected ? 'border-transparent bg-[var(--nova-active)]/40 text-[var(--nova-text)]' : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]')
                          const statTxt = node.nonEmptyCount === 0 ? t('bookStructure.status.empty') : !node.directory ? t('common.words', { count: formatNumber(node.words) }) : t(isSections ? 'bookStructure.sectionCount' : 'common.chapters', { count: node.nonEmptyCount })
                          const radio = <RadioGroupItem id={radioId} value={node.path} disabled={busy} aria-label={node.title} className={RADIO_CLS} />
                          const statEl = <span className="shrink-0 whitespace-nowrap text-[11px] tabular-nums text-[var(--nova-text-faint)]">{statTxt}</span>
                          return hasChildren ? (
                            <div key={node.path} ref={isSel ? scrollSelected : undefined} className={rowCls} style={{ paddingInlineStart: indent }}>
                              <label htmlFor={radioId} className="flex size-6 shrink-0 cursor-pointer items-center justify-center rounded hover:bg-[var(--nova-surface-2)]">{radio}</label>
                              <button type="button" disabled={busy} aria-expanded={expanded} className="flex min-h-0 min-w-0 flex-1 items-center gap-1.5 py-0.5 text-left" title={node.breadcrumb} onClick={() => setExpandedPaths((prev) => { const next = new Set(prev); if (next.has(node.path)) next.delete(node.path); else next.add(node.path); return next })}>
                                {expanded ? <ChevronDown className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" /> : <ChevronRight className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                                <Folder className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                                <span className="min-w-0 flex-1 truncate font-medium text-[var(--nova-text)]">{node.title}</span>{statEl}
                              </button>
                            </div>
                          ) : (
                            <label key={node.path} ref={isSel ? scrollSelected : undefined} htmlFor={radioId} className={cn(rowCls, 'cursor-pointer')} style={{ paddingInlineStart: indent }} title={node.breadcrumb}>
                              <span className="flex size-6 shrink-0 items-center justify-center">{radio}</span>
                              <span className="size-3.5 shrink-0" aria-hidden="true" />
                              {node.directory ? <Folder className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" /> : <FileText className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />}
                              <span className="min-w-0 flex-1 truncate text-[var(--nova-text)]">{node.title}</span>{statEl}
                            </label>
                          )
                        })}
                      </RadioGroup>
                    )}
                  </div>
                )}

                {mode === 'range' && (
                  <div className="flex min-w-0 flex-col gap-3">
                    {showContainers && (
                      <RangeSelect id={`${idPrefix}-container`} label={t('home.exportRangeContainer')} value={containerPath} disabled={busy}
                        options={[{ value: ALL_RANGE_CONTAINER, label: t(isSections ? 'home.exportRangeAllSections' : 'home.exportRangeAllChapters') }, ...index.containers.map((d) => ({ value: d.path, label: d.breadcrumb }))]}
                        onChange={(next) => { setContainerPath(next); const eps = next === ALL_RANGE_CONTAINER ? index.leaves : (index.byPath.get(next)?.children ?? []); setFromPath(eps[0]?.path ?? ''); setToPath(eps.at(-1)?.path ?? ''); setRangeCustomized(true); setError('') }} />
                    )}
                    <div className="grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-2">
                      <RangeSelect id={`${idPrefix}-from`} label={t('home.exportRangeStart')} value={fromPath} disabled={busy || !rangeEndpoints.length} options={endpointOptions} onChange={(v) => updateEndpoint('from', v)} />
                      <RangeSelect id={`${idPrefix}-to`} label={t('home.exportRangeEnd')} value={toPath} disabled={busy || !rangeEndpoints.length} options={endpointOptions} onChange={(v) => updateEndpoint('to', v)} />
                    </div>
                  </div>
                )}

                <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs">
                  {stats.nonEmptyCount > 0 ? (
                    <>
                      <span className="font-medium tabular-nums text-[var(--nova-text)]">
                        {isSections ? t('bookStructure.statsSections', { chapters: formatNumber(stats.nonEmptyCount), words: formatNumber(stats.words) }) : t('home.exportStatsChapters', { count: formatNumber(stats.nonEmptyCount), words: formatNumber(stats.words) })}
                      </span>
                      {stats.emptyCount > 0 && <span className="text-[11px] text-[var(--nova-text-faint)]">{t('home.exportSkippedEmpty', { count: stats.emptyCount })}</span>}
                    </>
                  ) : (
                    <span className="text-[var(--nova-text-faint)]">
                      {index.totalNonEmpty === 0 ? t('home.exportNoChapters') : mode === 'node' && !selectedNodePath ? t('home.exportSelectNodeHint') : t('home.exportNoContentInScope')}
                    </span>
                  )}
                </div>
              </>
            )
          ) : null}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button type="button" disabled={!canExport} onClick={() => void handleExport()}>
            {exporting ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Download data-icon="inline-start" />}
            {t(exporting ? 'home.exporting' : 'home.exportTxt')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

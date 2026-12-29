import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronsDownUp, ChevronsUpDown, Clock3, Columns2, FileClock, FileCode2, PanelLeft, PanelRightClose, PanelRightOpen, RefreshCw, RotateCcw, Rows3, Search, ShieldCheck, Undo2 } from 'lucide-react'
import { toast } from '@/lib/toast'
import { formatDateTime } from '@/i18n'
import { createVersion, getVersionDiff, getVersionRestorePlan, getVersions, getVersionStatus, restoreVersion, versionQueryKeys, type VersionDiffComparison, type VersionEntry, type VersionRestorePlan } from '@/lib/api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Skeleton } from '@/components/ui/skeleton'
import { Spinner } from '@/components/ui/spinner'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { lineDiffStats, type LineDiffStats } from '@/features/changes/diff-stats'
import { CodeDiffSurface, type CodeDiffSurfaceFile } from '@/features/diff/CodeDiffSurface'
import type { DiffFileNavigationItem, DiffLayout } from '@/features/diff/types'
import { useMultiFileDiffNavigation } from '@/features/diff/use-multi-file-diff-navigation'
import { prepareProjectDraftsForRestore, type DesktopQuitFlushResult } from '@/hooks/useAutoSave'
import { RollbackDialog, type RestoreDraftStrategy } from '@/features/versions/components/rollback-dialog'

interface RestoreDialogState { version: VersionEntry; paths?: string[]; plan: VersionRestorePlan | null; draftState: DesktopQuitFlushResult | null; loading: boolean }

const CURRENT_KEY = '__workspace__'
const INITIAL_LIMIT = 30
const MAX_LIMIT = 200
const FOCUS_REFRESH_COOLDOWN_MS = 15_000
const versionFileDiffStatsCache = new WeakMap<object, LineDiffStats>()
const SOURCE_KEYS: Record<string, string> = { timer: 'versions.source.timer', agent: 'versions.source.agent', rollback_backup: 'versions.source.rollbackBackup' }
const DIFF_LAYOUTS = [{ value: 'unified' as const, labelKey: 'versions.diffModeUnified', Icon: Rows3 }, { value: 'split' as const, labelKey: 'versions.diffModeSplit', Icon: Columns2 }]
const sourceKey = (source: VersionEntry['source']) => SOURCE_KEYS[source] ?? 'versions.source.manual'
const formatTime = (value: string) => (value ? formatDateTime(value) || value : '')
const formatBytes = (v: number) => (!Number.isFinite(v) || v <= 0 ? '0 B' : v < 1024 ? `${v} B` : v < 1024 * 1024 ? `${(v / 1024).toFixed(1)} KB` : `${(v / 1024 / 1024).toFixed(1)} MB`)

/** Project-scoped version history with a persistent, responsive diff workspace. */
export function VersionPanel({ embedded = false, projectId, workspace, refreshSignal = 0, visible = true, onWorkspaceChanged }: {
  embedded?: boolean; projectId: string; workspace: string; refreshSignal?: number; visible?: boolean; onWorkspaceChanged?: (paths: string[]) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [error, setError] = useState('')
  const [historyLimit, setHistoryLimit] = useState(INITIAL_LIMIT)
  const [search, setSearch] = useState('')
  const [selectionKey, setSelectionKey] = useState('')
  const [diffMode, setDiffMode] = useState<DiffLayout>('unified')
  const [restoreDialog, setRestoreDialog] = useState<RestoreDialogState | null>(null)
  const restorePlanRequestRef = useRef(0)
  const closeAdaptivePaneRef = useRef<() => void>(() => {})

  const enabled = Boolean(projectId && visible)
  const statusQuery = useQuery({ queryKey: versionQueryKeys.status(projectId), queryFn: () => getVersionStatus(projectId), enabled })
  const historyQuery = useQuery({ queryKey: versionQueryKeys.history(projectId, historyLimit), queryFn: () => getVersions(projectId, historyLimit), enabled, placeholderData: (p) => p })
  const status = statusQuery.data ?? null, versions = historyQuery.data ?? []
  const selectedKey = selectionKey || versions[0]?.id || CURRENT_KEY, currentSelection = selectedKey === CURRENT_KEY
  const targetVersion = currentSelection ? status?.latest ?? null : versions.find((v) => v.id === selectedKey) ?? null
  const comparison: VersionDiffComparison = currentSelection ? 'workspace' : 'parent'

  const summaryQuery = useQuery({ queryKey: [...versionQueryKeys.diff(projectId, targetVersion?.id ?? '', comparison), 'initial'], queryFn: () => getVersionDiff(projectId, targetVersion!.id, undefined, comparison, 'initial'), enabled: Boolean(enabled && targetVersion) })
  const summary = targetVersion ? summaryQuery.data ?? null : null
  const partial = summary?.files_complete === false, diffComparison = summary?.comparison ?? 'parent'
  // Parent comparisons are immutable snapshots; only workspace comparisons need a refresh revision key.
  const summaryRevision = diffComparison === 'workspace' ? summaryQuery.dataUpdatedAt : `${summary?.base_version?.id ?? ''}:${summary?.version.id ?? ''}`
  const contentKey = [...versionQueryKeys.diff(projectId, targetVersion?.id ?? '', diffComparison), summaryRevision]
  const completeQuery = useQuery({ queryKey: [...contentKey, 'complete'], queryFn: () => getVersionDiff(projectId, targetVersion!.id, undefined, diffComparison), enabled: Boolean(visible && targetVersion && partial), staleTime: Infinity })
  const effectiveSummary = partial ? completeQuery.data ?? summary : summary
  const paths = useMemo(() => effectiveSummary?.changes.map((f) => f.path) ?? [], [effectiveSummary])
  const navigation = useMultiFileDiffNavigation({ identity: `${targetVersion?.id ?? 'empty'}:${diffComparison}`, paths })
  const activePath = navigation.activePath || paths[0] || ''
  const missingActiveFile = effectiveSummary?.files_complete === false && !effectiveSummary.files?.some((f) => f.path === activePath)
  const selectedQuery = useQuery({ queryKey: [...contentKey, activePath], queryFn: () => getVersionDiff(projectId, targetVersion!.id, activePath, diffComparison), enabled: Boolean(visible && targetVersion && activePath && missingActiveFile), staleTime: Infinity })
  const selectedDetail = missingActiveFile ? selectedQuery.data : undefined

  const invalidate = useCallback(() => queryClient.invalidateQueries({ queryKey: versionQueryKeys.all }), [queryClient])
  const refresh = useCallback(() => { if (enabled) void invalidate() }, [enabled, invalidate])
  const refreshSignalRef = useRef({ lastApplied: refreshSignal, pending: false })
  const lastFocusRefreshRef = useRef(0)
  useEffect(() => { setHistoryLimit(INITIAL_LIMIT); setSearch(''); setSelectionKey(''); setError('') }, [projectId])
  useEffect(() => { const err = completeQuery.error || selectedQuery.error; if (err) console.error('[versions] loading comparison content failed', { projectId, versionId: targetVersion?.id, error: err }) }, [completeQuery.error, selectedQuery.error, projectId, targetVersion?.id])
  useEffect(() => {
    if (refreshSignal !== refreshSignalRef.current.lastApplied) {
      refreshSignalRef.current.lastApplied = refreshSignal
      refreshSignalRef.current.pending = true
    }
    if (enabled && refreshSignalRef.current.pending) {
      refreshSignalRef.current.pending = false
      void invalidate()
    }
  }, [enabled, invalidate, refreshSignal])
  useEffect(() => {
    if (!visible) return
    const onFocus = () => {
      const now = Date.now()
      if (now - lastFocusRefreshRef.current < FOCUS_REFRESH_COOLDOWN_MS) return
      lastFocusRefreshRef.current = now
      refresh()
    }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [refresh, visible])

  const showError = (cause: unknown, fallback: string) => { const msg = cause instanceof Error ? cause.message : fallback; setError(msg); toast.error(msg) }
  const closeRestoreDialog = () => { restorePlanRequestRef.current += 1; setRestoreDialog(null) }
  const openRestoreDialog = async (version: VersionEntry, pathsToRestore?: string[]) => {
    const reqID = ++restorePlanRequestRef.current
    setRestoreDialog({ version, paths: pathsToRestore, plan: null, draftState: null, loading: true })
    try {
      // Flush pending auto-saved drafts before computing the restore plan so the
      // plan and pre-restore backup reflect the user's latest edits.
      const draftState = await prepareProjectDraftsForRestore(projectId, pathsToRestore, 'auto')
      if (restorePlanRequestRef.current !== reqID) return
      const plan = await getVersionRestorePlan(projectId, version.id, pathsToRestore)
      if (restorePlanRequestRef.current === reqID) { setRestoreDialog({ version, paths: pathsToRestore, plan, draftState, loading: false }); setError('') }
    } catch (cause) { if (restorePlanRequestRef.current === reqID) { closeRestoreDialog(); showError(cause, t('versions.restorePlanFailed')) } }
  }

  const createMutation = useMutation({
    mutationFn: async () => {
      const prep = await prepareProjectDraftsForRestore(projectId, undefined, 'auto')
      if (prep.status === 'conflict' || prep.status === 'failed') {
        throw new Error(t('versions.createDraftsBlocked', { files: prep.items.join(', ') }))
      }
      return createVersion(projectId)
    },
    onSuccess: async (res) => { setError(''); setSelectionKey(''); toast.success(t('versions.saved', { message: res.version?.message || res.message })); await invalidate() },
    onError: (cause) => showError(cause, t('versions.createFailed')),
  })
  const restoreMutation = useMutation({
    mutationFn: async ({ id, paths: targetPaths, strategy }: { id: string; paths?: string[]; strategy?: RestoreDraftStrategy }) => {
      const mode = strategy === 'save' ? 'force' : strategy === 'discard' ? 'discard' : 'auto'
      const draftState = await prepareProjectDraftsForRestore(projectId, targetPaths, mode)
      if (draftState.dirtyCount > 0) {
        setRestoreDialog((cur) => (cur ? { ...cur, draftState } : cur))
        return null
      }
      return restoreVersion(projectId, id, targetPaths)
    },
    onSuccess: async (res) => {
      if (!res) return
      closeRestoreDialog(); setError(''); toast.success(t('versions.restoreSuccess'))
      if (res.restored_paths.length > 0) await onWorkspaceChanged?.(res.restored_paths)
      await invalidate()
    },
    onError: (cause) => showError(cause, t('versions.restoreFailed')),
  })

  const filteredGroups = useMemo(() => {
    const kw = search.trim().toLocaleLowerCase()
    const list = kw ? versions.filter((v) => `${v.message} ${v.id} ${t(sourceKey(v.source))}`.toLocaleLowerCase().includes(kw)) : versions
    return list.reduce<Array<{ date: string; versions: VersionEntry[] }>>((groups, v) => {
      const date = v.created_at.slice(0, 10) || t('versions.unknownDate')
      if (groups.at(-1)?.date === date) groups.at(-1)!.versions.push(v); else groups.push({ date, versions: [v] })
      return groups
    }, [])
  }, [search, t, versions])

  const readFailed = selectedQuery.isError || completeQuery.isError
  const { surfaceFiles, navigatorFiles, diffTotals } = useMemo(() => {
    if (!effectiveSummary) return { surfaceFiles: [] as CodeDiffSurfaceFile[], navigatorFiles: [] as DiffFileNavigationItem[], diffTotals: { additions: 0, deletions: 0 } }
    const loaded = new Map(effectiveSummary.files?.map((f) => [f.path, f]))
    if (selectedDetail?.path) { const ch = effectiveSummary.changes.find((f) => f.path === selectedDetail.path); if (ch) loaded.set(selectedDetail.path, { ...selectedDetail, path: selectedDetail.path, status: ch.status }) }
    const baseRevision = `${effectiveSummary.base_version?.id ?? effectiveSummary.version.id}:base:${summaryRevision}`
    const revision = `${effectiveSummary.comparison === 'workspace' ? 'workspace' : effectiveSummary.version.id}:target:${summaryRevision}`
    const nextSurface: CodeDiffSurfaceFile[] = [], nextNav: DiffFileNavigationItem[] = [], totals = { additions: 0, deletions: 0 }
    for (const change of effectiveSummary.changes) {
      const file = loaded.get(change.path), before = file?.original ?? '', after = file?.modified ?? ''
      let stats: LineDiffStats = { additions: 0, deletions: 0 }
      if (file && !file.binary && file.text) {
        const cachedStats = versionFileDiffStatsCache.get(file)
        if (cachedStats) stats = cachedStats
        else { stats = lineDiffStats(before, after); versionFileDiffStatsCache.set(file, stats) }
      }
      totals.additions += stats.additions; totals.deletions += stats.deletions
      nextSurface.push({
        path: change.path, before_content: before, after_content: after, base_revision: baseRevision, revision,
        before_exists: file ? file.missing_in_original !== true : true, after_exists: file ? file.missing_in_modified !== true : true, binary: file?.binary ?? false,
        unavailableContent: !file ? t(readFailed ? 'versions.diffReadFailed' : 'common.loading') : file.binary ? t('versions.fileBinary') : !file.text ? t('versions.diffReadFailed') : undefined,
      })
      nextNav.push({ path: change.path, kind: change.status === 'added' ? 'added' : change.status === 'deleted' ? 'deleted' : 'modified', ...stats })
    }
    return { surfaceFiles: nextSurface, navigatorFiles: nextNav, diffTotals: totals }
  }, [effectiveSummary, readFailed, selectedDetail, summaryRevision, t])

  const queryError = statusQuery.error || historyQuery.error || summaryQuery.error
  const visibleError = error || (queryError instanceof Error ? queryError.message : '')
  const operationLoading = createMutation.isPending || restoreMutation.isPending || Boolean(restoreDialog?.loading)
  const refreshing = statusQuery.isFetching || historyQuery.isFetching || summaryQuery.isFetching
  const incomplete = effectiveSummary?.files_complete === false
  const selectKey = (key: string) => { setSelectionKey(key); closeAdaptivePaneRef.current() }
  const CollapseIcon = navigation.allDiffsCollapsed ? ChevronsUpDown : ChevronsDownUp
  const NavigatorIcon = navigation.navigatorVisible ? PanelRightClose : PanelRightOpen

  const sidebar = (
    <aside className="flex h-full min-h-0 w-full flex-col bg-background text-foreground">
      <div className="shrink-0 space-y-3 border-b px-3 py-3">
        <div className="flex min-w-0 items-center gap-2">
          <div className="min-w-0 flex-1">
            <div className="truncate text-sm font-semibold">{t('versions.title')}</div>
            <div className="truncate text-[11px] text-muted-foreground">{workspace.split('/').filter(Boolean).pop() || workspace}</div>
          </div>
          <Button type="button" variant="ghost" size="icon-sm" aria-label={t('versions.refresh')} onClick={refresh} disabled={operationLoading || refreshing}><RefreshCw className={refreshing ? 'animate-spin' : ''} /></Button>
          <Button type="button" size="sm" onClick={() => createMutation.mutate()} disabled={operationLoading || !status}>{operationLoading ? <Spinner /> : <ShieldCheck />}{t('versions.saveCurrent')}</Button>
        </div>
        <button type="button" onClick={() => selectKey(CURRENT_KEY)} className={`flex w-full min-w-0 items-center gap-2 rounded-lg border px-2.5 py-2 text-left transition-colors hover:bg-muted ${currentSelection ? 'border-foreground/15 bg-muted' : 'border-border bg-background'}`}>
          <span className={`size-2 shrink-0 rounded-full ${status?.clean ? 'bg-emerald-500' : 'bg-amber-500'}`} />
          <span className="min-w-0 flex-1"><span className="block truncate text-xs font-medium">{t('versions.currentChanges')}</span><span className="block truncate text-[10px] text-muted-foreground">{t(statusQuery.isLoading ? 'versions.loadingStatus' : status?.has_versions ? 'versions.currentComparedWithLatest' : 'versions.firstVersionHint')}</span></span>
          <Badge variant="secondary" className="h-5 px-1.5 text-[10px] tabular-nums">{status?.changes.length ?? 0}</Badge>
        </button>
        <InputGroup><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput value={search} onChange={(e) => setSearch(e.target.value)} placeholder={t('versions.historySearchPlaceholder')} aria-label={t('versions.historySearchPlaceholder')} /></InputGroup>
        {visibleError && <InlineErrorNotice message={visibleError} />}
      </div>
      <section className="flex min-h-[180px] flex-1 flex-col">
        <div className="flex h-9 shrink-0 items-center gap-2 px-3 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground"><Clock3 className="size-3.5" /><span>{t('versions.history')}</span><span className="ml-auto tabular-nums">{versions.length}</span></div>
        <ScrollArea className="min-h-0 flex-1 px-2">
          {historyQuery.isFetching && versions.length === 0 ? (
            <div className="space-y-2 px-1 py-2">{Array.from({ length: 5 }, (_, i) => <Skeleton key={i} className="h-12 w-full" />)}</div>
          ) : filteredGroups.length === 0 ? (
            <Empty className="min-h-40 border-0 px-4 py-6"><EmptyHeader><EmptyMedia variant="icon"><FileClock /></EmptyMedia><EmptyTitle>{t(search ? 'versions.noSearchResults' : 'versions.historyEmpty')}</EmptyTitle><EmptyDescription>{t(search ? 'versions.tryAnotherSearch' : 'versions.firstVersionHint')}</EmptyDescription></EmptyHeader></Empty>
          ) : (
            <div className="space-y-3 pb-2">
              {filteredGroups.map((group) => (
                <div key={group.date}>
                  <div className="sticky top-0 z-10 bg-background/95 px-1 py-1 text-[10px] font-medium text-muted-foreground backdrop-blur">{group.date}</div>
                  <div className="space-y-0.5">
                    {group.versions.map((v) => {
                      const selected = selectedKey === v.id
                      return (
                        <button type="button" key={v.id} onClick={() => selectKey(v.id)} className={`group flex w-full min-w-0 items-start gap-2 rounded-lg border px-2 py-2 text-left transition-colors hover:bg-muted ${selected ? 'border-ring/50 bg-muted text-foreground' : 'border-transparent text-muted-foreground'}`}>
                          <span className={`mt-1.5 size-1.5 shrink-0 rounded-full ${selected ? 'bg-foreground' : 'bg-border group-hover:bg-muted-foreground'}`} />
                          <span className="min-w-0 flex-1"><span className="block truncate text-xs font-medium text-foreground">{v.message || t('versions.emptyMessage')}</span><span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[10px]"><span className="truncate">{formatTime(v.created_at)}</span><span aria-hidden="true">·</span><span className="truncate">{t(sourceKey(v.source))}</span></span></span>
                          <span className="shrink-0 text-[10px] tabular-nums text-muted-foreground">{v.changed_paths?.length ?? 0}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              ))}
              {versions.length === historyLimit && historyLimit < MAX_LIMIT && !search && <Button type="button" variant="ghost" size="sm" className="w-full text-muted-foreground" onClick={() => setHistoryLimit((n) => Math.min(n + INITIAL_LIMIT, MAX_LIMIT))} disabled={historyQuery.isFetching}>{historyQuery.isFetching && <Spinner />}{t('versions.loadMoreHistory')}</Button>}
            </div>
          )}
        </ScrollArea>
      </section>
    </aside>
  )

  return (
    <div className="flex h-full min-h-0 flex-col bg-background text-foreground">
      <div className="hidden h-9 shrink-0 items-center border-b px-3 lg:flex">
        <span className="text-xs font-semibold">{t('versions.title')}</span>
        <TooltipIconButton label={t('versions.refresh')} className="ml-auto" onClick={refresh} disabled={operationLoading || refreshing}><RefreshCw className={refreshing ? 'animate-spin' : ''} /></TooltipIconButton>
      </div>
      <ResourceWorkspace
        title={t('versions.title')} embedded={embedded} className="min-h-0 flex-1" collapseAt={1080} mobilePaneScope="surface"
        left={{ id: 'version-history', title: t('versions.history'), side: 'left', content: sidebar, desktopClassName: 'border-r bg-background', mobileClassName: 'bg-background' }}
        leftResize={{ layoutKey: 'denova:versions:history-layout', label: t('versions.resizeHistorySidebar'), defaultSize: '340px', minSize: '280px', maxSize: '46%', mainMinSize: '420px' }}
      >
        {(controls) => {
          closeAdaptivePaneRef.current = controls.closePane
          return (
            <main className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
              <header className="shrink-0 border-b border-[var(--nova-border)] bg-[var(--nova-surface)]">
                <div className="flex min-h-12 flex-wrap items-center gap-1.5 px-2.5 py-1.5 sm:px-3">
                  {controls.isMobile && <Button type="button" variant="outline" size="icon-sm" className="max-lg:hidden" onClick={controls.openLeft} aria-label={t('versions.openHistorySidebar')}><PanelLeft /></Button>}
                  <div className="min-w-40 flex-1">
                    <div className="flex min-w-0 items-center gap-2">
                      <h2 className="truncate text-sm font-semibold">{currentSelection ? t('versions.currentChanges') : targetVersion?.message || t('versions.emptyMessage')}</h2>
                      {targetVersion && <Badge variant="secondary" className="max-w-32 truncate text-[10px]">{t(sourceKey(targetVersion.source))}</Badge>}
                    </div>
                    <p className="mt-0.5 truncate text-[11px] text-[var(--nova-text-faint)]">{currentSelection ? t('versions.currentComparedWithLatest') : targetVersion ? `${formatTime(targetVersion.created_at)} · ${targetVersion.id.slice(0, 8)}` : t('versions.firstVersionHint')}</p>
                  </div>
                  <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)]">{t('changes.filesChanged', { count: surfaceFiles.length })}</span>
                  <span className="font-mono text-[10px] tabular-nums text-[var(--nova-success)]">{incomplete ? '…' : `+${diffTotals.additions}`}</span>
                  <span className="font-mono text-[10px] tabular-nums text-[var(--nova-danger)]">{incomplete ? '…' : `−${diffTotals.deletions}`}</span>
                  <Badge variant="outline" className="hidden text-[10px] lg:inline-flex">{t('versions.diffReadOnly')}</Badge>
                  <div role="group" aria-label={t('versions.diffLayout')} className="flex h-7 items-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-bg)] p-0.5">
                    {DIFF_LAYOUTS.map(({ value, labelKey, Icon }) => (
                      <button key={value} type="button" data-version-layout={value} aria-pressed={diffMode === value} onClick={() => setDiffMode(value)} className={`flex h-6 items-center gap-1 rounded px-2 text-[10px] ${diffMode === value ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]'}`}><Icon className="size-3" />{t(labelKey)}</button>
                    ))}
                  </div>
                  <Button type="button" size="icon-xs" variant="ghost" disabled={surfaceFiles.length === 0} onClick={navigation.toggleAllDiffs} aria-label={t(navigation.allDiffsCollapsed ? 'changes.expandAllDiffs' : 'changes.collapseAllDiffs')}><CollapseIcon /></Button>
                  <Button type="button" size="icon-xs" variant="ghost" onClick={() => navigation.setNavigatorVisible((v) => !v)} aria-pressed={navigation.navigatorVisible} aria-label={t(navigation.navigatorVisible ? 'changes.hideFileNavigator' : 'changes.showFileNavigator')}><NavigatorIcon /></Button>
                  {targetVersion && !currentSelection && <Button type="button" variant="outline" size="sm" onClick={() => void openRestoreDialog(targetVersion)} disabled={operationLoading} aria-label={t('versions.restoreVersion')} className="border-destructive/50 px-2 text-destructive hover:bg-destructive/10 hover:text-destructive sm:px-3"><RotateCcw /><span className="hidden sm:inline">{t('versions.restoreVersion')}</span></Button>}
                </div>
              </header>
              {partial && completeQuery.isError && <div className="flex items-center gap-2 px-3 py-2"><InlineErrorNotice className="flex-1" message={t('versions.diffReadFailed')} /><Button size="sm" variant="outline" onClick={() => void completeQuery.refetch()}>{t('common.retry')}</Button></div>}
              <CodeDiffSurface
                singleFile={incomplete} files={summaryQuery.isLoading ? [] : surfaceFiles} navigatorFiles={summaryQuery.isLoading ? [] : navigatorFiles}
                navigation={navigation} layout={diffMode} ariaLabel={t('versions.diffLayout')}
                empty={summaryQuery.isLoading
                  ? <div className="h-full space-y-3 p-5"><Skeleton className="h-5 w-2/5" /><Skeleton className="h-[calc(100%-2rem)] w-full" /></div>
                  : <Empty className="h-full rounded-none border-0"><EmptyHeader><EmptyMedia variant="icon"><FileCode2 /></EmptyMedia><EmptyTitle>{t(targetVersion ? 'versions.noComparableFiles' : 'versions.historyEmpty')}</EmptyTitle><EmptyDescription>{t(targetVersion ? 'versions.selectAnotherVersion' : 'versions.firstVersionHint')}</EmptyDescription></EmptyHeader></Empty>}
                renderHeaderAction={(file) => targetVersion ? <Button type="button" size="icon-xs" variant="ghost" disabled={operationLoading} onClick={() => void openRestoreDialog(targetVersion, [file.path])} aria-label={t('versions.restoreFile')}><Undo2 /></Button> : null}
              />
              {targetVersion && (
                <footer className="flex h-8 shrink-0 items-center justify-between gap-3 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 text-[10px] text-[var(--nova-text-faint)]">
                  <span className="truncate">{t('versions.filesBytes', { files: targetVersion.file_count, bytes: formatBytes(targetVersion.total_bytes) })}</span>
                  <span className="shrink-0">{t('versions.diffReadOnly')}</span>
                </footer>
              )}
            </main>
          )
        }}
      </ResourceWorkspace>
      <RollbackDialog open={Boolean(restoreDialog)} version={restoreDialog?.version ?? null} plan={restoreDialog?.plan ?? null} draftState={restoreDialog?.draftState ?? null} loading={restoreMutation.isPending} planLoading={Boolean(restoreDialog?.loading)} onOpenChange={(open) => { if (!open) closeRestoreDialog() }} onRollback={(v, strategy) => restoreMutation.mutate({ id: v.id, paths: restoreDialog?.paths, strategy })} />
    </div>
  )
}

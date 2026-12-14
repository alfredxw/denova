import { useCallback, useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { createPortal } from 'react-dom'
import { ChevronDown, ChevronsDownUp, ChevronsUpDown, Eye, FileCode2, Layers, PanelRightClose, PanelRightOpen, Plus, RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { ContextCopyButton } from '@/components/Chat/ContextCopyButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { LoadingState } from '@/components/common/LoadingState'
import { ThemedMarkdownRenderer } from '@/components/common/MarkdownRenderer'
import { ScrollToTopButton } from '@/components/common/ScrollToTopButton'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { resolvePanelInitialSize, usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { CollapsibleTrigger } from '@/components/ui/collapsible'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useAutoSave } from '@/hooks/useAutoSave'
import { updateProjectLoreItem, type LoreItem } from '@/lib/api'
import { getLoreIndex, previewLoreIndex, updateLoreIndex } from '@/lib/api-client/lore'
import type { LoreIndexGroup, LoreIndexGuide, LoreIndexPreview as Preview, LoreIndexSnapshot } from '@/lib/api-client/types'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { randomUUID } from '@/lib/uuid'
import { LoreIndexAutomaticSection, LoreIndexDisclosure, LoreIndexSection, type LoreIndexItemAction } from './LoreIndexControls'
import { loreIndexKey, useLoreIndex } from './LoreIndexMemberships'
import { LoreIndexSortArea, mergeIndexOrder, orderIndexEntries } from './LoreIndexSorting'
import { LoreMarkdownEditor } from './LoreMarkdownEditor'
import { notifyLoreUpdated } from './events'
import { useLoreCategories } from './use-lore-categories'
import { loreAutosaveDraft, loreAutosavePayload } from './use-lore-workspace'

export const LORE_INDEX_ID = '__lore_index__'

interface IndexDraft { id: string; updated_at: string; guide: LoreIndexGuide }
const toDraft = (snapshot: LoreIndexSnapshot): IndexDraft => ({ id: 'index', updated_at: snapshot.revision, guide: snapshot.guide })

function useLoreIndexDocument(projectId: string) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const query = useLoreIndex(projectId)
  const [draft, setDraft] = useState<IndexDraft | null>(null)
  const [baseline, setBaseline] = useState<IndexDraft | null>(null)
  const current = useRef(draft); current.current = draft
  const base = useRef(baseline); base.current = baseline
  const groups = draft?.guide.groups ?? []
  const valid = groups.every(g => g.name.trim()) && new Set(groups.map(g => g.name.trim().toLowerCase())).size === groups.length
  const reportError = useCallback((error: unknown) => {
    console.error('[lore-index] save failed', { projectId, error })
    toast.error(error instanceof Error ? error.message : t('editor.saveFailed'))
  }, [projectId, t])

  const autosave = useAutoSave<IndexDraft, { guide: LoreIndexGuide }, IndexDraft>({
    draft, baseline, active: Boolean(draft), valid, scopeKey: projectId,
    makePayload: value => ({ guide: value.guide }),
    signature: value => JSON.stringify(value.guide),
    save: async (_id, payload, revision) => toDraft(await updateLoreIndex(projectId, payload.guide, revision ?? '')),
    baselineFromSaved: saved => saved,
    rebase: {
      kind: 'json', resource: 'lore_index', scope: projectId,
      loadLatest: async () => { const latest = toDraft(await getLoreIndex(projectId)); return { value: latest, revision: latest.updated_at } },
    },
    onSaved: (saved, _mode, submitted) => {
      const next = rebaseJSONValue(submitted, current.current ?? submitted, saved)
      current.current = next; base.current = saved; setDraft(next); setBaseline(saved)
      client.setQueryData(loreIndexKey(projectId), { guide: saved.guide, revision: saved.updated_at })
      notifyLoreUpdated({ projectId, source: 'lore-index' })
    },
    onAutoSaveError: reportError,
  })

  useEffect(() => {
    if (!query.data) return
    const canonical = toDraft(query.data)
    if (base.current?.updated_at === canonical.updated_at) return
    let cancelled = false
    const reconcile = async () => {
      const previous = base.current, local = current.current
      let guide = previous && local ? await rebaseJSONWithRecovery({
        resource: 'lore_index', scope: projectId, id: 'index',
        baseline: { revision: previous.updated_at, value: previous.guide },
        local: { revision: local.updated_at, value: local.guide },
        external: { revision: canonical.updated_at, value: canonical.guide },
      }) : canonical.guide
      if (cancelled) return
      if (local && current.current && current.current !== local) guide = rebaseJSONValue(local.guide, current.current.guide, guide)
      const next = { ...canonical, guide }
      current.current = next; base.current = canonical; setDraft(next); setBaseline(canonical)
    }
    void reconcile().catch(reportError)
    return () => { cancelled = true }
  }, [projectId, query.data, reportError])

  const flush = useCallback(async () => {
    if (!current.current) return !query.isError
    if (!valid) { toast.error(t('lore.index.invalid')); return false }
    try { await autosave.saveNow('manual'); return true } catch (error) { reportError(error); return false }
  }, [autosave.saveNow, query.isError, reportError, t, valid])

  return {
    ...query, guide: draft?.guide, valid, status: autosave.status, saveError: autosave.error, flush,
    setGuide: (guide: LoreIndexGuide) => setDraft(prev => prev ? { ...prev, guide } : prev),
  }
}

function useLoreIndexPreview(projectId: string, guide: LoreIndexGuide | undefined, items: LoreItem[], revision: string | undefined) {
  const [preview, setPreview] = useState<Preview | null>(null)
  const [pending, setPending] = useState(true)
  const [error, setError] = useState(false)
  useEffect(() => {
    if (!guide) return
    let cancelled = false
    setPending(true)
    const timer = setTimeout(() => {
      void previewLoreIndex(projectId, guide)
        .then(result => { if (!cancelled) { setPreview(result); setError(false) } })
        .catch(cause => { if (!cancelled) { console.error('[lore-index] live preview failed', { projectId, cause }); setError(true) } })
        .finally(() => { if (!cancelled) setPending(false) })
    }, 200)
    return () => { cancelled = true; clearTimeout(timer) }
  }, [projectId, guide, items, revision])
  return { preview, pending, error }
}

/** Grouped index editor with an always-running preview. */
export function LoreIndexDocument({ projectId, items, headerActionsTarget, onSelect, onChanged, onFlushHandlerChange }: {
  projectId: string; items: LoreItem[]; headerActionsTarget: HTMLDivElement | null
  onSelect: (id: string) => void; onChanged: (item: LoreItem) => void; onFlushHandlerChange: (handler: (() => Promise<boolean>) | null) => void
}) {
  const { t, i18n } = useTranslation()
  const document = useLoreIndexDocument(projectId)
  const { sections } = useLoreCategories(projectId)
  const [mode, setMode] = useState<'rich' | 'source'>('rich')
  const [pane, setPane] = useState('document')
  const [previewVisible, setPreviewVisible] = useState(true)
  const [previewFormat, setPreviewFormat] = useState('read')
  const [compact, setCompact] = useState(false)
  const [expandedGroups, setExpandedGroups] = useState<Set<string>>(new Set())
  const panelLayout = usePersistedPanelLayout({ storageKey: 'denova:lore-index:layout', panelIds: ['lore-index-editor-pane', 'lore-index-preview-pane'] })
  const [wideLayout, setWideLayout] = useState(panelLayout.defaultLayout)
  const containerRef = useCallback((node: HTMLDivElement | null) => {
    if (!node) return
    const update = (w: number) => { if (w > 0) setCompact(w < 768) }
    update(node.clientWidth)
    let frame = 0
    const observer = new ResizeObserver(([entry]) => { cancelAnimationFrame(frame); frame = requestAnimationFrame(() => update(entry.contentRect.width)) })
    observer.observe(node)
    return () => { observer.disconnect(); cancelAnimationFrame(frame) }
  }, [])
  const [removeGroup, setRemoveGroup] = useState<LoreIndexGroup | null>(null)
  const [busy, setBusy] = useState(false)
  const editor = useRef<HTMLDivElement>(null)
  const previewScrollRef = useRef<HTMLDivElement>(null)
  const guide = document.guide
  const live = useLoreIndexPreview(projectId, guide, items, document.data?.revision)

  useEffect(() => { onFlushHandlerChange(document.flush); return () => onFlushHandlerChange(null) }, [document.flush, onFlushHandlerChange])
  const openReference = useCallback((name: string) => {
    const item = items.find(i => i.name.toLowerCase() === name.toLowerCase())
    if (item) onSelect(item.id)
  }, [items, onSelect])

  if (!guide) {
    return document.isError
      ? <div className="flex flex-col gap-3 p-6"><InlineErrorNotice message={t('lore.index.loadFailed')} /><Button onClick={() => void document.refetch()}>{t('common.retry')}</Button></div>
      : <LoadingState label={t('common.loading')} className="h-full" />
  }

  const changeGroup = (id: string, patch: Partial<LoreIndexGroup>) => document.setGuide({ ...guide, groups: guide.groups.map(g => g.id === id ? { ...g, ...patch } : g) })
  const reorderItems = (key: string, ids: string[]) => {
    document.setGuide({ ...guide, item_order: { ...guide.item_order, [key]: mergeIndexOrder(guide.item_order?.[key], ids) } })
    console.info('[lore-index] item order changed', { projectId, group: key, items: ids.length })
  }
  const addGroup = () => {
    let suffix = guide.groups.length + 1
    let name = t('lore.index.newSection', { number: suffix })
    while (guide.groups.some(g => g.name === name)) name = t('lore.index.newSection', { number: ++suffix })
    const id = randomUUID()
    document.setGuide({ ...guide, groups: [...guide.groups, { id, name, purpose: '', body_markdown: '', default_detail: 'name' }] })
    setExpandedGroups(cur => new Set(cur).add(`custom:${id}`))
    setPane('document')
    requestAnimationFrame(() => Array.from(editor.current?.querySelectorAll('[data-testid="lore-index-section"]') ?? []).at(-1)?.scrollIntoView({ block: 'nearest' }))
  }
  const updateItems = async (entries: LoreItem[], action: LoreIndexItemAction): Promise<string[]> => {
    setBusy(true)
    const savedIDs: string[] = []
    try {
      if (!(await document.flush())) return savedIDs
      for (const item of entries) {
        try {
          const payload = loreAutosavePayload(loreAutosaveDraft(item))
          if (action.kind === 'load-mode') payload.load_mode = action.value
          else if (action.kind === 'enabled') payload.enabled = action.value
          else if (action.kind === 'link') {
            if (item.index_memberships?.some(m => m.group_id === action.groupID)) { savedIDs.push(item.id); continue }
            payload.index_memberships = [...(item.index_memberships ?? []), { group_id: action.groupID, detail: 'inherit' }]
          } else {
            const memberships = (item.index_memberships ?? []).filter(m => m.group_id !== action.groupID)
            if (action.detail !== 'remove') memberships.push({ group_id: action.groupID, detail: action.detail })
            payload.index_memberships = memberships
          }
          const saved = await updateProjectLoreItem(projectId, item.id, payload, item.updated_at)
          onChanged(saved); savedIDs.push(saved.id)
        } catch (error) {
          console.error('[lore-index] item update failed', { projectId, itemID: item.id, action, error })
          if (entries.length === 1) toast.error(t('editor.saveFailed'))
        }
      }
      if (entries.length > 1 && savedIDs.length < entries.length) toast.error(t('lore.index.updateFailedCount', { count: entries.length - savedIDs.length }))
      if (savedIDs.length) { console.info('[lore-index] items updated', { projectId, action, saved: savedIDs.length, total: entries.length }); notifyLoreUpdated({ projectId, source: 'lore-index' }) }
      return savedIDs
    } finally { setBusy(false) }
  }

  const groups = orderIndexEntries([
    ...guide.groups.map(group => ({ key: `custom:${group.id}`, kind: 'custom' as const, group })),
    ...(live.preview?.automatic_groups ?? []).map(group => ({ key: `automatic:${group.key}`, kind: 'automatic' as const, group })),
  ], guide.group_order, entry => entry.key)
  const allExpanded = groups.length > 0 && groups.every(g => expandedGroups.has(g.key))
  const changeExpanded = (key: string, open: boolean) => setExpandedGroups(cur => { const next = new Set(cur); if (open) next.add(key); else next.delete(key); return next })
  const itemsByID = new Map(items.map(item => [item.id, item]))
  const groupItems = (key: string, ids: string[]) => orderIndexEntries(ids.flatMap(id => { const item = itemsByID.get(id); return item ? [item] : [] }), guide.item_order?.[key], i => i.id)
  const previewOpen = compact ? pane === 'preview' : previewVisible
  const markdown = live.preview?.markdown ?? ''
  const previewFailed = live.error || live.preview?.over_budget
  const tokenEstimate = live.preview ? t('lore.index.estimatedTokens', { value: new Intl.NumberFormat(i18n.language).format(live.preview.token_estimate) }) : ''

  return (
    <div ref={containerRef} className="@container flex h-full min-h-0 min-w-0 flex-col bg-background" data-testid="lore-index-document">
      {headerActionsTarget && createPortal(<>
        <AutosaveStatusIndicator status={document.status} error={document.saveError} showSavedLabel={false} onRetry={() => void document.flush()} />
        <Button variant="ghost" size="icon-sm" aria-label={t(previewOpen ? 'lore.index.hidePreview' : 'lore.index.showPreview')}
          title={t(previewOpen ? 'lore.index.hidePreview' : 'lore.index.showPreview')} aria-expanded={previewOpen} aria-controls="lore-index-preview-pane"
          onClick={() => compact ? setPane(previewOpen ? 'document' : 'preview') : setPreviewVisible(v => !v)}>
          {previewOpen ? <PanelRightClose /> : <PanelRightOpen />}
        </Button>
      </>, headerActionsTarget)}
      <PanelMotionGroup orientation="horizontal" disabled={compact} motionSuspended={compact} defaultLayout={panelLayout.defaultLayout}
        onLayoutChanged={layout => { if (!compact && previewVisible && panelLayout.persistUserLayout(layout)) setWideLayout(layout) }} className="relative min-h-0 min-w-0 flex-1">
        <CollapsibleResizablePanel id="lore-index-editor-pane" visible={!compact || pane === 'document'} side="left"
          minSize={compact ? (pane === 'document' ? '100%' : '0px') : '320px'} restorationKey={compact ? 'compact' : 'wide'}
          initialExpandSize={compact ? '100%' : resolvePanelInitialSize(wideLayout, 'lore-index-editor-pane', '52%')}>
          <div className="relative h-full min-h-0 min-w-0">
            <div ref={editor} className="h-full min-h-0 min-w-0 overflow-y-auto" data-testid="lore-index-editor">
              <article className="mx-auto flex w-full min-w-0 max-w-4xl flex-col gap-5 p-3 @3xl:p-4">
                {!document.valid && <InlineErrorNotice message={t('lore.index.invalid')} />}
                <LoreIndexDisclosure defaultOpen={Boolean(guide.intro_markdown.trim())} className="min-w-0 rounded-lg border" contentClassName="border-t p-3" header={
                  <div className="flex min-w-0 flex-wrap items-center gap-2 p-2">
                    <CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="h-auto min-h-8 min-w-0 flex-1 justify-start py-1 data-[state=closed]:[&>svg]:-rotate-90"><ChevronDown className="transition-transform" />{t('lore.index.intro')}</Button></CollapsibleTrigger>
                    <ToggleGroup type="single" value={mode} onValueChange={v => { if (v) setMode(v as typeof mode) }} aria-label={t('lore.index.editMode')}>
                      <ToggleGroupItem value="rich">{t('lore.index.rich')}</ToggleGroupItem><ToggleGroupItem value="source">{t('lore.index.source')}</ToggleGroupItem>
                    </ToggleGroup>
                  </div>
                }>
                  <p className="mb-2 text-xs leading-relaxed text-muted-foreground">{t('lore.index.introHint')}</p>
                  <LoreMarkdownEditor projectId={projectId} items={items} onOpenReference={openReference} value={guide.intro_markdown} onChange={intro_markdown => document.setGuide({ ...guide, intro_markdown })} mode={mode} aria-label={t('lore.index.intro')} className="rounded-md border px-3 py-2 [&_.tiptap]:min-h-16!" onSaveShortcut={() => void document.flush()} />
                </LoreIndexDisclosure>
                <section className="flex min-w-0 flex-col gap-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2"><Layers className="size-4 text-muted-foreground" /><h2 className="text-sm font-medium">{t('lore.index.groups')}</h2><Badge variant="secondary">{groups.length}</Badge></div>
                    <div className="ml-auto flex items-center gap-1">
                      {groups.length > 0 && <Button type="button" variant="outline" size="sm" onClick={() => setExpandedGroups(new Set(allExpanded ? [] : groups.map(g => g.key)))}>
                        {allExpanded ? <ChevronsDownUp data-icon="inline-start" /> : <ChevronsUpDown data-icon="inline-start" />}
                        {t(allExpanded ? 'lore.index.collapseAll' : 'lore.index.expandAll')}
                      </Button>}
                      <Button size="sm" aria-label={t('lore.index.addSection')} title={t('lore.index.addSection')} onClick={addGroup}><Plus data-icon="inline-start" /><span className="hidden @sm:inline">{t('lore.index.addSection')}</span></Button>
                    </div>
                  </div>
                  <p className="text-xs leading-relaxed text-muted-foreground">{t('lore.index.sortHint')}</p>
                  {!groups.length && <Empty className="gap-3 border border-dashed p-4 md:p-4"><EmptyHeader className="gap-1"><EmptyTitle>{t(items.some(i => i.enabled) ? 'lore.index.emptyTitle' : 'lore.index.noItemsTitle')}</EmptyTitle><EmptyDescription>{t('lore.index.emptyHint')}</EmptyDescription></EmptyHeader><Button variant="outline" size="sm" onClick={addGroup}><Plus data-icon="inline-start" />{t('lore.index.addFirst')}</Button></Empty>}
                  <LoreIndexSortArea ids={groups.map(g => g.key)} layout="list" onReorder={ids => {
                    document.setGuide({ ...guide, group_order: mergeIndexOrder(guide.group_order, ids) })
                    console.info('[lore-index] group order changed', { projectId, groups: ids.length })
                  }}>
                    {groups.map(entry => {
                      const shared = { projectId, busy, groups: guide.groups, onUpdateItems: updateItems, open: expandedGroups.has(entry.key), onOpenChange: (open: boolean) => changeExpanded(entry.key, open), onReorder: (ids: string[]) => reorderItems(entry.key, ids), onSelect }
                      if (entry.kind === 'custom') {
                        const ids = live.preview?.custom_item_ids[entry.group.id] ?? []
                        return <LoreIndexSection key={entry.key} {...shared} group={entry.group} items={items} members={groupItems(entry.key, ids).filter(i => i.index_memberships?.some(m => m.group_id === entry.group.id))} mode={mode}
                          onChange={patch => changeGroup(entry.group.id, patch)} onRemove={() => setRemoveGroup(entry.group)}
                          onLinkItems={entries => updateItems(entries, { kind: 'membership', groupID: entry.group.id, detail: 'inherit' })} onSave={() => void document.flush()} />
                      }
                      const cat = sections.find(s => s.id === entry.group.category_id)
                      const title = entry.group.load_mode === 'resident' ? t('lore.index.loadMode.resident') : `${cat?.name || t(cat?.labelKey ?? 'lore.type.world')} · ${t(`lore.index.loadMode.${entry.group.load_mode}`)}`
                      return <LoreIndexAutomaticSection key={entry.key} {...shared} groupKey={entry.key} title={title} items={groupItems(entry.key, entry.group.item_ids)}
                        detail={guide.automatic_details?.[entry.group.key] ?? entry.group.default_detail}
                        onDetail={detail => document.setGuide({ ...guide, automatic_details: { ...guide.automatic_details, [entry.group.key]: detail } })} />
                    })}
                  </LoreIndexSortArea>
                </section>
              </article>
            </div>
            <ScrollToTopButton scrollRef={editor} />
          </div>
        </CollapsibleResizablePanel>
        <CollapsiblePanelSeparator visible={!compact && previewVisible} aria-label={t('lore.index.resizePreview')}
          className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none" {...panelLayout.resizeHandleIntentProps} />
        <CollapsibleResizablePanel id="lore-index-preview-pane" visible={compact ? pane === 'preview' : previewVisible} side="right"
          minSize={compact ? (pane === 'preview' ? '100%' : '0px') : '280px'} defaultSize="48%" restorationKey={compact ? 'compact' : 'wide'}
          initialExpandSize={compact ? '100%' : resolvePanelInitialSize(wideLayout, 'lore-index-preview-pane', '48%')}>
          <aside className="@container/lore-preview flex h-full min-h-0 min-w-0 flex-col bg-muted/20" aria-label={t('lore.index.preview')} data-testid="lore-index-live-preview" aria-busy={live.pending}>
            <header className="flex min-w-0 shrink-0 items-center gap-2 border-b px-3 py-2">
              <h2 className="hidden shrink-0 text-sm font-semibold @xl/lore-preview:block" title={t('lore.index.previewHint')}>{t('lore.index.preview')}</h2>
              <ToggleGroup className="shrink-0" size="sm" spacing={1} type="single" value={previewFormat} onValueChange={v => { if (v) setPreviewFormat(v) }} aria-label={t('lore.index.previewFormat')}>
                <ToggleGroupItem value="read" aria-label={t('lore.index.rendered')} title={t('lore.index.rendered')}><Eye /><span className="hidden @md/lore-preview:inline">{t('lore.index.rendered')}</span></ToggleGroupItem>
                <ToggleGroupItem value="source" aria-label={t('lore.index.source')} title={t('lore.index.source')}><FileCode2 /><span className="hidden @md/lore-preview:inline">{t('lore.index.source')}</span></ToggleGroupItem>
              </ToggleGroup>
              <div className="ml-auto flex min-w-0 flex-1 items-center justify-end gap-1">
                <span className="shrink-0 text-muted-foreground" title={t(live.pending ? 'lore.index.updating' : 'lore.index.live')}><RefreshCw className="size-3.5 data-[pending=true]:animate-spin" data-pending={live.pending} aria-label={t(live.pending ? 'lore.index.updating' : 'lore.index.live')} /></span>
                {live.preview && !previewFailed && <span className="min-w-0 truncate text-xs tabular-nums text-muted-foreground" title={tokenEstimate} data-testid="lore-index-token-estimate">{tokenEstimate}</span>}
                <ContextCopyButton content={previewFailed ? '' : markdown} label={t('lore.index.copy')} copiedLabel={t('common.copied')} failedLabel={t('lore.index.copyFailed')} />
              </div>
            </header>
            <div className="relative min-h-0 flex-1">
              <div ref={previewScrollRef} className="h-full overflow-y-auto p-5" data-testid="lore-index-preview">
                {previewFailed ? <InlineErrorNotice message={t(live.preview?.over_budget ? 'lore.index.overBudget' : 'lore.index.previewFailed')} />
                  : !live.preview ? <div className="flex flex-col gap-4"><Skeleton className="h-6 w-1/2" /><Skeleton className="h-24 w-full" /></div>
                    : !markdown ? <p className="text-sm text-muted-foreground">{t('lore.index.previewEmpty')}</p>
                      : previewFormat === 'source' ? <pre className="whitespace-pre-wrap break-words font-mono text-xs leading-relaxed">{markdown}</pre>
                        : <ThemedMarkdownRenderer content={markdown} className="break-words text-sm [&_h1]:text-xl! [&_h2]:text-base! [&_h3]:text-sm! [&_p]:text-sm! [&_li]:text-sm! [&_blockquote]:text-muted-foreground!" />}
              </div>
              <ScrollToTopButton scrollRef={previewScrollRef} />
            </div>
          </aside>
        </CollapsibleResizablePanel>
      </PanelMotionGroup>
      <ConfirmDialog open={Boolean(removeGroup)} onOpenChange={open => { if (!open) setRemoveGroup(null) }} title={t('lore.index.removeSection', { name: removeGroup?.name })} description={t('lore.index.removeHint')} confirmLabel={t('common.delete')} tone="danger"
        onConfirm={() => { document.setGuide({ ...guide, groups: guide.groups.filter(g => g.id !== removeGroup?.id) }); setRemoveGroup(null) }} />
    </div>
  )
}

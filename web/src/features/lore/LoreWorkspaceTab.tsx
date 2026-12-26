import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { AtSign, BookMarked, ChevronDown, Database, LayoutGrid, LibraryBig, SlidersHorizontal, Star, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ConfigManagerChat } from '@/components/Chat/ConfigManagerChat'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import { SearchHighlightTextarea } from '@/components/common/SearchHighlightTextarea'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { AdaptiveSurface } from '@/components/layout/adaptive-surface'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { MobilePaneTrigger } from '@/components/layout/mobile-pane-trigger'
import { ResourceDirectory } from '@/components/resource-directory/ResourceDirectory'
import type { ResourceDirectoryBadge, ResourceDirectorySection } from '@/components/resource-directory/types'
import { applyResourceDirectoryOrder, useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Sheet, SheetContent, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { LoreClassificationDialog } from '@/features/interactive/components/LoreClassificationDialog'
import { loreImageURL, type LoreItem, type LoreItemImageGenerateRequest } from '@/lib/api'
import { LoreContentEditor } from './LoreContentEditor'
import { LoreCreateEditor } from './LoreCreateEditor'
import { LoreDetailTabs } from './LoreDetailTabs'
import { LoreFilterSummary, LoreFiltersButton, LoreSelect } from './LoreFilters'
import { LORE_INDEX_ID, LoreIndexDocument } from './LoreIndexDocument'
import { LoreIndexMemberships } from './LoreIndexMemberships'
import { LORE_OVERVIEW_ID, LoreLibrary } from './LoreLibrary'
import { LoreRenameNotice } from './LoreReferences'
import { LoreTagsInput } from './LoreTagsInput'
import { notifyLoreUpdated } from './events'
import { sectionItems, type KnowledgeSection } from './knowledge-sections'
import { EMPTY_LORE_FILTERS, filterLoreItems, type LoreFilters } from './lore-filters'
import { loreImageTaskInstruction, type LoreBatchImageMode } from './lore-image-task'
import { IMPORTANCE_OPTIONS, LOAD_MODE_OPTIONS, loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from './options'
import { hasLoreProtagonistTag, splitLoreTags, toggleLoreProtagonistTag } from './tags'
import { useLoreCategories } from './use-lore-categories'
import { useLoreWorkspace } from './use-lore-workspace'

/** Writing-side projection of the lore library: quick editing, review and Agent handoff. */
export function LoreWorkspaceTab({
  active = true, projectId, documentReview, navigationIntent, toolNavigationIntent,
  refreshSignal = 0, onEditorFlushHandlerChange, onOpenLibrary, onReferenceItem, onActiveItemChange,
}: {
  active?: boolean; projectId: string; documentReview: DocumentReviewController
  navigationIntent?: DocumentReviewNavigationIntent | null; toolNavigationIntent?: ToolNavigationIntent | null
  refreshSignal?: number; onEditorFlushHandlerChange: (handler: EditorFlushHandler | null) => void
  onOpenLibrary?: () => void; onReferenceItem?: (id: string) => void; onActiveItemChange?: (id: string | null) => void
}) {
  const { t } = useTranslation(), { categories, sections: categorySections } = useLoreCategories(projectId, refreshSignal)
  const directoryOrder = useResourceDirectoryOrder(`nova.lore-directory-order:${projectId}`)
  const [searchQuery, setSearchQuery] = useState(''), [filters, setFilters] = useState<LoreFilters>(EMPTY_LORE_FILTERS)
  const [creating, setCreating] = useState<KnowledgeSection | null>(null), [createdId, setCreatedId] = useState('')
  const [libraryDest, setLibraryDest] = useState<typeof LORE_OVERVIEW_ID | typeof LORE_INDEX_ID | null>(null)
  const [metadataOpen, setMetadataOpen] = useState(false), [deleteTarget, setDeleteTarget] = useState<{ id: string; name: string } | null>(null)
  const [indexActions, setIndexActions] = useState<HTMLDivElement | null>(null), [classificationOpen, setClassificationOpen] = useState(false), [agentOpen, setAgentOpen] = useState(false)
  const [imageTask, setImageTask] = useState<{ key: string; instruction: string } | null>(null)
  const flushers = useRef<{ item: EditorFlushHandler | null; index: EditorFlushHandler | null }>({ item: null, index: null }), handled = useRef({ review: '', tool: '' })
  const setItemFlush = useCallback((h: EditorFlushHandler | null) => { flushers.current.item = h }, [])
  const setIndexFlush = useCallback((h: EditorFlushHandler | null) => { flushers.current.index = h }, [])
  const flush = useCallback(async () => (flushers.current.item && !(await flushers.current.item()) ? false : flushers.current.index ? flushers.current.index() : true), [])

  useLayoutEffect(() => { if (active) { onEditorFlushHandlerChange(flush); return () => onEditorFlushHandlerChange(null) } }, [active, flush, onEditorFlushHandlerChange])
  useEffect(() => { setFilters(EMPTY_LORE_FILTERS); setSearchQuery(''); setCreating(null); setCreatedId(''); setLibraryDest(null); setClassificationOpen(false); setAgentOpen(false); setImageTask(null) }, [projectId])

  const lore = useLoreWorkspace({ active, projectId, refreshSignal, onFlushHandlerChange: setItemFlush })
  const visibleItemId = creating || libraryDest ? null : lore.activeId || null
  useEffect(() => { onActiveItemChange?.(visibleItemId) }, [onActiveItemChange, visibleItemId])
  const navTargetID = navigationIntent ? documentReview.comments.find(c => c.id === navigationIntent.commentID)?.target.id || '' : ''

  const startCreating = useCallback(async (section: KnowledgeSection) => { if (await flush()) { setCreating(section); setCreatedId(''); closeMobilePanes() } }, [flush])
  const selectDestination = useCallback(async (id: string) => {
    if (!(await flush())) return
    if (id === LORE_OVERVIEW_ID || id === LORE_INDEX_ID) setLibraryDest(id)
    else { if (!(await lore.selectItem(id))) return; setLibraryDest(null) }
    setCreating(null); setCreatedId(''); closeMobilePanes()
    console.info('[lore-workspace] destination selected', { projectId, destination: id })
  }, [flush, lore.selectItem, projectId])

  useEffect(() => {
    const key = `${projectId}:${navigationIntent?.nonce}`
    if (active && navTargetID && handled.current.review !== key && lore.items.some(i => i.id === navTargetID)) { handled.current.review = key; void selectDestination(navTargetID) }
  }, [active, lore.items, navigationIntent?.nonce, navTargetID, projectId, selectDestination])
  useEffect(() => {
    const key = `${projectId}:${toolNavigationIntent?.nonce}`, target = toolNavigationIntent?.target
    if (!active || handled.current.tool === key || target?.kind !== 'lore_item') return
    const targetID = target.id || lore.items.find(i => i.name === target.name)?.id || ''
    if (targetID && lore.items.some(i => i.id === targetID)) { handled.current.tool = key; void selectDestination(targetID) }
  }, [active, lore.items, projectId, selectDestination, toolNavigationIntent])

  const filteredItems = useMemo(() => filterLoreItems(lore.items, filters, searchQuery, projectId), [lore.items, filters, searchQuery, projectId])
  const sections = useMemo<ResourceDirectorySection[]>(() => categorySections.filter(s => filters.category === 'all' || s.id === filters.category).map(s => ({
    id: s.id, label: s.name || t(s.labelKey), icon: s.icon, reorderable: true,
    items: sectionItems(filteredItems, s).map(item => {
      const badges: ResourceDirectoryBadge[] = [{ label: t(item.load_mode === 'resident' ? 'settingPanel.lore.loadModeBadge.resident' : 'settingPanel.lore.loadModeBadge.onDemand'), title: loreLoadModeLabel(item.load_mode, t), tone: item.load_mode === 'resident' ? 'default' : 'outline' }]
      if (item.type === 'character' && hasLoreProtagonistTag(item.tags || [])) badges.unshift({ label: t('loreWorkspace.protagonistTag'), tone: 'warning' })
      return { id: item.id, title: item.name, thumbnailUrl: loreImageURL(projectId, item) || null, disabled: item.enabled === false, searchText: `${(item.tags || []).join(' ')} ${(item.keywords || []).join(' ')} ${item.content || ''}`, badges }
    }),
    onCreate: () => { void startCreating(s) }, createLabel: t('loreWorkspace.createInSection', { section: s.name || t(s.labelKey) }),
  })), [startCreating, filteredItems, filters.category, projectId, t, categorySections])

  const reviewTarget = useMemo(() => (lore.draft ? { kind: 'lore_item' as const, id: lore.draft.id, field: 'content' as const } : null), [lore.draft?.id])
  const activeLib = creating ? null : libraryDest, isOverview = activeLib === LORE_OVERVIEW_ID, isIndex = activeLib === LORE_INDEX_ID
  const reloadActive = useCallback(() => lore.reload(lore.activeId), [lore.activeId, lore.reload])
  const draft = lore.draft
  const protagonistActive = Boolean(draft?.type === 'character' && hasLoreProtagonistTag(splitLoreTags(lore.tagDraft)))
  const generateBatch = useCallback(async (ids: string[], req: LoreItemImageGenerateRequest, mode: LoreBatchImageMode) => {
    if (!(await flush())) return false
    setImageTask({ key: `lore-images-${Date.now()}`, instruction: loreImageTaskInstruction(ids, req, mode) }); setAgentOpen(true); return true
  }, [flush])
  const handleSelectLibraryItem = useCallback((id: string) => { void selectDestination(id) }, [selectDestination])
  const handleCreateLibraryItem = useCallback((s: KnowledgeSection) => { void startCreating(s) }, [startCreating])
  const handleLibraryChanged = useCallback(() => { void reloadActive() }, [reloadActive])
  const handleOrganizeTypes = useCallback(() => setClassificationOpen(true), [])
  const metaGroup = (label: string, body: ReactNode, extra = '') => <div key={label} role="group" aria-label={label} className={`grid min-w-0 gap-1 text-[10px] text-[var(--nova-text-faint)] ${extra}`}><span>{label}</span>{body}</div>
  const retryView = (className: string, onRetry: () => void) => <div className={className}><InlineErrorNotice message={lore.error} /><Button variant="outline" size="sm" onClick={onRetry}>{t('common.retry')}</Button></div>

  const directory = (
    <div className="nova-sidebar flex h-full min-h-0 flex-col bg-[var(--nova-surface-2)]">
      {lore.loading && !lore.items.length ? <LoadingState label={t('common.loading')} variant="panel" className="h-full min-h-0" />
        : lore.error && !lore.items.length ? retryView('grid gap-2 p-3', () => void reloadActive())
          : <ResourceDirectory sections={applyResourceDirectoryOrder(sections, directoryOrder.order)} showExpandCollapseAll activeId={creating ? null : libraryDest || lore.activeId || null}
              pinnedEntries={[{ id: LORE_OVERVIEW_ID, label: t('lore.library.title'), icon: LayoutGrid }, { id: LORE_INDEX_ID, label: t('lore.index.title'), icon: BookMarked }]}
              onSelect={id => void selectDestination(id)} onReorderItems={(sectionId, orderedIds) => directoryOrder.reorderItems(sectionId, orderedIds, lore.items.filter(i => i.type === sectionId).map(i => i.id))}
              saving={lore.autosaveStatus === 'saving'} searchPlaceholder={t('loreWorkspace.search')} query={searchQuery} onQueryChange={setSearchQuery} filterItem={() => true}
              headerActions={<LoreFiltersButton projectId={projectId} presentation="icon" items={lore.items} filters={filters} onChange={setFilters} />}
              searchDetails={<LoreFilterSummary projectId={projectId} filters={filters} onChange={setFilters} query={searchQuery} onQueryChange={setSearchQuery} matched={filteredItems.length} total={lore.items.length} />}
              headerContent={lore.error ? <InlineErrorNotice message={lore.error} /> : undefined}
              emptyContent={<div className="px-2 py-8 text-center text-xs text-[var(--nova-text-faint)]">{t('loreWorkspace.emptyDirectory')}</div>} />}
    </div>
  )

  return (
    <section className="h-full min-h-0 min-w-0 bg-[var(--nova-bg)]" aria-label={t('loreWorkspace.title')}>
      <AdaptiveSurface left={{ id: 'writing-lore-directory', title: t('loreWorkspace.directoryTitle'), side: 'left', icon: <BookMarked className="h-4 w-4 text-[var(--nova-success)]" />, content: directory, desktopClassName: 'min-h-0 border-r border-[var(--nova-border)]', mobileClassName: 'w-[min(88vw,340px)]' }}
        leftResize={{ layoutKey: 'nova-writing-lore-directory-layout', label: t('layout.resize.sidebar'), defaultSize: '240px', minSize: '200px', maxSize: '36%' }} collapseAt={720} mobilePaneScope="surface">
        {({ isMobile, openLeft }) => (
          <>
            <div className={isOverview || isIndex ? 'h-full min-h-0 min-w-0' : 'hidden'}>
              <FeaturePageShell icon={isIndex ? BookMarked : LayoutGrid} title={t(isIndex ? 'lore.index.title' : 'lore.library.title')} subtitle={isIndex ? undefined : t('lore.library.subtitle')} onSaveShortcut={flush}
                actions={<>
                  {isMobile && <MobilePaneTrigger side="left" appearance="compact" label={t('loreWorkspace.openDirectory')} onClick={openLeft} />}
                  {isIndex && <Button type="button" variant="ghost" size="icon-sm" aria-label={t('lore.library.back')} onClick={() => void selectDestination(LORE_OVERVIEW_ID)}><LayoutGrid /></Button>}
                  {isIndex && <div ref={setIndexActions} className="contents" />}
                  {onOpenLibrary && <Button type="button" variant="ghost" size="icon-sm" aria-label={t('loreWorkspace.openLibrary')} onClick={onOpenLibrary}><LibraryBig /></Button>}
                </>}>
                {isOverview && (
                  <div className="h-full min-h-0">
                    <LoreLibrary projectId={projectId} items={lore.items} filteredItems={filteredItems} filters={filters} onFiltersChange={setFilters} query={searchQuery} onQueryChange={setSearchQuery} onSelect={handleSelectLibraryItem} onCreate={handleCreateLibraryItem} onChanged={handleLibraryChanged} onReload={reloadActive} onGenerate={generateBatch} onOrganizeTypes={handleOrganizeTypes} organizingDisabled={false} />
                  </div>
                )}
                {isIndex && <LoreIndexDocument projectId={projectId} items={lore.items} headerActionsTarget={indexActions} onSelect={id => void selectDestination(id)} onChanged={() => void reloadActive()} onFlushHandlerChange={setIndexFlush} />}
              </FeaturePageShell>
              <LoreClassificationDialog open={classificationOpen} projectId={projectId} onOpenChange={setClassificationOpen} onApplied={() => { void reloadActive(); notifyLoreUpdated({ projectId }) }} />
              <Sheet open={agentOpen} onOpenChange={setAgentOpen}>
                <SheetContent className="flex w-full flex-col gap-0 sm:max-w-lg">
                  <SheetHeader><SheetTitle>{t('settingPanel.loreAgent.title')}</SheetTitle></SheetHeader>
                  <div className="min-h-0 flex-1"><ConfigManagerChat projectId={projectId} origin="lore" resourceId="lore" context={{ item_count: String(lore.items.length) }} initialInstruction={imageTask?.instruction} initialInstructionKey={imageTask?.key} onInitialInstructionAccepted={() => setImageTask(null)} onMutated={() => { void reloadActive(); notifyLoreUpdated({ projectId }) }} /></div>
                </SheetContent>
              </Sheet>
            </div>
            {creating ? (
              <LoreCreateEditor key={`${projectId}:${creating.id}`} projectId={projectId} category={creating.createType} categoryLabel={creating.name || t(creating.labelKey)} importance="important" loadMode="auto" items={lore.items} onCancel={() => setCreating(null)} onCreated={item => { setCreatedId(item.id); setCreating(null); setLibraryDest(null); lore.acceptCreatedItem(item) }} />
            ) : libraryDest ? null : lore.loading && !draft ? (
              <LoadingState label={t('common.loading')} className="h-full min-h-0" />
            ) : lore.error && !lore.items.length ? retryView('grid h-full place-content-center gap-3 px-6', () => void lore.reload()) : draft && reviewTarget ? (
              <div className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
                <div className="flex min-h-12 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
                  {isMobile && <MobilePaneTrigger side="left" label={t('loreWorkspace.openDirectory')} onClick={openLeft} appearance="compact" />}
                  <BookMarked className="h-4 w-4 shrink-0 text-[var(--nova-success)]" />
                  <div className="min-w-0 flex-1">
                    <LoreWorkspaceName key={draft.id} name={draft.name} items={lore.items} id={draft.id} onChange={name => lore.setDraft({ ...draft, name })} />
                    <div className="flex min-w-0 items-center gap-1.5 px-1 text-[10px] text-[var(--nova-text-faint)]">
                      <span>{categories.find(c => c.id === draft.type)?.name || loreTypeLabel(draft.type, t)}</span><span aria-hidden>·</span><span>{loreImportanceLabel(draft.importance, t)}</span><span aria-hidden>·</span><span>{loreLoadModeLabel(draft.load_mode, t)}</span>
                    </div>
                  </div>
                  <AutosaveStatusIndicator status={lore.autosaveStatus} error={lore.autosaveError} onRetry={() => void lore.flush()} />
                  {onReferenceItem && <Button type="button" variant="ghost" size="icon-sm" onClick={() => onReferenceItem(draft.id)} aria-label={t('loreWorkspace.referenceAgent')}><AtSign /></Button>}
                  {onOpenLibrary && <Button type="button" variant="ghost" size="icon-sm" onClick={onOpenLibrary} aria-label={t('loreWorkspace.openLibrary')}><LibraryBig /></Button>}
                  <Button type="button" variant="ghost" size="icon-sm" disabled={lore.autosaveStatus === 'saving'} onClick={() => setDeleteTarget({ id: draft.id, name: draft.name })} className="text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" aria-label={t('settingPanel.deleteLore')}><Trash2 /></Button>
                </div>
                <LoreDetailTabs projectId={projectId} item={draft} onChange={lore.setDraft}>
                  <Collapsible open={metadataOpen} onOpenChange={setMetadataOpen} className="@container/lore-metadata max-h-[50%] shrink-0 overflow-y-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
                    <div className="flex min-w-0 items-center">
                      <CollapsibleTrigger asChild>
                        <button type="button" className="nova-nav-item group flex h-8 min-w-0 flex-1 items-center gap-2 px-3 text-left text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]">
                          <SlidersHorizontal className="h-3.5 w-3.5 shrink-0" /><span className="shrink-0">{t('loreWorkspace.metadata')}</span>
                          <span className="hidden min-w-0 flex-1 truncate text-right text-[var(--nova-text-faint)] sm:block">{draft.brief_description || t('loreWorkspace.noBrief')}</span>
                          <ChevronDown className="h-3.5 w-3.5 shrink-0 transition-transform group-data-[state=open]:rotate-180" />
                        </button>
                      </CollapsibleTrigger>
                    </div>
                    <CollapsibleContent className="grid min-w-0 gap-2 border-t border-[var(--nova-border)] px-4 py-3 @md/lore-metadata:grid-cols-2 @3xl/lore-metadata:grid-cols-4">
                      {metaGroup(t('settingPanel.field.enabled'), <div className="flex h-8 items-center justify-between rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2"><span className="text-[11px] text-[var(--nova-text-muted)]">{t(draft.enabled === false ? 'settingPanel.disabled' : 'settingPanel.enabled')}</span><Switch aria-label={t('settingPanel.field.enabled')} checked={draft.enabled !== false} onCheckedChange={enabled => lore.setDraft({ ...draft, enabled })} /></div>)}
                      {([
                        [t('settingPanel.field.type'), draft.type, (v: string) => lore.setDraft({ ...draft, type: v as LoreItem['type'] }), categories.map(({ id: value, name }) => ({ value, label: name || loreTypeLabel(value, t) }))],
                        [t('settingPanel.field.importance'), draft.importance, (v: string) => lore.setDraft({ ...draft, importance: v as LoreItem['importance'] }), IMPORTANCE_OPTIONS.map(({ value }) => ({ value, label: loreImportanceLabel(value, t) }))],
                        [t('settingPanel.field.loadMode'), draft.load_mode || 'auto', (v: string) => lore.setDraft({ ...draft, load_mode: v as LoreItem['load_mode'] }), LOAD_MODE_OPTIONS.map(({ value }) => ({ value, label: loreLoadModeLabel(value, t) }))],
                      ] as const).map(([label, value, onValueChange, options]) => metaGroup(label, <LoreSelect label={label} value={value} onValueChange={onValueChange} triggerSize="sm" triggerClassName="nova-field w-full" options={options} />))}
                      <LoreIndexMemberships projectId={projectId} memberships={draft.index_memberships} onChange={index_memberships => lore.setDraft({ ...draft, index_memberships })} />
                      {metaGroup(t('settingPanel.field.tags'), (
                        <div className="flex min-w-0 items-center gap-1.5">
                          <LoreTagsInput key={draft.id} value={lore.tagDraft} onChange={lore.setTagDraft} suggestions={lore.items.flatMap(i => i.tags || [])} />
                          {draft.type === 'character' && <TooltipIconButton label={t(protagonistActive ? 'loreWorkspace.unmarkProtagonist' : 'loreWorkspace.markProtagonist')} variant="outline" size="icon" tooltipSide="bottom" aria-pressed={protagonistActive} onClick={() => { const tags = toggleLoreProtagonistTag(splitLoreTags(lore.tagDraft)); lore.setDraft({ ...draft, tags }); lore.setTagDraft(tags.join('，')) }} className={protagonistActive ? 'border-[var(--nova-warning)] bg-[var(--nova-warning-bg)] text-[var(--nova-warning)] hover:bg-[var(--nova-warning-bg)] hover:text-[var(--nova-warning)]' : undefined}><Star data-icon="inline-start" className={protagonistActive ? 'fill-current' : undefined} /></TooltipIconButton>}
                        </div>
                      ), '@md/lore-metadata:col-span-2')}
                      {metaGroup(t('settingPanel.field.brief'), <SearchHighlightTextarea aria-label={t('settingPanel.field.brief')} autoResize highlightQuery={searchQuery} value={draft.brief_description || ''} onChange={e => lore.setDraft({ ...draft, brief_description: e.target.value })} className="nova-field min-h-8 text-xs" />, '@md/lore-metadata:col-span-2')}
                    </CollapsibleContent>
                  </Collapsible>
                  <LoreContentEditor autoFocus={createdId === draft.id} projectId={projectId} resourceKey={draft.id} onSelectItem={id => void selectDestination(id)} items={lore.items} value={draft.content || ''} onChange={content => lore.setDraft({ ...draft, content })} onSaveShortcut={() => { void lore.flush() }} highlightQuery={searchQuery} review={{ target: reviewTarget, resourceLabel: draft.name, controller: documentReview, prepareSnapshot: lore.prepareSnapshot, navigationIntent: navTargetID === lore.activeId ? navigationIntent : null }} richAriaLabel={t('loreWorkspace.contentLabel', { name: draft.name })} sourceAriaLabel={t('loreWorkspace.rawContentLabel', { name: draft.name })} editorClassName="bg-[var(--nova-bg)] text-sm leading-7 [&_.tiptap]:mx-auto [&_.tiptap]:min-h-full [&_.tiptap]:w-full [&_.tiptap]:max-w-[880px] [&_.tiptap]:px-6 [&_.tiptap]:py-8 md:[&_.tiptap]:px-10 md:[&_.tiptap]:py-10" />
                </LoreDetailTabs>
                <ConfirmDialog open={Boolean(deleteTarget)} onOpenChange={open => { if (!open) setDeleteTarget(null) }} title={t('settingPanel.deleteLore')} description={t('settingPanel.confirmDeleteLore', { name: deleteTarget?.name || '' })} confirmLabel={t('common.delete')} tone="danger" onConfirm={() => (deleteTarget ? lore.deleteItem(deleteTarget.id) : false)} />
              </div>
            ) : (
              <div className="relative flex h-full min-h-0 items-center justify-center">
                {isMobile && <Button type="button" variant="ghost" size="sm" onClick={openLeft} className="absolute left-3 top-3"><BookMarked />{t('loreWorkspace.openDirectory')}</Button>}
                <EmptyState icon={Database} title={t('loreWorkspace.emptyTitle')} description={t('loreWorkspace.emptyDescription')} action={{ label: t('loreWorkspace.emptyAction'), onClick: () => { void startCreating(categorySections[0]) } }} variant="page" />
              </div>
            )}
          </>
        )}
      </AdaptiveSurface>
    </section>
  )
}

function LoreWorkspaceName({ name, items, id, onChange }: { name: string; items: LoreItem[]; id: string; onChange: (name: string) => void }) {
  const { t } = useTranslation(), [editing, setEditing] = useState(false), [value, setValue] = useState(name)
  const trigger = useRef<HTMLButtonElement>(null), restore = useRef(false), composing = useRef(false)
  useEffect(() => { if (!editing && restore.current) { trigger.current?.focus(); restore.current = false } }, [editing])
  const commit = () => { const next = value.trim(); if (next && next !== name) onChange(next); setEditing(false) }
  return editing ? <>
    <Input autoFocus value={value} aria-label={t('settingPanel.field.name')} className="h-7 min-w-0 px-1 text-sm font-medium" onFocus={e => e.target.select()} onChange={e => setValue(e.target.value)} onBlur={commit} onCompositionStart={() => { composing.current = true }} onCompositionEnd={() => { composing.current = false }} onKeyDown={e => { if (!composing.current && !e.nativeEvent.isComposing && e.keyCode !== 229 && (e.key === 'Enter' || e.key === 'Escape')) { e.preventDefault(); restore.current = true; if (e.key === 'Enter') commit(); else setEditing(false) } }} />
    <LoreRenameNotice items={items} id={id} />
  </> : <Button ref={trigger} type="button" variant="ghost" className="h-7 max-w-full min-w-0 justify-start px-1" aria-label={t('loreWorkspace.rename', { name })} onClick={() => { setValue(name); setEditing(true) }}><span className="truncate">{name}</span></Button>
}

import { memo, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { CheckCheck, ChevronDown, ChevronsDownUp, ChevronsUpDown, Folder, ImagePlus, ListChecks, MoreHorizontal, Plus, Search, Sparkles, Tags, Trash2, X, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { DeferredContent } from '@/components/common/DeferredContent'
import { ScrollToTopButton } from '@/components/common/ScrollToTopButton'
import { useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Separator } from '@/components/ui/separator'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { createVersion, deleteProjectLoreItem, getVersionStatus, type LoreItem, type LoreItemImageGenerateRequest } from '@/lib/api'
import { cn } from '@/lib/utils'
import { LORE_CARD_LAYOUTS, LoreCard, type LoreCardSize, type LoreCoverAction } from './LoreCard'
import { LoreCategoryManager } from './LoreCategoryManager'
import { LoreFilterSummary, LoreFiltersButton } from './LoreFilters'
import { LORE_INDEX_ID } from './LoreIndexDocument'
import { LoreIndexSortArea, LoreIndexSortableCard, orderIndexEntries, useIndexSortable } from './LoreIndexSorting'
import { LoreCoverDialog, LoreMaterialGenerateDialog } from './LoreMediaDialogs'
import { notifyLoreUpdated } from './events'
import { sectionItems, type KnowledgeSection } from './knowledge-sections'
import { loreTagFilterValue, type LoreFilters } from './lore-filters'
import type { LoreBatchImageMode } from './lore-image-task'
import { LORE_PROTAGONIST_TAG } from './tags'
import { useLoreCategories } from './use-lore-categories'

export const LORE_OVERVIEW_ID = '__lore_overview__'

const CARD_SIZE_KEY = 'nova.lore.card-size'
const CARD_SIZES = ['small', 'medium', 'large'] as const
function readCardSize(): LoreCardSize {
  try {
    const v = window.localStorage.getItem(CARD_SIZE_KEY)
    if (v === 'small' || v === 'medium' || v === 'large') return v
  } catch { /* ignore storage errors */ }
  return 'medium'
}

/** Browsing state stays mounted while the existing editor handles a selected item. */
export const LoreLibrary = memo(function LoreLibrary({
  projectId, items, filteredItems, filters, onFiltersChange, query, onQueryChange,
  onSelect, onCreate, onChanged, onReload, onGenerate, onOrganizeTypes, organizingDisabled,
}: {
  projectId: string; items: LoreItem[]; filteredItems: LoreItem[]; filters: LoreFilters
  onFiltersChange: (filters: LoreFilters) => void; query: string; onQueryChange: (query: string) => void
  onSelect: (id: string) => void; onCreate: (section: KnowledgeSection) => void; onChanged: (item: LoreItem) => void
  onReload: () => Promise<void>; onOrganizeTypes: () => void; organizingDisabled: boolean
  onGenerate: (ids: string[], request: LoreItemImageGenerateRequest, mode: LoreBatchImageMode) => Promise<boolean>
}) {
  const { t } = useTranslation()
  const scrollRef = useRef<HTMLDivElement>(null)
  const pendingCreation = useRef<KnowledgeSection | null>(null)
  const { sections: categorySections } = useLoreCategories(projectId)
  const directoryOrder = useResourceDirectoryOrder(`nova.lore-directory-order:${projectId}`)
  const overviewOrder = useResourceDirectoryOrder(`nova.lore-overview-order:${projectId}`)
  const imageConfigured = useImageModelConfigured(projectId)
  const [cardSize, setCardSize] = useState(readCardSize)
  const [view, setView] = useState<'category' | 'tag'>('category')
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({})
  const [selecting, setSelecting] = useState(false)
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [coverTarget, setCoverTarget] = useState<{ id: string; action: LoreCoverAction } | null>(null)
  const [deleteTargets, setDeleteTargets] = useState<LoreItem[] | null>(null)
  const [generationTargets, setGenerationTargets] = useState<string[] | null>(null)
  const [generationMode, setGenerationMode] = useState<LoreBatchImageMode>('missing_covers')
  const [busy, setBusy] = useState(false)

  const selected = useMemo(() => filteredItems.filter(i => selectedIds.includes(i.id)), [filteredItems, selectedIds])
  const sections = useMemo(() => {
    if (view === 'category') return categorySections.map(s => ({ id: s.id, name: s.name || t(s.labelKey), icon: s.icon, items: sectionItems(items, s) }))
    const groups = new Map<string, LoreItem[]>()
    const untagged: LoreItem[] = []
    for (const item of items) {
      if (!item.tags?.length) untagged.push(item)
      for (const tag of new Set((item.tags || []).map(loreTagFilterValue))) {
        const list = groups.get(tag) ?? []; list.push(item); groups.set(tag, list)
      }
    }
    return [
      ...Array.from(groups).sort(([a], [b]) => a.localeCompare(b)).map(([tag, list]) => ({
        id: `tag:${tag}`, name: tag === LORE_PROTAGONIST_TAG ? t('lore.library.protagonist') : tag, icon: Tags, items: list,
      })),
      { id: 'untagged', name: t('lore.filters.untagged'), icon: Tags, items: untagged },
    ]
  }, [items, categorySections, view, t])

  const visibleIds = new Set(filteredItems.map(i => i.id))
  const itemOrder = view === 'category' ? directoryOrder : overviewOrder
  const visibleSections = orderIndexEntries(
    sections.map(s => ({ ...s, items: orderIndexEntries(s.items.filter(i => visibleIds.has(i.id)), itemOrder.order[s.id], i => i.id) })).filter(s => s.items.length),
    overviewOrder.order[view], s => s.id,
  )
  const allCollapsed = visibleSections.length > 0 && visibleSections.every(s => collapsedSections[s.id])
  const coverItem = items.find(i => i.id === coverTarget?.id)
  const toggle = (id: string) => setSelectedIds(ids => ids.includes(id) ? ids.filter(v => v !== id) : [...ids, id])
  useEffect(() => { setSelectedIds([]) }, [filters, query])
  useEffect(() => { setCollapsedSections({}) }, [projectId])

  const deleteSelected = async () => {
    if (!deleteTargets) return
    setBusy(true)
    try {
      const status = await getVersionStatus(projectId)
      if (!status.clean || !status.latest) {
        const snapshot = await createVersion(projectId, t('lore.library.deleteSnapshot'))
        if (!snapshot.version) throw new Error(t('lore.library.snapshotFailed'))
      }
      const failed: LoreItem[] = []
      for (const item of deleteTargets) {
        try { await deleteProjectLoreItem(projectId, item.id) }
        catch (error) { failed.push(item); console.error('[lore-library] deletion failed', { projectId, itemId: item.id, error }) }
      }
      setSelectedIds(failed.map(i => i.id))
      notifyLoreUpdated({ projectId, ids: [], source: 'materials' })
      const msg = t('lore.library.deleteResult', { success: deleteTargets.length - failed.length, failed: failed.length })
      if (failed.length) toast.error(msg); else toast.success(msg)
      setDeleteTargets(null)
      await onReload()
    } finally { setBusy(false) }
  }

  return (
    <div className="relative h-full min-h-0">
      <div ref={scrollRef} className="h-full min-h-0 overflow-y-auto" data-testid="lore-library">
        <div className="mx-auto flex w-full min-w-0 max-w-[1600px] flex-col gap-6 p-4 sm:p-6">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <h1 className="text-xl font-semibold tracking-tight">{t('lore.library.title')}</h1>
            <div className="flex flex-wrap gap-2">
              <LoreCategoryManager projectId={projectId} />
              <DropdownMenu>
                <DropdownMenuTrigger asChild><Button size="sm"><Plus data-icon="inline-start" />{t('lore.library.create')}</Button></DropdownMenuTrigger>
                <DropdownMenuContent align="end" onCloseAutoFocus={event => {
                  const section = pendingCreation.current; pendingCreation.current = null
                  if (section) { event.preventDefault(); onCreate(section) }
                }}>
                  <DropdownMenuGroup>
                    {categorySections.map(s => <DropdownMenuItem key={s.id} onSelect={() => { pendingCreation.current = s }}><s.icon />{s.name || t(s.labelKey)}</DropdownMenuItem>)}
                  </DropdownMenuGroup>
                </DropdownMenuContent>
              </DropdownMenu>
              <Button size="sm" variant="outline" disabled={!items.length} onClick={() => { setSelecting(!selecting); setSelectedIds([]) }}>
                {selecting ? <X data-icon="inline-start" /> : <ListChecks data-icon="inline-start" />}
                {t(selecting ? 'lore.library.exitSelection' : 'lore.library.batch')}
              </Button>
              <DropdownMenu>
                <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" aria-label={t('lore.library.more')} title={t('lore.library.more')}><MoreHorizontal /></Button></DropdownMenuTrigger>
                <DropdownMenuContent align="end"><DropdownMenuGroup>
                  <DropdownMenuItem onSelect={() => onSelect(LORE_INDEX_ID)}>{t('lore.index.title')}</DropdownMenuItem>
                  <DropdownMenuItem disabled={organizingDisabled || !items.length} onSelect={onOrganizeTypes}><Tags />{t('settingPanel.loreClassification.open')}</DropdownMenuItem>
                </DropdownMenuGroup></DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <ToggleGroup type="single" variant="outline" size="sm" spacing={0} value={view} aria-label={t('lore.library.view')} onValueChange={v => { if (v) setView(v as typeof view) }}>
              <ToggleGroupItem value="category"><Folder />{t('lore.library.categoryView')}</ToggleGroupItem>
              <ToggleGroupItem value="tag"><Tags />{t('lore.library.tagView')}</ToggleGroupItem>
            </ToggleGroup>
            <InputGroup className="min-w-0 flex-1 basis-64">
              <InputGroupAddon><Search /></InputGroupAddon>
              <InputGroupInput value={query} onChange={e => onQueryChange(e.target.value)} placeholder={t('lore.library.search')} aria-label={t('lore.library.search')} />
            </InputGroup>
            <LoreFiltersButton projectId={projectId} items={items} filters={filters} onChange={onFiltersChange} />
            <Button type="button" variant="outline" size="sm" disabled={!visibleSections.length}
              onClick={() => setCollapsedSections(cur => ({ ...cur, ...Object.fromEntries(visibleSections.map(s => [s.id, !allCollapsed])) }))}>
              {allCollapsed ? <ChevronsUpDown data-icon="inline-start" /> : <ChevronsDownUp data-icon="inline-start" />}
              {t(allCollapsed ? 'common.expandAll' : 'common.collapseAll')}
            </Button>
            <ToggleGroup type="single" value={cardSize} variant="outline" size="sm" spacing={0} className="ml-auto" aria-label={t('lore.library.cardSize')}
              onValueChange={v => { if (!v) return; setCardSize(v as LoreCardSize); try { window.localStorage.setItem(CARD_SIZE_KEY, v) } catch { /* ignore */ } }}>
              {CARD_SIZES.map(size => <ToggleGroupItem value={size} key={size}>{t(`lore.library.cardSize.${size}`)}</ToggleGroupItem>)}
            </ToggleGroup>
          </div>
          <LoreFilterSummary projectId={projectId} filters={filters} onChange={onFiltersChange} query={query} onQueryChange={onQueryChange} matched={filteredItems.length} total={items.length} />
          {selecting && (
            <div className="sticky top-0 z-10 flex flex-wrap items-center gap-2 rounded-lg border bg-background p-3" role="toolbar" aria-label={t('lore.library.batch')}>
              <span className="mr-auto text-sm" role="status">{t('lore.library.selected', { count: selected.length })}</span>
              <Button size="sm" variant="outline" disabled={busy || !filteredItems.length} onClick={() => setSelectedIds(filteredItems.map(i => i.id))}><CheckCheck data-icon="inline-start" />{t('lore.library.selectVisible')}</Button>
              <Button size="sm" variant="outline" disabled={busy || !imageConfigured || !selected.some(i => i.enabled)} onClick={() => setGenerationTargets(selected.filter(i => i.enabled).map(i => i.id))}><Sparkles data-icon="inline-start" />{t('lore.materials.generate')}</Button>
              <Button size="sm" variant="destructive" disabled={busy || !selected.length} onClick={() => setDeleteTargets(selected)}><Trash2 data-icon="inline-start" />{t('common.delete')}</Button>
            </div>
          )}
          <LoreIndexSortArea ids={visibleSections.map(s => s.id)} layout="list" onReorder={ids => overviewOrder.reorderItems(view, ids, sections.map(s => s.id))}>
            {visibleSections.map(section => (
              <LoreLibrarySection key={section.id} id={section.id} name={section.name} icon={section.icon} ids={section.items.map(i => i.id)}
                cardSize={cardSize} disabled={busy || selecting || visibleSections.length < 2} open={!collapsedSections[section.id]}
                onOpenChange={open => setCollapsedSections(cur => ({ ...cur, [section.id]: !open }))}
                onReorder={ids => itemOrder.reorderItems(section.id, ids, sections.find(e => e.id === section.id)!.items.map(i => i.id))}>
                {section.items.map(item => (
                  <LoreIndexSortableCard key={item.id} id={item.id} name={item.name} disabled={busy || selecting || section.items.length < 2}>
                    <DeferredContent eager={items.length <= 80} className="h-full [&>[data-slot=card]]:h-full" style={{ contentVisibility: 'auto', containIntrinsicSize: 'auto 360px' }}
                      placeholder={<button type="button" onClick={() => selecting ? toggle(item.id) : onSelect(item.id)} className="flex w-full flex-col rounded-xl border bg-card p-4 text-left text-sm" style={{ minHeight: cardSize === 'small' ? 260 : cardSize === 'large' ? 440 : 360 }}><span className="mb-4 block w-full flex-1 rounded-md bg-muted" />{item.name}</button>}>
                      <LoreCard projectId={projectId} item={item} cardSize={cardSize} selecting={selecting} selected={selectedIds.includes(item.id)} imageConfigured={imageConfigured}
                        onSelect={() => onSelect(item.id)} onToggle={() => toggle(item.id)} onCover={action => setCoverTarget({ id: item.id, action })} onChanged={onChanged} />
                    </DeferredContent>
                  </LoreIndexSortableCard>
                ))}
              </LoreLibrarySection>
            ))}
          </LoreIndexSortArea>
          {!filteredItems.length && (
            <Empty className="py-16"><EmptyHeader><EmptyMedia variant="icon"><ImagePlus /></EmptyMedia>
              <EmptyTitle>{t(items.length ? 'lore.library.noMatches' : 'lore.library.empty')}</EmptyTitle>
              <EmptyDescription>{t(items.length ? 'lore.library.noMatchesHint' : 'lore.library.emptyHint')}</EmptyDescription>
            </EmptyHeader></Empty>
          )}
        </div>
        {coverItem && coverTarget && (
          <LoreCoverDialog key={`${projectId}:${coverItem.id}:${coverTarget.action}`} projectId={projectId} item={coverItem} action={coverTarget.action} imageConfigured={imageConfigured} onChanged={onChanged} onClose={() => setCoverTarget(null)} />
        )}
        {generationTargets && (
          <LoreMaterialGenerateDialog busy={busy} modes={['agent']} title={t('lore.library.batchGenerate', { count: generationTargets.length })} description={t('lore.library.batchHint')}
            onClose={() => setGenerationTargets(null)} onGenerate={async request => {
              setBusy(true)
              try { const ok = await onGenerate(generationTargets, request, generationMode); if (ok) setGenerationTargets(null); return ok }
              finally { setBusy(false) }
            }}>
            <Field>
              <FieldLabel>{t('lore.library.generationScope')}</FieldLabel>
              <ToggleGroup type="single" value={generationMode} onValueChange={v => v && setGenerationMode(v as LoreBatchImageMode)} variant="outline" className="flex-wrap" disabled={busy}>
                <ToggleGroupItem value="missing_covers">{t('lore.library.fillMissing')}</ToggleGroupItem>
                <ToggleGroupItem value="additional">{t('lore.library.addImages')}</ToggleGroupItem>
              </ToggleGroup>
            </Field>
          </LoreMaterialGenerateDialog>
        )}
        <ConfirmDialog open={!!deleteTargets} onOpenChange={open => { if (!open) setDeleteTargets(null) }}
          title={t('lore.library.deleteTitle', { count: deleteTargets?.length ?? 0 })} description={t('lore.library.deleteHint')}
          details={deleteTargets?.map(i => i.name)} confirmLabel={t('common.delete')} tone="danger" onConfirm={deleteSelected} />
      </div>
      <ScrollToTopButton scrollRef={scrollRef} />
    </div>
  )
})

function LoreLibrarySection({ id, name, icon: Icon, ids, cardSize, disabled, open, onOpenChange, onReorder, children }: {
  id: string; name: string; icon: LucideIcon; ids: string[]; cardSize: LoreCardSize; disabled: boolean
  open: boolean; onOpenChange: (open: boolean) => void; onReorder: (ids: string[]) => void; children: ReactNode
}) {
  const { containerProps, activatorProps } = useIndexSortable(id, disabled)
  return (
    <Collapsible asChild open={open} onOpenChange={onOpenChange}>
      <section {...containerProps} aria-label={name} className="min-w-0">
        <h2>
          <CollapsibleTrigger asChild>
            <Button {...activatorProps} aria-disabled={undefined} aria-roledescription={disabled ? undefined : activatorProps['aria-roledescription']}
              aria-describedby={disabled ? undefined : activatorProps['aria-describedby']} type="button" variant="ghost"
              className={cn('h-auto w-full justify-start gap-2 py-2 text-left whitespace-normal aria-expanded:bg-transparent', !disabled && 'cursor-grab active:cursor-grabbing')}>
              <ChevronDown className={cn('transition-transform', !open && '-rotate-90')} aria-hidden="true" />
              <Icon aria-hidden="true" />
              <span className="min-w-0 break-all">{name}</span>
              <span className="text-xs text-muted-foreground">{ids.length}</span>
              <Separator className="ml-2 min-w-0 flex-1" />
            </Button>
          </CollapsibleTrigger>
        </h2>
        <CollapsibleContent>
          <LoreIndexSortArea ids={ids} layout="grid" onReorder={onReorder}>
            <div className={cn('grid pt-4', LORE_CARD_LAYOUTS[cardSize])}>{children}</div>
          </LoreIndexSortArea>
        </CollapsibleContent>
      </section>
    </Collapsible>
  )
}

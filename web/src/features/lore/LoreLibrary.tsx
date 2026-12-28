import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowDown, ArrowUp, Check, CheckCheck, ChevronDown, ChevronsDownUp, ChevronsUpDown, Folder, FolderCog, ImagePlus, Images, ListChecks, MoreHorizontal, Plus, Search, Sparkles, Tags, Trash2, Upload, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { DeferredContent } from '@/components/common/DeferredContent'
import { ScrollToTopButton } from '@/components/common/ScrollToTopButton'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { CardContent } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { createVersion, deleteProjectLoreItem, getVersionStatus, loreImageURL, updateProjectLoreItem, type LoreItem, type LoreItemImageGenerateRequest } from '@/lib/api'
import { mutateLoreCategory, type LoreCategoryMutation } from '@/lib/api-client/lore'
import { cn } from '@/lib/utils'
import { LoreFilterSummary, LoreFiltersButton, LoreSelect } from './LoreFilters'
import { LORE_CARD_LAYOUTS, LORE_INDEX_ID, LoreIndexSortArea, LoreIndexSortableCard, LoreItemCard, orderIndexEntries, useIndexSortable, type LoreCardSize } from './LoreIndexDocument'
import { LoreCoverDialog, LoreMaterialGenerateDialog, type LoreCoverAction } from './LoreMediaDialogs'
import { notifyLoreUpdated } from './events'
import { sectionItems, type KnowledgeSection } from './knowledge-sections'
import { loreTagFilterValue, type LoreFilters } from './lore-filters'
import type { LoreBatchImageMode } from './lore-image-task'
import { LORE_PROTAGONIST_TAG } from './tags'
import { loreCategoriesKey, useLoreCategories } from './use-lore-categories'

export const LORE_OVERVIEW_ID = '__lore_overview__'
const CARD_SIZE_KEY = 'nova.lore.card-size', CARD_SIZES = ['small', 'medium', 'large'] as const
const readCardSize = (): LoreCardSize => { try { const v = window.localStorage.getItem(CARD_SIZE_KEY); if (v === 'small' || v === 'medium' || v === 'large') return v } catch { /* ignore */ } return 'medium' }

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
  const { t } = useTranslation(), scrollRef = useRef<HTMLDivElement>(null), pendingCreation = useRef<KnowledgeSection | null>(null)
  const { sections: categorySections } = useLoreCategories(projectId), imageConfigured = useImageModelConfigured(projectId)
  const directoryOrder = useResourceDirectoryOrder(`nova.lore-directory-order:${projectId}`), overviewOrder = useResourceDirectoryOrder(`nova.lore-overview-order:${projectId}`)
  const [cardSize, setCardSize] = useState(readCardSize), [view, setView] = useState<'category' | 'tag'>('category')
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({}), [selecting, setSelecting] = useState(false), [selectedIds, setSelectedIds] = useState<string[]>([])
  const [coverTarget, setCoverTarget] = useState<{ id: string; action: LoreCoverAction } | null>(null), [deleteTargets, setDeleteTargets] = useState<LoreItem[] | null>(null)
  const [generationTargets, setGenerationTargets] = useState<string[] | null>(null), [generationMode, setGenerationMode] = useState<LoreBatchImageMode>('missing_covers'), [busy, setBusy] = useState(false)

  const selectedIdSet = useMemo(() => new Set(selectedIds), [selectedIds])
  const selected = useMemo(() => (selectedIdSet.size ? filteredItems.filter(i => selectedIdSet.has(i.id)) : []), [filteredItems, selectedIdSet])
  const sections = useMemo(() => {
    if (view === 'category') return categorySections.map(s => ({ id: s.id, name: s.name || t(s.labelKey), icon: s.icon, items: sectionItems(items, s) }))
    const groups = new Map<string, LoreItem[]>(), untagged: LoreItem[] = []
    for (const item of items) {
      if (!item.tags?.length) untagged.push(item)
      for (const tag of new Set((item.tags || []).map(loreTagFilterValue))) {
        const list = groups.get(tag)
        if (list) list.push(item)
        else groups.set(tag, [item])
      }
    }
    return [...[...groups].sort(([a], [b]) => a.localeCompare(b)).map(([tag, list]) => ({ id: `tag:${tag}`, name: tag === LORE_PROTAGONIST_TAG ? t('lore.library.protagonist') : tag, icon: Tags, items: list })), { id: 'untagged', name: t('lore.filters.untagged'), icon: Tags, items: untagged }]
  }, [items, categorySections, view, t])

  const itemOrder = view === 'category' ? directoryOrder : overviewOrder
  const visibleSections = useMemo(() => {
    const visibleIds = new Set(filteredItems.map(i => i.id))
    return orderIndexEntries(
      sections
        .map(s => ({ ...s, items: orderIndexEntries(s.items.filter(i => visibleIds.has(i.id)), itemOrder.order[s.id], i => i.id) }))
        .filter(s => s.items.length),
      overviewOrder.order[view],
      s => s.id,
    )
  }, [filteredItems, itemOrder.order, overviewOrder.order, sections, view])
  const allCollapsed = visibleSections.length > 0 && visibleSections.every(s => collapsed[s.id])
  const coverItem = useMemo(() => (coverTarget ? items.find(i => i.id === coverTarget.id) : undefined), [coverTarget, items])
  const toggle = useCallback((id: string) => setSelectedIds(ids => (ids.includes(id) ? ids.filter(v => v !== id) : [...ids, id])), [])
  const handleCover = useCallback((id: string, action: LoreCoverAction) => setCoverTarget({ id, action }), [])
  useEffect(() => { setSelectedIds([]) }, [filters, query])
  useEffect(() => { setCollapsed({}) }, [projectId])

  const deleteSelected = async () => {
    if (!deleteTargets) return
    setBusy(true)
    try {
      const status = await getVersionStatus(projectId)
      if ((!status.clean || !status.latest) && !(await createVersion(projectId, t('lore.library.deleteSnapshot'))).version) throw new Error(t('lore.library.snapshotFailed'))
      const failed: LoreItem[] = []
      for (const item of deleteTargets) {
        try { await deleteProjectLoreItem(projectId, item.id) } catch (error) { failed.push(item); console.error('[lore-library] deletion failed', { projectId, itemId: item.id, error }) }
      }
      setSelectedIds(failed.map(i => i.id)); notifyLoreUpdated({ projectId, ids: [], source: 'materials' })
      toast[failed.length ? 'error' : 'success'](t('lore.library.deleteResult', { success: deleteTargets.length - failed.length, failed: failed.length }))
      setDeleteTargets(null); await onReload()
    } finally { setBusy(false) }
  }

  return (
    <div className="relative h-full min-h-0">
      <div ref={scrollRef} className="h-full min-h-0 overflow-y-auto" data-testid="lore-library">
        <div className="mx-auto flex w-full min-w-0 max-w-[1600px] flex-col gap-6 p-4 sm:p-6">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <h1 className="text-xl font-semibold tracking-tight">{t('lore.library.title')}</h1>
            <div className="flex flex-wrap gap-2">
              <CategoryManagerDialog projectId={projectId} />
              <DropdownMenu>
                <DropdownMenuTrigger asChild><Button size="sm"><Plus data-icon="inline-start" />{t('lore.library.create')}</Button></DropdownMenuTrigger>
                <DropdownMenuContent align="end" onCloseAutoFocus={e => { const s = pendingCreation.current; pendingCreation.current = null; if (s) { e.preventDefault(); onCreate(s) } }}><DropdownMenuGroup>{categorySections.map(s => <DropdownMenuItem key={s.id} onSelect={() => { pendingCreation.current = s }}><s.icon />{s.name || t(s.labelKey)}</DropdownMenuItem>)}</DropdownMenuGroup></DropdownMenuContent>
              </DropdownMenu>
              <Button size="sm" variant="outline" disabled={!items.length} onClick={() => { setSelecting(!selecting); setSelectedIds([]) }}>{selecting ? <X data-icon="inline-start" /> : <ListChecks data-icon="inline-start" />}{t(selecting ? 'lore.library.exitSelection' : 'lore.library.batch')}</Button>
              <DropdownMenu>
                <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" aria-label={t('lore.library.more')} title={t('lore.library.more')}><MoreHorizontal /></Button></DropdownMenuTrigger>
                <DropdownMenuContent align="end"><DropdownMenuGroup><DropdownMenuItem onSelect={() => onSelect(LORE_INDEX_ID)}>{t('lore.index.title')}</DropdownMenuItem><DropdownMenuItem disabled={organizingDisabled || !items.length} onSelect={onOrganizeTypes}><Tags />{t('settingPanel.loreClassification.open')}</DropdownMenuItem></DropdownMenuGroup></DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <ToggleGroup type="single" variant="outline" size="sm" spacing={0} value={view} aria-label={t('lore.library.view')} onValueChange={v => { if (v) setView(v as typeof view) }}>
              <ToggleGroupItem value="category"><Folder />{t('lore.library.categoryView')}</ToggleGroupItem><ToggleGroupItem value="tag"><Tags />{t('lore.library.tagView')}</ToggleGroupItem>
            </ToggleGroup>
            <InputGroup className="min-w-0 flex-1 basis-64"><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput value={query} onChange={e => onQueryChange(e.target.value)} placeholder={t('lore.library.search')} aria-label={t('lore.library.search')} /></InputGroup>
            <LoreFiltersButton projectId={projectId} items={items} filters={filters} onChange={onFiltersChange} />
            <Button type="button" variant="outline" size="sm" disabled={!visibleSections.length} onClick={() => setCollapsed(cur => ({ ...cur, ...Object.fromEntries(visibleSections.map(s => [s.id, !allCollapsed])) }))}>{allCollapsed ? <ChevronsUpDown data-icon="inline-start" /> : <ChevronsDownUp data-icon="inline-start" />}{t(allCollapsed ? 'common.expandAll' : 'common.collapseAll')}</Button>
            <ToggleGroup type="single" value={cardSize} variant="outline" size="sm" spacing={0} className="ml-auto" aria-label={t('lore.library.cardSize')} onValueChange={v => { if (!v) return; setCardSize(v as LoreCardSize); try { window.localStorage.setItem(CARD_SIZE_KEY, v) } catch { /* ignore */ } }}>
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
              <LibrarySection key={section.id} id={section.id} name={section.name} icon={section.icon} ids={section.items.map(i => i.id)} cardSize={cardSize} disabled={busy || selecting || visibleSections.length < 2} open={!collapsed[section.id]} onOpenChange={open => setCollapsed(cur => ({ ...cur, [section.id]: !open }))} onReorder={ids => itemOrder.reorderItems(section.id, ids, sections.find(e => e.id === section.id)!.items.map(i => i.id))}>
                {section.items.map(item => (
                  <LoreIndexSortableCard key={item.id} id={item.id} name={item.name} disabled={busy || selecting || section.items.length < 2}>
                    <DeferredContent eager={items.length <= 80} className="h-full [&>[data-slot=card]]:h-full" style={{ contentVisibility: 'auto', containIntrinsicSize: 'auto 360px' }}
                      placeholder={<button type="button" onClick={() => (selecting ? toggle(item.id) : onSelect(item.id))} className="flex w-full flex-col rounded-xl border bg-card p-4 text-left text-sm" style={{ minHeight: cardSize === 'small' ? 260 : cardSize === 'large' ? 440 : 360 }}><span className="mb-4 block w-full flex-1 rounded-md bg-muted" />{item.name}</button>}>
                      <LibraryLoreCard projectId={projectId} item={item} cardSize={cardSize} selecting={selecting} selected={selectedIdSet.has(item.id)} imageConfigured={imageConfigured} onSelect={onSelect} onToggle={toggle} onCover={handleCover} onChanged={onChanged} />
                    </DeferredContent>
                  </LoreIndexSortableCard>
                ))}
              </LibrarySection>
            ))}
          </LoreIndexSortArea>
          {!filteredItems.length && <Empty className="py-16"><EmptyHeader><EmptyMedia variant="icon"><ImagePlus /></EmptyMedia><EmptyTitle>{t(items.length ? 'lore.library.noMatches' : 'lore.library.empty')}</EmptyTitle><EmptyDescription>{t(items.length ? 'lore.library.noMatchesHint' : 'lore.library.emptyHint')}</EmptyDescription></EmptyHeader></Empty>}
        </div>
        {coverItem && coverTarget && <LoreCoverDialog key={`${projectId}:${coverItem.id}:${coverTarget.action}`} projectId={projectId} item={coverItem} action={coverTarget.action} imageConfigured={imageConfigured} onChanged={onChanged} onClose={() => setCoverTarget(null)} />}
        {generationTargets && (
          <LoreMaterialGenerateDialog busy={busy} modes={['agent']} title={t('lore.library.batchGenerate', { count: generationTargets.length })} description={t('lore.library.batchHint')} onClose={() => setGenerationTargets(null)} onGenerate={async req => { setBusy(true); try { const ok = await onGenerate(generationTargets, req, generationMode); if (ok) setGenerationTargets(null); return ok } finally { setBusy(false) } }}>
            <Field><FieldLabel>{t('lore.library.generationScope')}</FieldLabel><ToggleGroup type="single" value={generationMode} onValueChange={v => v && setGenerationMode(v as LoreBatchImageMode)} variant="outline" className="flex-wrap" disabled={busy}><ToggleGroupItem value="missing_covers">{t('lore.library.fillMissing')}</ToggleGroupItem><ToggleGroupItem value="additional">{t('lore.library.addImages')}</ToggleGroupItem></ToggleGroup></Field>
          </LoreMaterialGenerateDialog>
        )}
        <ConfirmDialog open={!!deleteTargets} onOpenChange={open => { if (!open) setDeleteTargets(null) }} title={t('lore.library.deleteTitle', { count: deleteTargets?.length ?? 0 })} description={t('lore.library.deleteHint')} details={deleteTargets?.map(i => i.name)} confirmLabel={t('common.delete')} tone="danger" onConfirm={deleteSelected} />
      </div>
      <ScrollToTopButton scrollRef={scrollRef} />
    </div>
  )
})

function LibrarySection({ id, name, icon: Icon, ids, cardSize, disabled, open, onOpenChange, onReorder, children }: { id: string; name: string; icon: typeof Folder; ids: string[]; cardSize: LoreCardSize; disabled: boolean; open: boolean; onOpenChange: (open: boolean) => void; onReorder: (ids: string[]) => void; children: React.ReactNode }) {
  const { containerProps, activatorProps } = useIndexSortable(id, disabled)
  return (
    <Collapsible asChild open={open} onOpenChange={onOpenChange}>
      <section {...containerProps} aria-label={name} className="min-w-0">
        <h2><CollapsibleTrigger asChild>
          <Button {...activatorProps} aria-disabled={undefined} aria-roledescription={disabled ? undefined : activatorProps['aria-roledescription']} aria-describedby={disabled ? undefined : activatorProps['aria-describedby']} type="button" variant="ghost" className={cn('h-auto w-full justify-start gap-2 py-2 text-left whitespace-normal aria-expanded:bg-transparent', !disabled && 'cursor-grab active:cursor-grabbing')}>
            <ChevronDown className={cn('transition-transform', !open && '-rotate-90')} aria-hidden="true" /><Icon aria-hidden="true" /><span className="min-w-0 break-all">{name}</span><span className="text-xs text-muted-foreground">{ids.length}</span><Separator className="ml-2 min-w-0 flex-1" />
          </Button>
        </CollapsibleTrigger></h2>
        <CollapsibleContent><LoreIndexSortArea ids={ids} layout="grid" onReorder={onReorder}><div className={cn('grid pt-4', LORE_CARD_LAYOUTS[cardSize])}>{children}</div></LoreIndexSortArea></CollapsibleContent>
      </section>
    </Collapsible>
  )
}

const LibraryLoreCard = memo(function LibraryLoreCard({ projectId, item, cardSize, selecting, selected, imageConfigured, onSelect, onToggle, onCover, onChanged }: {
  projectId: string; item: LoreItem; cardSize: LoreCardSize; selecting: boolean; selected: boolean; imageConfigured: boolean
  onSelect: (id: string) => void; onToggle: (id: string) => void; onCover: (id: string, action: LoreCoverAction) => void; onChanged: (item: LoreItem) => void
}) {
  const { t } = useTranslation(), [saving, setSaving] = useState(false)
  const count = item.resolved_materials?.length ?? 0, genLabel = t(loreImageURL(projectId, item) ? 'lore.library.regenerate' : 'lore.library.generateCover')
  const genHint = !imageConfigured ? t('lore.library.configureImage') : !item.enabled ? t('lore.library.enableToGenerate') : genLabel
  const setEnabled = async (enabled: boolean) => {
    setSaving(true)
    try { onChanged(await updateProjectLoreItem(projectId, item.id, { ...item, enabled }, item.updated_at)); notifyLoreUpdated({ projectId, source: 'library' }) }
    catch (error) { console.error('[lore-card] enabled state update failed', { projectId, itemId: item.id, error }); toast.error(t('lore.library.toggleFailed')) }
    finally { setSaving(false) }
  }
  return (
    <LoreItemCard projectId={projectId} item={item} cardSize={cardSize} selected={selected} onSelect={selecting ? () => onToggle(item.id) : () => onSelect(item.id)} descriptionVisibility={cardSize === 'small' ? 'hidden' : 'visible'}
      headerAction={<div className="flex size-8 items-center justify-center">{selecting ? <Checkbox className="relative after:absolute after:-inset-2" checked={selected} onCheckedChange={() => onToggle(item.id)} aria-label={t('lore.library.selectItem', { name: item.name })} /> : <Switch checked={item.enabled} disabled={saving} onCheckedChange={v => void setEnabled(v)} aria-label={t('lore.library.enabledFor', { name: item.name })} title={t(item.enabled ? 'settingPanel.enabled' : 'settingPanel.disabled')} />}</div>}>
      {item.tags?.length > 0 && <CardContent className="flex min-w-0 flex-wrap gap-1">{[...new Set(item.tags.map(loreTagFilterValue))].map(tag => <Badge key={tag} variant="secondary" className="h-auto max-w-full whitespace-normal break-all">{tag === LORE_PROTAGONIST_TAG ? t('lore.library.protagonist') : tag}</Badge>)}</CardContent>}
      {(!selecting || !item.enabled || count > 0) && (
        <CardContent className="mt-auto flex flex-wrap items-center gap-1">
          {selecting && !item.enabled && <Badge variant="outline">{t('lore.library.disabled')}</Badge>}
          {selecting ? (count > 0 && <Badge variant="outline">{t('lore.materials.tab', { count })}</Badge>) : (
            <div data-index-control className="flex min-w-max flex-1 items-center gap-0.5" onClick={e => e.stopPropagation()}>
              <Button size="sm" variant="ghost" className="px-1.5" onClick={() => onCover(item.id, 'choose')} aria-label={t('lore.library.chooseCoverFor', { name: item.name })} title={`${t('lore.library.chooseCover')} · ${t('lore.materials.tab', { count })}`}><Images /><span>{count}</span></Button>
              <Button size="icon-sm" variant="ghost" className="ml-auto" aria-label={t('lore.library.uploadCover')} title={t('lore.library.uploadCover')} onClick={() => onCover(item.id, 'upload')}><Upload /></Button>
              <Button size="icon-sm" variant="ghost" disabled={!imageConfigured || !item.enabled} aria-label={genLabel} title={genHint} onClick={() => onCover(item.id, 'generate')}><Sparkles /></Button>
            </div>
          )}
        </CardContent>
      )}
    </LoreItemCard>
  )
})

function CategoryManagerDialog({ projectId }: { projectId: string }) {
  const { t } = useTranslation(), client = useQueryClient(), { categories, isPending, isError } = useLoreCategories(projectId)
  const [open, setOpen] = useState(false), [saving, setSaving] = useState(false), [error, setError] = useState(''), [name, setName] = useState('')
  const [drafts, setDrafts] = useState<Record<string, string>>({}), [removing, setRemoving] = useState(''), [destination, setDestination] = useState('')
  const busy = saving || isPending || isError, label = (id: string) => categories.find(c => c.id === id)?.name || t(`lore.type.${id}`)
  const mutate = async (input: LoreCategoryMutation) => {
    setSaving(true); setError('')
    try { client.setQueryData(loreCategoriesKey(projectId), await mutateLoreCategory(projectId, input)); notifyLoreUpdated({ projectId, source: 'categories' }); setName(''); setDrafts({}); setRemoving('') }
    catch (cause) { console.error('[lore-categories] mutation failed', { projectId, operation: input.op, cause }); setError(t('lore.categories.invalid')) }
    finally { setSaving(false) }
  }
  return (
    <Dialog open={open} onOpenChange={next => { if (!saving) { setOpen(next); setError(''); setDrafts({}); setRemoving('') } }}>
      <DialogTrigger asChild><Button variant="outline" size="sm"><FolderCog data-icon="inline-start" />{t('lore.categories.manage')}</Button></DialogTrigger>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader><DialogTitle>{t('lore.categories.manage')}</DialogTitle><DialogDescription>{t('lore.categories.description')}</DialogDescription></DialogHeader>
        {(error || isError) && <InlineErrorNotice message={error || t('lore.categories.loadFailed')} />}
        <div className="flex min-w-0 flex-col gap-3">
          {categories.map((cat, idx) => {
            const cur = label(cat.id), draft = drafts[cat.id] ?? cur, dests = categories.filter(c => c.id !== cat.id && c.id !== 'character')
            return (
              <div key={cat.id} className="flex min-w-0 flex-col gap-2 rounded-md border p-2">
                <div className="flex min-w-0 flex-wrap items-center gap-1">
                  <Input className="min-w-0 flex-1 basis-36" value={draft} disabled={busy || cat.id === 'character'} aria-label={t('lore.categories.rename', { name: cur })} onChange={e => setDrafts(p => ({ ...p, [cat.id]: e.target.value }))} />
                  {draft !== cur && <Button size="icon-sm" variant="ghost" disabled={busy || !draft.trim()} aria-label={t('lore.categories.saveName', { name: cur })} title={t('lore.categories.saveName', { name: cur })} onClick={() => void mutate({ op: 'rename', id: cat.id, name: draft })}><Check /></Button>}
                  {([[ArrowUp, 'lore.categories.up', idx === 0, () => void mutate({ op: 'move', id: cat.id, index: idx - 1 })], [ArrowDown, 'lore.categories.down', idx === categories.length - 1, () => void mutate({ op: 'move', id: cat.id, index: idx + 1 })], [Trash2, 'lore.categories.remove', cat.id === 'character' || !dests.length, () => { setRemoving(cat.id); setDestination(dests[0].id) }]] as const).map(([Icon, key, off, onClick]) => (
                    <Button key={key} size="icon-sm" variant="ghost" disabled={busy || off} aria-label={t(key, { name: cur })} title={t(key, { name: cur })} onClick={onClick}><Icon /></Button>
                  ))}
                </div>
                {removing === cat.id && (
                  <div className="flex min-w-0 flex-col gap-2 border-t pt-2">
                    <p className="text-sm text-muted-foreground">{t('lore.categories.removeHint')}</p>
                    <LoreSelect label={t('lore.categories.destination')} value={destination} onValueChange={setDestination} disabled={busy} triggerClassName="w-full min-w-0" options={dests.map(c => ({ value: c.id, label: label(c.id) }))} />
                    <div className="flex flex-wrap justify-end gap-2"><Button size="sm" variant="ghost" disabled={busy} onClick={() => setRemoving('')}>{t('common.cancel')}</Button><Button size="sm" variant="destructive" disabled={busy || !destination} onClick={() => void mutate({ op: 'delete', id: cat.id, destination_id: destination })}>{t('lore.categories.confirmRemove')}</Button></div>
                  </div>
                )}
              </div>
            )
          })}
        </div>
        <form className="flex items-end gap-2" onSubmit={e => { e.preventDefault(); if (name.trim()) void mutate({ op: 'create', name }) }}>
          <Field className="min-w-0 flex-1"><FieldLabel htmlFor="lore-category-name">{t('lore.categories.name')}</FieldLabel><Input id="lore-category-name" value={name} disabled={busy} onChange={e => setName(e.target.value)} /></Field>
          <Button type="submit" disabled={busy || !name.trim()}><Plus data-icon="inline-start" />{t('lore.categories.add')}</Button>
        </form>
        <DialogFooter><Button variant="outline" disabled={saving} onClick={() => setOpen(false)}>{t('common.close')}</Button></DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

import { useCallback, useEffect, useId, useRef, useState, type ComponentProps, type KeyboardEvent, type MouseEvent, type ReactNode, type TouchEvent } from 'react'
import { DndContext, KeyboardSensor, MouseSensor, TouchSensor, closestCenter, pointerWithin, useSensor, useSensors } from '@dnd-kit/core'
import { SortableContext, arrayMove, rectSortingStrategy, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown, ChevronsDownUp, ChevronsUpDown, Eye, FileCode2, ImagePlus, Layers, ListChecks, MoreHorizontal, PanelRightClose, PanelRightOpen, Pencil, Plus, RefreshCw, Search, Trash2, Wand2 } from 'lucide-react'
import { AnimatePresence, motion, useReducedMotionConfig } from 'motion/react'
import { createPortal } from 'react-dom'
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
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldContent, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { novaEase } from '@/features/motion/motion-tokens'
import { registerDirtyDraftGuard, useAutoSave } from '@/hooks/useAutoSave'
import { loreImageURL, updateProjectLoreItem, type LoreItem } from '@/lib/api'
import { getLoreIndex, previewLoreIndex, updateLoreIndex } from '@/lib/api-client/lore'
import type { LoreIndexDetail, LoreIndexGroup, LoreIndexGuide, LoreIndexMembership, LoreIndexPreview as Preview, LoreIndexSnapshot } from '@/lib/api-client/types'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { cn } from '@/lib/utils'
import { randomUUID } from '@/lib/uuid'
import { LoreSelect } from './LoreFilters'
import { LoreIndexDetailToggle, loreIndexKey, useLoreIndex } from './LoreIndexMemberships'
import { LoreMarkdownEditor } from './LoreMarkdownEditor'
import { MaterialImage } from './MaterialImage'
import { notifyLoreUpdated } from './events'
import { LOAD_MODE_OPTIONS } from './options'
import { useLoreCategories } from './use-lore-categories'
import { loreAutosaveDraft, loreAutosavePayload } from './use-lore-workspace'

export const LORE_INDEX_ID = '__lore_index__'
export type LoreCardSize = 'small' | 'medium' | 'large'
export const LORE_CARD_LAYOUTS: Record<LoreCardSize, string> = {
  small: 'grid-cols-[repeat(auto-fill,minmax(min(100%,160px),1fr))] gap-2',
  medium: 'grid-cols-[repeat(auto-fill,minmax(min(100%,200px),1fr))] gap-3',
  large: 'grid-cols-[repeat(auto-fill,minmax(min(100%,250px),1fr))] gap-4',
}
type IndexAction = { kind: 'load-mode'; value: LoreItem['load_mode'] } | { kind: 'enabled'; value: boolean } | { kind: 'link'; groupID: string } | { kind: 'membership'; groupID: string; detail: LoreIndexMembership['detail'] | 'remove' }
type UpdateItems = (items: LoreItem[], action: IndexAction) => Promise<string[]>
interface IndexDraft { id: string; updated_at: string; guide: LoreIndexGuide }

const toDraft = (s: LoreIndexSnapshot): IndexDraft => ({ id: 'index', updated_at: s.revision, guide: s.guide })
const toggleSet = (cur: Set<string>, id: string, force?: boolean) => { const n = new Set(cur); if (force ?? !n.has(id)) n.add(id); else n.delete(id); return n }
export const orderIndexEntries = <T,>(entries: T[], order: string[] | undefined, key: (e: T) => string): T[] => { const ranks = new Map(order?.map((id, pos) => [id, pos])); return [...entries].sort((a, b) => (ranks.get(key(a)) ?? ranks.size) - (ranks.get(key(b)) ?? ranks.size)) }
const mergeIndexOrder = (saved: string[] | undefined, visible: string[]): string[] => { const set = new Set(visible); let pos = 0; return [...(saved ?? []).map(id => (set.has(id) ? visible[pos++] : id)), ...visible.slice(pos)] }

/** Shared card presentation; clicking the remaining card opens the item. */
export function LoreItemCard({ projectId, item, cardSize, selected, onSelect, descriptionVisibility = 'visible', headerAction, coverAction, children }: {
  projectId: string; item: LoreItem; cardSize: LoreCardSize; selected?: boolean; onSelect: () => void; descriptionVisibility?: 'visible' | 'hidden'; headerAction?: ReactNode; coverAction?: ReactNode; children?: ReactNode
}) {
  const { t } = useTranslation(), image = loreImageURL(projectId, item)
  return (
    <Card size="sm" data-testid={`lore-card-${item.id}`} onClick={onSelect} className={cn('min-w-0 cursor-pointer pt-0 transition-shadow focus-within:ring-ring', cardSize === 'small' && 'data-[size=sm]:[--card-spacing:--spacing(2)]', selected ? 'ring-2 ring-primary' : 'hover:ring-foreground/25')}>
      <div className="relative flex aspect-[16/10] shrink-0 items-center justify-center overflow-hidden bg-muted">
        {image ? <MaterialImage key={image} src={image} alt={item.name} className="size-full object-contain" /> : <div className="flex flex-col items-center gap-2 text-muted-foreground"><ImagePlus className="size-7" /><span className="text-xs">{t('lore.library.noCover')}</span></div>}
        {coverAction && <div data-index-control className="absolute right-1 top-1 flex items-center gap-1" onClick={e => e.stopPropagation()}>{coverAction}</div>}
      </div>
      <CardHeader className="min-w-0 items-center gap-x-2">
        <CardTitle className="min-w-0"><button type="button" className={cn('w-full text-left outline-none', cardSize === 'small' ? 'truncate' : 'line-clamp-2 break-words')} title={item.name} onClick={e => { e.stopPropagation(); onSelect() }}>{item.name}</button></CardTitle>
        {/* Keep min-w-0 explicitly: Edge 159 crashes rendering the lore overview with an intrinsic min-width here. */}
        {headerAction && <CardAction data-index-control className="flex min-h-8 min-w-0 row-span-1 items-center justify-center self-center" onClick={e => e.stopPropagation()}>{headerAction}</CardAction>}
        {descriptionVisibility === 'visible' && <CardDescription className={cn('col-span-full break-words [overflow-wrap:anywhere]', cardSize === 'large' ? 'line-clamp-3 min-h-15' : 'line-clamp-2 min-h-10')}>{item.brief_description || t('lore.library.noDescription')}</CardDescription>}
      </CardHeader>
      {children}
    </Card>
  )
}

export function LoreIndexSortArea({ ids, layout, onReorder, children }: { ids: string[]; layout: 'list' | 'grid'; onReorder: (ids: string[]) => void; children: ReactNode }) {
  const { t } = useTranslation()
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }), useSensor(TouchSensor, { activationConstraint: { delay: 220, tolerance: 8 } }),
    useSensor(KeyboardSensor, {
      keyboardCodes: { start: ['Space'], cancel: ['Escape'], end: ['Space', 'Enter'] },
      coordinateGetter: (event, args) => {
        if (layout === 'grid') return sortableKeyboardCoordinates(event, args)
        const { active, over, collisionRect, droppableRects } = args.context
        if (!active || !collisionRect || (event.code !== 'ArrowUp' && event.code !== 'ArrowDown')) return
        event.preventDefault()
        const target = droppableRects.get(ids[ids.indexOf(String(over?.id ?? active.id)) + (event.code === 'ArrowUp' ? -1 : 1)])
        if (target) return { x: target.left, y: target.top + (target.height - collisionRect.height) / 2 }
      },
    }),
  )
  return (
    <DndContext sensors={sensors}
      collisionDetection={args => (layout === 'list' && args.pointerCoordinates ? pointerWithin({ ...args, droppableContainers: args.droppableContainers.filter(c => c.id !== args.active.id) }) : closestCenter(args))}
      accessibility={{ screenReaderInstructions: { draggable: t('lore.index.dragInstructions') }, announcements: { onDragStart: () => t('common.reorderStarted'), onDragOver: ({ over }) => (over ? t('lore.index.dragPosition', { position: ids.indexOf(String(over.id)) + 1, count: ids.length }) : undefined), onDragEnd: () => t('common.reorderFinished'), onDragCancel: () => t('common.reorderCancelled') } }}
      onDragEnd={({ active, over }) => { if (over && active.id !== over.id) { const f = ids.indexOf(String(active.id)), to = ids.indexOf(String(over.id)); if (f >= 0 && to >= 0) onReorder(arrayMove(ids, f, to)) } }}>
      <SortableContext items={ids} strategy={layout === 'grid' ? rectSortingStrategy : verticalListSortingStrategy}>{children}</SortableContext>
    </DndContext>
  )
}

export function useIndexSortable(id: string, disabled: boolean) {
  const { t } = useTranslation(), { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } = useSortable({ id, disabled })
  return {
    containerProps: { ref: setNodeRef, style: { transform: CSS.Transform.toString(transform), transition, position: 'relative' as const, zIndex: isDragging ? 10 : undefined, opacity: isDragging ? 0.7 : undefined } },
    activatorProps: { ...attributes, ref: setActivatorNodeRef, 'aria-roledescription': t('common.reorderRole'), onMouseDown: (e: MouseEvent<HTMLElement>) => listeners?.onMouseDown?.(e), onTouchStart: (e: TouchEvent<HTMLElement>) => listeners?.onTouchStart?.(e), onKeyDown: (e: KeyboardEvent<HTMLElement>) => listeners?.onKeyDown?.(e) },
  }
}

export function LoreIndexSortableCard({ id, name, disabled, children }: { id: string; name: string; disabled: boolean; children: ReactNode }) {
  const { t } = useTranslation(), { containerProps, activatorProps } = useIndexSortable(id, disabled), { ref: activatorRef, onMouseDown, onTouchStart, onKeyDown, ...attrs } = activatorProps
  return (
    <div {...containerProps} {...attrs} ref={n => { containerProps.ref(n); activatorRef(n) }} role={disabled ? undefined : attrs.role} tabIndex={disabled ? undefined : attrs.tabIndex} aria-disabled={undefined} aria-roledescription={disabled ? undefined : attrs['aria-roledescription']} aria-describedby={disabled ? undefined : attrs['aria-describedby']} aria-label={t('lore.index.sortItem', { name })}
      className={cn('min-w-0 rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring [&>[data-slot=card]]:h-full', !disabled && '[&>[data-slot=card]]:cursor-grab [&>[data-slot=card]]:active:cursor-grabbing')}
      onMouseDown={e => { if (!(e.target as Element).closest('[data-index-control]')) onMouseDown?.(e) }} onTouchStart={e => { if (!(e.target as Element).closest('[data-index-control]')) onTouchStart?.(e) }} onKeyDown={e => { if (e.target === e.currentTarget) onKeyDown?.(e) }} onDragStart={e => e.preventDefault()}>{children}</div>
  )
}

function IndexDisclosure({ open, defaultOpen = false, onOpenChange, header, contentClassName, children, ...props }: Omit<ComponentProps<typeof Collapsible>, 'asChild'> & { header: ReactNode; contentClassName?: string }) {
  const [local, setLocal] = useState(defaultOpen), expanded = open ?? local, reduced = useReducedMotionConfig()
  return (
    <Collapsible {...props} open={expanded} onOpenChange={v => { if (open === undefined) setLocal(v); onOpenChange?.(v) }}>
      {header}
      <CollapsibleContent forceMount aria-hidden={!expanded} inert={!expanded}>
        {reduced ? expanded && <div className={contentClassName}>{children}</div> : <AnimatePresence initial={false}>{expanded && <motion.div className="min-w-0 overflow-hidden" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.2, ease: novaEase }}><div className={contentClassName}>{children}</div></motion.div>}</AnimatePresence>}
      </CollapsibleContent>
    </Collapsible>
  )
}

function LoadingOptions({ items, groups, group, busy, label, trigger, onUpdate }: { items: LoreItem[]; groups: LoreIndexGroup[]; group?: LoreIndexGroup; busy: boolean; label: string; trigger: 'card' | 'batch'; onUpdate: UpdateItems }) {
  const { t } = useTranslation(), enabledID = useId(), [open, setOpen] = useState(false)
  const enabled = items.every(i => i.enabled), mixed = !enabled && items.some(i => i.enabled), loadMode = items.every(i => i.load_mode === items[0]?.load_mode) ? items[0]?.load_mode ?? '' : ''
  const detail = items.length === 1 ? items[0].index_memberships?.find(m => m.group_id === group?.id)?.detail : undefined
  const update = async (action: IndexAction) => { if ((await onUpdate(items, action)).length === items.length) setOpen(false) }
  return (
    <Popover open={open} onOpenChange={v => { if (!busy) setOpen(v) }}>
      <PopoverTrigger asChild><Button variant="ghost" size={trigger === 'card' ? 'icon-sm' : 'sm'} disabled={busy || !items.length} aria-label={label} title={label} className={cn(trigger === 'card' && 'bg-background/90 shadow-sm transition-opacity [@media(hover:hover)]:opacity-0 group-hover/card:opacity-100 group-focus-within/card:opacity-100 data-[state=open]:opacity-100')}><MoreHorizontal />{trigger === 'batch' && label}</Button></PopoverTrigger>
      <PopoverContent data-index-control align="end" className="w-80 max-w-[calc(100vw-2rem)] max-h-[var(--radix-popover-content-available-height)] overflow-y-auto" aria-label={label} onClick={e => e.stopPropagation()}>
        <FieldGroup className="gap-3">
          <Field orientation="horizontal" data-disabled={busy}>
            <FieldContent className="min-w-0"><FieldLabel htmlFor={enabledID}>{t('settingPanel.field.enabled')}</FieldLabel><FieldDescription>{t(mixed ? 'lore.index.mixedEnabled' : enabled ? 'settingPanel.enabled' : 'settingPanel.disabled')}</FieldDescription></FieldContent>
            {mixed && <Button size="sm" variant="ghost" disabled={busy} onClick={() => void update({ kind: 'enabled', value: false })}>{t('settingPanel.disabled')}</Button>}
            <Switch id={enabledID} checked={enabled} disabled={busy} aria-label={t('settingPanel.field.enabled')} onCheckedChange={value => void update({ kind: 'enabled', value })} />
          </Field>
          <Field>
            <FieldLabel>{t('settingPanel.field.loadMode')}</FieldLabel>
            <ToggleGroup type="single" variant="outline" spacing={1} value={loadMode} disabled={busy} aria-label={t('settingPanel.field.loadMode')} className="w-full flex-wrap" onValueChange={v => { if (v) void update({ kind: 'load-mode', value: v as LoreItem['load_mode'] }) }}>
              {LOAD_MODE_OPTIONS.map(({ value }) => <ToggleGroupItem key={value} value={value} className="min-w-0 flex-1 px-2">{t(`lore.index.loadMode.${value}`)}</ToggleGroupItem>)}
            </ToggleGroup>
            <FieldDescription>{t('lore.index.loadModeHint')}</FieldDescription>
          </Field>
          {group && <Field><FieldLabel>{t('lore.index.entryDetail')}</FieldLabel><LoreSelect label={t('lore.index.entryDetail')} value={detail ?? ''} placeholder={t('lore.index.chooseValue')} disabled={busy} triggerClassName="w-full" contentProps={{ 'data-index-control': true }} onValueChange={v => void update({ kind: 'membership', groupID: group.id, detail: v as LoreIndexMembership['detail'] })} options={[{ value: 'inherit', label: t('lore.index.inherit', { detail: t(`lore.index.detail.${group.default_detail}`) }) }, ...(['name', 'brief', 'full'] as const).map(v => ({ value: v, label: t(`lore.index.detail.${v}`) }))]} /></Field>}
          {groups.some(c => c.id !== group?.id) && <Field><FieldLabel>{t('lore.index.addToGroup')}</FieldLabel><LoreSelect label={t('lore.index.addToGroup')} value="" placeholder={t('lore.index.chooseGroup')} disabled={busy} triggerClassName="w-full" contentProps={{ 'data-index-control': true }} itemClassName="max-w-72 break-all whitespace-normal" onValueChange={groupID => void update({ kind: 'link', groupID })} options={groups.filter(c => c.id !== group?.id).map(c => ({ value: c.id, label: c.name }))} /></Field>}
          {group && <Button variant="outline" disabled={busy} onClick={() => void update({ kind: 'membership', groupID: group.id, detail: 'remove' })}>{t('lore.index.removeFromGroup')}</Button>}
        </FieldGroup>
      </PopoverContent>
    </Popover>
  )
}

function IndexItemsGrid({ projectId, items, groups, group, busy, selecting, onDone, onReorder, onSelect, onUpdate }: { projectId: string; items: LoreItem[]; groups: LoreIndexGroup[]; group?: LoreIndexGroup; busy: boolean; selecting: boolean; onDone: () => void; onReorder: (ids: string[]) => void; onSelect: (id: string) => void; onUpdate: UpdateItems }) {
  const { t } = useTranslation(), [selected, setSelected] = useState<Set<string>>(new Set()), selectedItems = items.filter(i => selected.has(i.id))
  const toggle = (id: string) => { if (!busy) setSelected(cur => toggleSet(cur, id)) }
  const updateSelected: UpdateItems = async (entries, action) => { const saved = await onUpdate(entries, action); setSelected(cur => new Set([...cur].filter(id => !saved.includes(id)))); return saved }
  return (
    <div className="flex min-w-0 flex-col gap-2" data-testid="lore-index-items">
      {selecting && (
        <div className="flex min-w-0 flex-wrap items-center gap-1">
          <span className="mr-auto text-xs text-muted-foreground" aria-live="polite">{t('lore.index.selectedCount', { count: selectedItems.length })}</span>
          <Button size="sm" variant="ghost" disabled={busy || !items.length} onClick={() => setSelected(new Set(selectedItems.length === items.length ? [] : items.map(i => i.id)))}>{t(selectedItems.length === items.length ? 'lore.index.clearSelection' : 'lore.index.selectAll')}</Button>
          <LoadingOptions items={selectedItems} groups={groups} group={group} busy={busy} trigger="batch" label={t('lore.index.batchActions')} onUpdate={updateSelected} />
          <Button size="sm" variant="ghost" disabled={busy} onClick={onDone}>{t('lore.index.done')}</Button>
        </div>
      )}
      <LoreIndexSortArea ids={items.map(i => i.id)} layout="grid" onReorder={onReorder}>
        <div className={cn('grid min-w-0', LORE_CARD_LAYOUTS.small)}>
          {items.map(item => (
            <LoreIndexSortableCard key={item.id} id={item.id} name={item.name} disabled={busy || selecting}>
              <LoreItemCard projectId={projectId} item={item} cardSize="small" selected={selecting && selected.has(item.id)} onSelect={() => { if (!busy) { if (selecting) toggle(item.id); else onSelect(item.id) } }}
                coverAction={selecting ? <div className="flex size-8 items-center justify-center rounded-md bg-background/90 shadow-sm"><Checkbox checked={selected.has(item.id)} disabled={busy} onCheckedChange={() => toggle(item.id)} aria-label={t('lore.library.selectItem', { name: item.name })} /></div> : <>{!item.enabled && <Badge variant="outline" className="bg-background/90">{t('lore.references.disabled')}</Badge>}<LoadingOptions items={[item]} groups={groups} group={group} busy={busy} trigger="card" label={t('lore.index.loadingOptionsFor', { name: item.name })} onUpdate={onUpdate} /></>} />
            </LoreIndexSortableCard>
          ))}
        </div>
      </LoreIndexSortArea>
    </div>
  )
}

function IndexLinkItemsPopover({ items, busy, onLink }: { items: LoreItem[]; busy: boolean; onLink: (items: LoreItem[]) => Promise<string[]> }) {
  const { t } = useTranslation(), [open, setOpen] = useState(false), [search, setSearch] = useState(''), [selected, setSelected] = useState<Set<string>>(new Set())
  const selectedItems = items.filter(i => selected.has(i.id)), matches = items.filter(i => [i.name, ...(i.keywords ?? []), ...(i.tags ?? [])].some(v => v.toLowerCase().includes(search.trim().toLowerCase())))
  const changeOpen = (v: boolean) => { if (!busy) { setOpen(v); setSearch(''); setSelected(new Set()) } }
  const link = async () => { const saved = new Set(await onLink(selectedItems)), rem = new Set(selectedItems.filter(i => !saved.has(i.id)).map(i => i.id)); setSelected(rem); if (!rem.size) setOpen(false) }
  return (
    <Popover open={open} onOpenChange={changeOpen}>
      <PopoverTrigger asChild><Button size="sm" variant="outline" disabled={busy || !items.length}><Plus data-icon="inline-start" />{t('lore.index.linkItem')}</Button></PopoverTrigger>
      <PopoverContent align="start" className="max-h-[var(--radix-popover-content-available-height)] w-80 max-w-[calc(100vw-2rem)] gap-0 p-0" aria-label={t('lore.index.linkItem')}>
        <div className="shrink-0 p-2"><InputGroup><InputGroupInput value={search} onChange={e => setSearch(e.target.value)} placeholder={t('lore.index.searchItems')} aria-label={t('lore.index.searchItems')} disabled={busy} /><InputGroupAddon><Search /></InputGroupAddon></InputGroup></div>
        <div className="min-h-0 max-h-72 overflow-y-auto p-1">
          <FieldGroup className="gap-0">{matches.map(item => <Field key={item.id} orientation="horizontal"><FieldLabel className="flex min-w-0 flex-1 cursor-pointer gap-2 rounded-sm p-2 hover:bg-muted"><Checkbox checked={selected.has(item.id)} disabled={busy} onCheckedChange={c => setSelected(cur => toggleSet(cur, item.id, Boolean(c)))} /><span className="min-w-0 flex-1 break-words">{item.name}</span>{!item.enabled && <Badge variant="outline">{t('lore.references.disabled')}</Badge>}</FieldLabel></Field>)}</FieldGroup>
          {!matches.length && <p className="py-6 text-center text-sm text-muted-foreground">{t('lore.references.noMatches')}</p>}
        </div>
        <Separator />
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 p-3">
          <span className="text-xs text-muted-foreground" aria-live="polite">{t('lore.index.selectedCount', { count: selectedItems.length })}</span>
          <div className="flex gap-2"><Button size="sm" variant="ghost" disabled={busy} onClick={() => changeOpen(false)}>{t('common.cancel')}</Button><Button size="sm" disabled={busy || !selectedItems.length} onClick={() => void link()}>{t('lore.index.linkSelected')}</Button></div>
        </div>
      </PopoverContent>
    </Popover>
  )
}

function IndexGroupSection(props: {
  groupKey: string; projectId: string; groups: LoreIndexGroup[]; allItems: LoreItem[]; members: LoreItem[]; busy: boolean
  open: boolean; onOpenChange: (open: boolean) => void; onReorder: (ids: string[]) => void; onSelect: (id: string) => void; onUpdateItems: UpdateItems
} & ({ kind: 'custom'; group: LoreIndexGroup; mode: 'rich' | 'source'; onChange: (patch: Partial<LoreIndexGroup>) => void; onRemove: () => void; onLinkItems: (items: LoreItem[]) => Promise<string[]>; onSave: () => void }
  | { kind: 'automatic'; title: string; detail: LoreIndexDetail; onDetail: (detail: LoreIndexDetail) => void })) {
  const { t } = useTranslation(), [settings, setSettings] = useState(false), [selecting, setSelecting] = useState(false), { containerProps, activatorProps } = useIndexSortable(props.groupKey, props.busy)
  const isCustom = props.kind === 'custom', count = isCustom ? props.members.filter(i => i.enabled).length : props.members.length
  const multiSelectBtn = <Button variant="ghost" size="icon-sm" disabled={props.busy || !props.members.length} aria-label={t('lore.index.multiSelect')} title={t('lore.index.multiSelect')} aria-pressed={selecting} onClick={() => { setSelecting(!selecting); props.onOpenChange(true) }}><ListChecks /></Button>
  const grid = <IndexItemsGrid key={selecting ? 'selecting' : 'browse'} projectId={props.projectId} items={props.members} groups={props.groups} group={isCustom ? props.group : undefined} busy={props.busy} selecting={selecting} onDone={() => setSelecting(false)} onReorder={props.onReorder} onSelect={props.onSelect} onUpdate={props.onUpdateItems} />
  return (
    <IndexDisclosure {...containerProps} open={props.open} onOpenChange={e => { if (!e) setSelecting(false); props.onOpenChange(e) }} className="@container/lore-group min-w-0 rounded-lg border" data-testid={isCustom ? 'lore-index-section' : 'lore-index-auto-group'}
      header={isCustom ? (
        <div className="flex min-w-0 items-center gap-1 p-1">
          <CollapsibleTrigger asChild>
            <Button {...activatorProps} variant="ghost" className="min-w-0 flex-1 cursor-grab justify-start gap-2 px-2 text-left active:cursor-grabbing data-[state=closed]:[&>svg]:-rotate-90" aria-label={t('lore.index.toggleSection', { name: props.group.name })} title={`${props.group.name} · ${t('lore.index.memberCount', { count })} · ${t(`lore.index.detail.${props.group.default_detail}`)}`}>
              <ChevronDown className="size-4 shrink-0 transition-transform" /><span className="min-w-0 flex-1 truncate">{props.group.name}</span><Badge variant="secondary" title={t('lore.index.memberCount', { count })}>{count}</Badge><span className="hidden shrink-0 text-xs font-normal text-muted-foreground @sm/lore-group:inline">{t(`lore.index.detail.${props.group.default_detail}`)}</span>
            </Button>
          </CollapsibleTrigger>
          <div className="ml-auto flex shrink-0 items-center gap-1">
            <Popover open={settings} onOpenChange={setSettings}>
              <PopoverTrigger asChild><Button variant="ghost" size="icon-sm" aria-label={t('lore.index.editSection', { name: props.group.name })} title={t('lore.index.editSection', { name: props.group.name })}><Pencil /></Button></PopoverTrigger>
              <PopoverContent align="end" className="w-80 max-w-[calc(100vw-2rem)]"><FieldGroup className="gap-4"><Field><FieldLabel htmlFor={`title-${props.group.id}`}>{t('lore.index.sectionName')}</FieldLabel><Input id={`title-${props.group.id}`} value={props.group.name} onChange={e => props.onChange({ name: e.target.value })} /></Field><Field><FieldLabel htmlFor={`purpose-${props.group.id}`}>{t('lore.index.purpose')}</FieldLabel><Textarea id={`purpose-${props.group.id}`} value={props.group.purpose} onChange={e => props.onChange({ purpose: e.target.value })} placeholder={t('lore.index.purposeHint')} /></Field><Button variant="secondary" onClick={() => setSettings(false)}>{t('lore.index.done')}</Button></FieldGroup></PopoverContent>
            </Popover>
            <Button variant="ghost" size="icon-sm" aria-label={t('lore.index.removeSection', { name: props.group.name })} title={t('lore.index.removeSection', { name: props.group.name })} onClick={props.onRemove}><Trash2 /></Button>
            {multiSelectBtn}
          </div>
        </div>
      ) : (
        <div className="flex min-w-0 flex-wrap items-center gap-2 p-2">
          <CollapsibleTrigger asChild><Button {...activatorProps} variant="ghost" className="h-auto min-h-8 min-w-24 flex-1 cursor-grab justify-start gap-2 whitespace-normal py-1 text-left active:cursor-grabbing data-[state=closed]:[&>svg:first-child]:-rotate-90"><ChevronDown className="transition-transform" /><span className="min-w-0 flex-1 break-words">{props.title}</span><Wand2 aria-label={t('lore.index.automatic')} /><Badge variant="secondary">{count}</Badge></Button></CollapsibleTrigger>
          <div className="order-2 w-full @sm/lore-group:order-none @sm/lore-group:w-auto"><LoreIndexDetailToggle value={props.detail} label={t('lore.index.itemDetail', { name: props.title })} onChange={v => { if (v !== 'inherit') props.onDetail(v) }} /></div>
          {multiSelectBtn}
        </div>
      )}>
      {isCustom ? (
        <div className="flex min-w-0 flex-col gap-3 border-t p-3">
          {props.group.purpose && <p className="break-words text-xs leading-relaxed text-muted-foreground">{props.group.purpose}</p>}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2"><span className="text-xs text-muted-foreground">{t('lore.index.defaultDetail')}</span><LoreIndexDetailToggle value={props.group.default_detail} label={t('lore.index.defaultDetail')} onChange={d => { if (d !== 'inherit') props.onChange({ default_detail: d }) }} /></div>
            <IndexLinkItemsPopover items={props.allItems.filter(i => !props.members.some(m => m.id === i.id))} busy={props.busy} onLink={props.onLinkItems} />
          </div>
          {grid}
          {!props.members.length && <p className="text-xs text-muted-foreground">{t('lore.index.noMembers')}</p>}
          <IndexDisclosure defaultOpen={Boolean(props.group.body_markdown.trim())} className="min-w-0" contentClassName="pt-2" header={<CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="h-auto min-h-8 w-full justify-between py-1 data-[state=closed]:[&>svg]:-rotate-90">{t('lore.index.body')}<ChevronDown className="transition-transform" /></Button></CollapsibleTrigger>}>
            <LoreMarkdownEditor projectId={props.projectId} items={props.allItems} onOpenReference={name => { const item = props.allItems.find(i => i.name === name); if (item) props.onSelect(item.id) }} value={props.group.body_markdown} onChange={body_markdown => props.onChange({ body_markdown })} mode={props.mode} aria-label={t('lore.index.bodyFor', { name: props.group.name })} className="rounded-md border px-3 py-2 [&_.tiptap]:min-h-12!" onSaveShortcut={props.onSave} />
          </IndexDisclosure>
        </div>
      ) : <div className="min-w-0 border-t p-3">{grid}</div>}
    </IndexDisclosure>
  )
}

/** Grouped index editor with an always-running preview. */
export function LoreIndexDocument({ projectId, items, headerActionsTarget, onSelect, onChanged, onFlushHandlerChange }: {
  projectId: string; items: LoreItem[]; headerActionsTarget: HTMLDivElement | null; onSelect: (id: string) => void; onChanged: (item: LoreItem) => void; onFlushHandlerChange: (handler: (() => Promise<boolean>) | null) => void
}) {
  const { t, i18n } = useTranslation(), client = useQueryClient(), query = useLoreIndex(projectId), { sections } = useLoreCategories(projectId)
  const [draft, setDraft] = useState<IndexDraft | null>(null), [baseline, setBaseline] = useState<IndexDraft | null>(null), refs = useRef({ draft, baseline }); refs.current = { draft, baseline }
  const [mode, setMode] = useState<'rich' | 'source'>('rich'), [pane, setPane] = useState('document'), [previewVisible, setPreviewVisible] = useState(true)
  const [previewFormat, setPreviewFormat] = useState('read'), [compact, setCompact] = useState(false), [expandedGroups, setExpandedGroups] = useState<Set<string>>(new Set())
  const [removeGroup, setRemoveGroup] = useState<LoreIndexGroup | null>(null), [busy, setBusy] = useState(false)
  const [preview, setPreview] = useState<Preview | null>(null), [previewPending, setPreviewPending] = useState(true), [previewError, setPreviewError] = useState(false)
  const panelLayout = usePersistedPanelLayout({ storageKey: 'denova:lore-index:layout', panelIds: ['lore-index-editor-pane', 'lore-index-preview-pane'] })
  const [wideLayout, setWideLayout] = useState(panelLayout.defaultLayout), editor = useRef<HTMLDivElement>(null), previewScrollRef = useRef<HTMLDivElement>(null)

  const guide = draft?.guide, valid = (guide?.groups ?? []).every(g => g.name.trim()) && new Set((guide?.groups ?? []).map(g => g.name.trim().toLowerCase())).size === (guide?.groups.length ?? 0)
  const reportError = useCallback((error: unknown) => { console.error('[lore-index] save failed', { projectId, error }); toast.error(error instanceof Error ? error.message : t('editor.saveFailed')) }, [projectId, t])

  const autosave = useAutoSave<IndexDraft, { guide: LoreIndexGuide }, IndexDraft>({
    draft, baseline, active: Boolean(draft), valid, scopeKey: projectId, makePayload: v => ({ guide: v.guide }), signature: v => JSON.stringify(v.guide),
    save: async (_id, payload, rev) => toDraft(await updateLoreIndex(projectId, payload.guide, rev ?? '')), baselineFromSaved: s => s,
    rebase: { kind: 'json', resource: 'lore_index', scope: projectId, loadLatest: async () => { const l = toDraft(await getLoreIndex(projectId)); return { value: l, revision: l.updated_at } } },
    onSaved: (saved, _m, submitted) => { const next = rebaseJSONValue(submitted, refs.current.draft ?? submitted, saved); refs.current = { draft: next, baseline: saved }; setDraft(next); setBaseline(saved); client.setQueryData(loreIndexKey(projectId), { guide: saved.guide, revision: saved.updated_at }); notifyLoreUpdated({ projectId, source: 'lore-index' }) },
    onAutoSaveError: reportError,
  })

  useEffect(() => {
    if (!query.data) return
    const canonical = toDraft(query.data)
    if (refs.current.baseline?.updated_at === canonical.updated_at) return
    let cancelled = false
    void (async () => {
      const { baseline: prev, draft: local } = refs.current
      let nextGuide = prev && local ? await rebaseJSONWithRecovery({ resource: 'lore_index', scope: projectId, id: 'index', baseline: { revision: prev.updated_at, value: prev.guide }, local: { revision: local.updated_at, value: local.guide }, external: { revision: canonical.updated_at, value: canonical.guide } }) : canonical.guide
      if (cancelled) return
      if (local && refs.current.draft && refs.current.draft !== local) nextGuide = rebaseJSONValue(local.guide, refs.current.draft.guide, nextGuide)
      const next = { ...canonical, guide: nextGuide }
      refs.current = { draft: next, baseline: canonical }; setDraft(next); setBaseline(canonical)
    })().catch(reportError)
    return () => { cancelled = true }
  }, [projectId, query.data, reportError])

  const flush = useCallback(async () => { if (!refs.current.draft) return !query.isError; if (!valid) { toast.error(t('lore.index.invalid')); return false } try { await autosave.saveNow('manual'); return true } catch (error) { reportError(error); return false } }, [autosave.saveNow, query.isError, reportError, t, valid])
  useEffect(() => { onFlushHandlerChange(flush); return () => onFlushHandlerChange(null) }, [flush, onFlushHandlerChange])
  useEffect(() => {
    if (!projectId) return
    return registerDirtyDraftGuard({
      workspace: projectId,
      fileName: 'setting/lore/index.json',
      hasUnsavedChanges: () => autosave.hasUnsavedChanges(),
      flush,
      discard: () => {
        autosave.cancelPending()
        const base = refs.current.baseline
        if (!base) return
        refs.current.draft = base
        setDraft(base)
      },
    })
  }, [autosave.cancelPending, autosave.hasUnsavedChanges, flush, projectId])

  useEffect(() => {
    if (!guide) return
    let cancelled = false; setPreviewPending(true)
    const timer = setTimeout(() => { void previewLoreIndex(projectId, guide).then(r => { if (!cancelled) { setPreview(r); setPreviewError(false) } }).catch(cause => { if (!cancelled) { console.error('[lore-index] live preview failed', { projectId, cause }); setPreviewError(true) } }).finally(() => { if (!cancelled) setPreviewPending(false) }) }, 200)
    return () => { cancelled = true; clearTimeout(timer) }
  }, [projectId, guide, items, query.data?.revision])

  const containerRef = useCallback((node: HTMLDivElement | null) => {
    if (!node) return
    const update = (w: number) => { if (w > 0) setCompact(w < 768) }
    update(node.clientWidth); let frame = 0
    const obs = new ResizeObserver(([e]) => { cancelAnimationFrame(frame); frame = requestAnimationFrame(() => update(e.contentRect.width)) })
    obs.observe(node); return () => { obs.disconnect(); cancelAnimationFrame(frame) }
  }, [])

  const openRef = useCallback((name: string) => { const item = items.find(i => i.name.toLowerCase() === name.toLowerCase()); if (item) onSelect(item.id) }, [items, onSelect])
  const setGuide = (next: LoreIndexGuide) => setDraft(prev => (prev ? { ...prev, guide: next } : prev))
  if (!guide) return query.isError ? <div className="flex flex-col gap-3 p-6"><InlineErrorNotice message={t('lore.index.loadFailed')} /><Button onClick={() => void query.refetch()}>{t('common.retry')}</Button></div> : <LoadingState label={t('common.loading')} className="h-full" />

  const addGroup = () => {
    let n = guide.groups.length + 1, name = t('lore.index.newSection', { number: n })
    while (guide.groups.some(g => g.name === name)) name = t('lore.index.newSection', { number: ++n })
    const id = randomUUID()
    setGuide({ ...guide, groups: [...guide.groups, { id, name, purpose: '', body_markdown: '', default_detail: 'name' }] })
    setExpandedGroups(cur => toggleSet(cur, `custom:${id}`, true)); setPane('document')
    requestAnimationFrame(() => Array.from(editor.current?.querySelectorAll('[data-testid="lore-index-section"]') ?? []).at(-1)?.scrollIntoView({ block: 'nearest' }))
  }

  const updateItems: UpdateItems = async (entries, action) => {
    setBusy(true); const savedIDs: string[] = []
    try {
      if (!(await flush())) return savedIDs
      for (const item of entries) {
        try {
          const payload = loreAutosavePayload(loreAutosaveDraft(item))
          if (action.kind === 'load-mode') payload.load_mode = action.value
          else if (action.kind === 'enabled') payload.enabled = action.value
          else if (action.kind === 'link') { if (item.index_memberships?.some(m => m.group_id === action.groupID)) { savedIDs.push(item.id); continue } payload.index_memberships = [...(item.index_memberships ?? []), { group_id: action.groupID, detail: 'inherit' }] }
          else { const next = (item.index_memberships ?? []).filter(m => m.group_id !== action.groupID); if (action.detail !== 'remove') next.push({ group_id: action.groupID, detail: action.detail }); payload.index_memberships = next }
          const saved = await updateProjectLoreItem(projectId, item.id, payload, item.updated_at); onChanged(saved); savedIDs.push(saved.id)
        } catch (error) { console.error('[lore-index] item update failed', { projectId, itemID: item.id, action, error }); if (entries.length === 1) toast.error(t('editor.saveFailed')) }
      }
      if (entries.length > 1 && savedIDs.length < entries.length) toast.error(t('lore.index.updateFailedCount', { count: entries.length - savedIDs.length }))
      if (savedIDs.length) { console.info('[lore-index] items updated', { projectId, action, saved: savedIDs.length, total: entries.length }); notifyLoreUpdated({ projectId, source: 'lore-index' }) }
      return savedIDs
    } finally { setBusy(false) }
  }

  const groups = orderIndexEntries([...guide.groups.map(group => ({ key: `custom:${group.id}`, kind: 'custom' as const, group })), ...(preview?.automatic_groups ?? []).map(group => ({ key: `automatic:${group.key}`, kind: 'automatic' as const, group }))], guide.group_order, e => e.key)
  const allExpanded = groups.length > 0 && groups.every(g => expandedGroups.has(g.key)), itemsByID = new Map(items.map(i => [i.id, i]))
  const groupItems = (key: string, ids: string[]) => orderIndexEntries(ids.flatMap(id => { const item = itemsByID.get(id); return item ? [item] : [] }), guide.item_order?.[key], i => i.id)
  const previewOpen = compact ? pane === 'preview' : previewVisible, markdown = preview?.markdown ?? '', previewFailed = previewError || preview?.over_budget
  const tokenEstimate = preview ? t('lore.index.estimatedTokens', { value: new Intl.NumberFormat(i18n.language).format(preview.token_estimate) }) : ''
  const paneProps = (id: string, visible: boolean, side: 'left' | 'right', minW: string, fallback: string, activePane: string) => ({
    id, visible, side, minSize: compact ? (pane === activePane ? '100%' : '0px') : minW, restorationKey: compact ? 'compact' : 'wide', initialExpandSize: compact ? '100%' : resolvePanelInitialSize(wideLayout, id, fallback),
  })

  return (
    <div ref={containerRef} className="@container flex h-full min-h-0 min-w-0 flex-col bg-background" data-testid="lore-index-document">
      {headerActionsTarget && createPortal(<>
        <AutosaveStatusIndicator status={autosave.status} error={autosave.error} showSavedLabel={false} onRetry={() => void flush()} />
        <Button variant="ghost" size="icon-sm" aria-label={t(previewOpen ? 'lore.index.hidePreview' : 'lore.index.showPreview')} title={t(previewOpen ? 'lore.index.hidePreview' : 'lore.index.showPreview')} aria-expanded={previewOpen} aria-controls="lore-index-preview-pane" onClick={() => (compact ? setPane(previewOpen ? 'document' : 'preview') : setPreviewVisible(v => !v))}>{previewOpen ? <PanelRightClose /> : <PanelRightOpen />}</Button>
      </>, headerActionsTarget)}
      <PanelMotionGroup orientation="horizontal" disabled={compact} motionSuspended={compact} defaultLayout={panelLayout.defaultLayout} onLayoutChanged={layout => { if (!compact && previewVisible && panelLayout.persistUserLayout(layout)) setWideLayout(layout) }} className="relative min-h-0 min-w-0 flex-1">
        <CollapsibleResizablePanel {...paneProps('lore-index-editor-pane', !compact || pane === 'document', 'left', '320px', '52%', 'document')}>
          <div className="relative h-full min-h-0 min-w-0">
            <div ref={editor} className="h-full min-h-0 min-w-0 overflow-y-auto" data-testid="lore-index-editor">
              <article className="mx-auto flex w-full min-w-0 max-w-4xl flex-col gap-5 p-3 @3xl:p-4">
                {!valid && <InlineErrorNotice message={t('lore.index.invalid')} />}
                <IndexDisclosure defaultOpen={Boolean(guide.intro_markdown.trim())} className="min-w-0 rounded-lg border" contentClassName="border-t p-3" header={
                  <div className="flex min-w-0 flex-wrap items-center gap-2 p-2">
                    <CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="h-auto min-h-8 min-w-0 flex-1 justify-start py-1 data-[state=closed]:[&>svg]:-rotate-90"><ChevronDown className="transition-transform" />{t('lore.index.intro')}</Button></CollapsibleTrigger>
                    <ToggleGroup type="single" value={mode} onValueChange={v => { if (v) setMode(v as typeof mode) }} aria-label={t('lore.index.editMode')}><ToggleGroupItem value="rich">{t('lore.index.rich')}</ToggleGroupItem><ToggleGroupItem value="source">{t('lore.index.source')}</ToggleGroupItem></ToggleGroup>
                  </div>
                }>
                  <p className="mb-2 text-xs leading-relaxed text-muted-foreground">{t('lore.index.introHint')}</p>
                  <LoreMarkdownEditor projectId={projectId} items={items} onOpenReference={openRef} value={guide.intro_markdown} onChange={intro_markdown => setGuide({ ...guide, intro_markdown })} mode={mode} aria-label={t('lore.index.intro')} className="rounded-md border px-3 py-2 [&_.tiptap]:min-h-16!" onSaveShortcut={() => void flush()} />
                </IndexDisclosure>
                <section className="flex min-w-0 flex-col gap-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2"><Layers className="size-4 text-muted-foreground" /><h2 className="text-sm font-medium">{t('lore.index.groups')}</h2><Badge variant="secondary">{groups.length}</Badge></div>
                    <div className="ml-auto flex items-center gap-1">
                      {groups.length > 0 && <Button type="button" variant="outline" size="sm" onClick={() => setExpandedGroups(new Set(allExpanded ? [] : groups.map(g => g.key)))}>{allExpanded ? <ChevronsDownUp data-icon="inline-start" /> : <ChevronsUpDown data-icon="inline-start" />}{t(allExpanded ? 'lore.index.collapseAll' : 'lore.index.expandAll')}</Button>}
                      <Button size="sm" aria-label={t('lore.index.addSection')} title={t('lore.index.addSection')} onClick={addGroup}><Plus data-icon="inline-start" /><span className="hidden @sm:inline">{t('lore.index.addSection')}</span></Button>
                    </div>
                  </div>
                  <p className="text-xs leading-relaxed text-muted-foreground">{t('lore.index.sortHint')}</p>
                  {!groups.length && <Empty className="gap-3 border border-dashed p-4 md:p-4"><EmptyHeader className="gap-1"><EmptyTitle>{t(items.some(i => i.enabled) ? 'lore.index.emptyTitle' : 'lore.index.noItemsTitle')}</EmptyTitle><EmptyDescription>{t('lore.index.emptyHint')}</EmptyDescription></EmptyHeader><Button variant="outline" size="sm" onClick={addGroup}><Plus data-icon="inline-start" />{t('lore.index.addFirst')}</Button></Empty>}
                  <LoreIndexSortArea ids={groups.map(g => g.key)} layout="list" onReorder={ids => { setGuide({ ...guide, group_order: mergeIndexOrder(guide.group_order, ids) }); console.info('[lore-index] group order changed', { projectId, groups: ids.length }) }}>
                    {groups.map(entry => {
                      const shared = { groupKey: entry.key, projectId, busy, groups: guide.groups, allItems: items, onUpdateItems: updateItems, onSelect, open: expandedGroups.has(entry.key), onOpenChange: (open: boolean) => setExpandedGroups(cur => toggleSet(cur, entry.key, open)), onReorder: (ids: string[]) => { setGuide({ ...guide, item_order: { ...guide.item_order, [entry.key]: mergeIndexOrder(guide.item_order?.[entry.key], ids) } }); console.info('[lore-index] item order changed', { projectId, group: entry.key, items: ids.length }) } }
                      if (entry.kind === 'custom') return <IndexGroupSection key={entry.key} {...shared} kind="custom" group={entry.group} members={groupItems(entry.key, preview?.custom_item_ids[entry.group.id] ?? []).filter(i => i.index_memberships?.some(m => m.group_id === entry.group.id))} mode={mode} onChange={patch => setGuide({ ...guide, groups: guide.groups.map(g => (g.id === entry.group.id ? { ...g, ...patch } : g)) })} onRemove={() => setRemoveGroup(entry.group)} onLinkItems={entries => updateItems(entries, { kind: 'membership', groupID: entry.group.id, detail: 'inherit' })} onSave={() => void flush()} />
                      const cat = sections.find(s => s.id === entry.group.category_id), title = entry.group.load_mode === 'resident' ? t('lore.index.loadMode.resident') : `${cat?.name || t(cat?.labelKey ?? 'lore.type.world')} · ${t(`lore.index.loadMode.${entry.group.load_mode}`)}`
                      return <IndexGroupSection key={entry.key} {...shared} kind="automatic" title={title} members={groupItems(entry.key, entry.group.item_ids)} detail={guide.automatic_details?.[entry.group.key] ?? entry.group.default_detail} onDetail={detail => setGuide({ ...guide, automatic_details: { ...guide.automatic_details, [entry.group.key]: detail } })} />
                    })}
                  </LoreIndexSortArea>
                </section>
              </article>
            </div>
            <ScrollToTopButton scrollRef={editor} />
          </div>
        </CollapsibleResizablePanel>
        <CollapsiblePanelSeparator visible={!compact && previewVisible} aria-label={t('lore.index.resizePreview')} className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none" {...panelLayout.resizeHandleIntentProps} />
        <CollapsibleResizablePanel {...paneProps('lore-index-preview-pane', previewOpen, 'right', '280px', '48%', 'preview')} defaultSize="48%">
          <aside className="@container/lore-preview flex h-full min-h-0 min-w-0 flex-col bg-muted/20" aria-label={t('lore.index.preview')} data-testid="lore-index-live-preview" aria-busy={previewPending}>
            <header className="flex min-w-0 shrink-0 items-center gap-2 border-b px-3 py-2">
              <h2 className="hidden shrink-0 text-sm font-semibold @xl/lore-preview:block" title={t('lore.index.previewHint')}>{t('lore.index.preview')}</h2>
              <ToggleGroup className="shrink-0" size="sm" spacing={1} type="single" value={previewFormat} onValueChange={v => { if (v) setPreviewFormat(v) }} aria-label={t('lore.index.previewFormat')}>
                <ToggleGroupItem value="read" aria-label={t('lore.index.rendered')} title={t('lore.index.rendered')}><Eye /><span className="hidden @md/lore-preview:inline">{t('lore.index.rendered')}</span></ToggleGroupItem>
                <ToggleGroupItem value="source" aria-label={t('lore.index.source')} title={t('lore.index.source')}><FileCode2 /><span className="hidden @md/lore-preview:inline">{t('lore.index.source')}</span></ToggleGroupItem>
              </ToggleGroup>
              <div className="ml-auto flex min-w-0 flex-1 items-center justify-end gap-1">
                <span className="shrink-0 text-muted-foreground" title={t(previewPending ? 'lore.index.updating' : 'lore.index.live')}><RefreshCw className="size-3.5 data-[pending=true]:animate-spin" data-pending={previewPending} aria-label={t(previewPending ? 'lore.index.updating' : 'lore.index.live')} /></span>
                {preview && !previewFailed && <span className="min-w-0 truncate text-xs tabular-nums text-muted-foreground" title={tokenEstimate} data-testid="lore-index-token-estimate">{tokenEstimate}</span>}
                <ContextCopyButton content={previewFailed ? '' : markdown} label={t('lore.index.copy')} copiedLabel={t('common.copied')} failedLabel={t('lore.index.copyFailed')} />
              </div>
            </header>
            <div className="relative min-h-0 flex-1">
              <div ref={previewScrollRef} className="h-full overflow-y-auto p-5" data-testid="lore-index-preview">
                {previewFailed ? <InlineErrorNotice message={t(preview?.over_budget ? 'lore.index.overBudget' : 'lore.index.previewFailed')} /> : !preview ? <div className="flex flex-col gap-4"><Skeleton className="h-6 w-1/2" /><Skeleton className="h-24 w-full" /></div> : !markdown ? <p className="text-sm text-muted-foreground">{t('lore.index.previewEmpty')}</p> : previewFormat === 'source' ? <pre className="whitespace-pre-wrap break-words font-mono text-xs leading-relaxed">{markdown}</pre> : <ThemedMarkdownRenderer content={markdown} className="break-words text-sm [&_h1]:text-xl! [&_h2]:text-base! [&_h3]:text-sm! [&_p]:text-sm! [&_li]:text-sm! [&_blockquote]:text-muted-foreground!" />}
              </div>
              <ScrollToTopButton scrollRef={previewScrollRef} />
            </div>
          </aside>
        </CollapsibleResizablePanel>
      </PanelMotionGroup>
      <ConfirmDialog open={Boolean(removeGroup)} onOpenChange={open => { if (!open) setRemoveGroup(null) }} title={t('lore.index.removeSection', { name: removeGroup?.name })} description={t('lore.index.removeHint')} confirmLabel={t('common.delete')} tone="danger" onConfirm={() => { setGuide({ ...guide, groups: guide.groups.filter(g => g.id !== removeGroup?.id) }); setRemoveGroup(null) }} />
    </div>
  )
}

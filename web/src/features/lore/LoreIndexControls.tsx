import { useId, useState, type ComponentProps, type ReactNode } from 'react'
import { useControllableState } from '@radix-ui/react-use-controllable-state'
import { ChevronDown, ListChecks, MoreHorizontal, Pencil, Plus, Search, Trash2, Wand2 } from 'lucide-react'
import { AnimatePresence, motion, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Field, FieldContent, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { novaEase } from '@/features/motion/motion-tokens'
import type { LoreIndexDetail, LoreIndexGroup, LoreIndexMembership, LoreItem } from '@/lib/api-client/types'
import { cn } from '@/lib/utils'
import { LORE_CARD_LAYOUTS, LoreItemCard } from './LoreCard'
import { LoreIndexDetailToggle } from './LoreIndexMemberships'
import { LoreIndexSortArea, LoreIndexSortableCard, useIndexSortable } from './LoreIndexSorting'
import { LoreMarkdownEditor } from './LoreMarkdownEditor'
import { LOAD_MODE_OPTIONS } from './options'

export type LoreIndexItemAction =
  | { kind: 'load-mode'; value: LoreItem['load_mode'] }
  | { kind: 'enabled'; value: boolean }
  | { kind: 'link'; groupID: string }
  | { kind: 'membership'; groupID: string; detail: LoreIndexMembership['detail'] | 'remove' }

type UpdateItems = (items: LoreItem[], action: LoreIndexItemAction) => Promise<string[]>

/** Index disclosures share one height transition; exiting content immediately becomes inert. */
export function LoreIndexDisclosure({ open, defaultOpen = false, onOpenChange, header, contentClassName, children, ...props }: Omit<ComponentProps<typeof Collapsible>, 'asChild'> & {
  header: ReactNode; contentClassName?: string
}) {
  const [expanded, setExpanded] = useControllableState({ prop: open, defaultProp: defaultOpen, onChange: onOpenChange })
  const reducedMotion = useReducedMotionConfig()
  return (
    <Collapsible {...props} open={expanded} onOpenChange={setExpanded}>
      {header}
      <CollapsibleContent forceMount aria-hidden={!expanded} inert={!expanded}>
        {reducedMotion ? expanded && <div className={contentClassName}>{children}</div> : (
          <AnimatePresence initial={false}>
            {expanded && (
              <motion.div className="min-w-0 overflow-hidden" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.2, ease: novaEase }}>
                <div className={contentClassName}>{children}</div>
              </motion.div>
            )}
          </AnimatePresence>
        )}
      </CollapsibleContent>
    </Collapsible>
  )
}

function LoadingOptions({ items, groups, group, busy, label, trigger, onUpdate }: {
  items: LoreItem[]; groups: LoreIndexGroup[]; group?: LoreIndexGroup; busy: boolean; label: string; trigger: 'card' | 'batch'; onUpdate: UpdateItems
}) {
  const { t } = useTranslation()
  const enabledID = useId()
  const [open, setOpen] = useState(false)
  const single = items.length === 1 ? items[0] : undefined
  const enabled = items.every(i => i.enabled)
  const mixedEnabled = !enabled && items.some(i => i.enabled)
  const loadMode = items.every(i => i.load_mode === items[0]?.load_mode) ? items[0]?.load_mode ?? '' : ''
  const detail = single?.index_memberships?.find(m => m.group_id === group?.id)?.detail
  const update = async (action: LoreIndexItemAction) => { if ((await onUpdate(items, action)).length === items.length) setOpen(false) }

  return (
    <Popover open={open} onOpenChange={v => { if (!busy) setOpen(v) }}>
      <PopoverTrigger asChild>
        <Button variant="ghost" size={trigger === 'card' ? 'icon-sm' : 'sm'} disabled={busy || !items.length} aria-label={label} title={label}
          className={cn(trigger === 'card' && 'bg-background/90 shadow-sm transition-opacity [@media(hover:hover)]:opacity-0 group-hover/card:opacity-100 group-focus-within/card:opacity-100 data-[state=open]:opacity-100')}>
          <MoreHorizontal />{trigger === 'batch' && label}
        </Button>
      </PopoverTrigger>
      <PopoverContent data-index-control align="end" className="w-80 max-w-[calc(100vw-2rem)] max-h-[var(--radix-popover-content-available-height)] overflow-y-auto" aria-label={label} onClick={e => e.stopPropagation()}>
        <FieldGroup className="gap-3">
          <Field orientation="horizontal" data-disabled={busy}>
            <FieldContent className="min-w-0">
              <FieldLabel htmlFor={enabledID}>{t('settingPanel.field.enabled')}</FieldLabel>
              <FieldDescription>{t(mixedEnabled ? 'lore.index.mixedEnabled' : enabled ? 'settingPanel.enabled' : 'settingPanel.disabled')}</FieldDescription>
            </FieldContent>
            {mixedEnabled && <Button size="sm" variant="ghost" disabled={busy} onClick={() => void update({ kind: 'enabled', value: false })}>{t('settingPanel.disabled')}</Button>}
            <Switch id={enabledID} checked={enabled} disabled={busy} aria-label={t('settingPanel.field.enabled')} onCheckedChange={value => void update({ kind: 'enabled', value })} />
          </Field>
          <Field>
            <FieldLabel>{t('settingPanel.field.loadMode')}</FieldLabel>
            <ToggleGroup type="single" variant="outline" spacing={1} value={loadMode} disabled={busy} aria-label={t('settingPanel.field.loadMode')} className="w-full flex-wrap"
              onValueChange={v => { if (v) void update({ kind: 'load-mode', value: v as LoreItem['load_mode'] }) }}>
              {LOAD_MODE_OPTIONS.map(({ value }) => <ToggleGroupItem key={value} value={value} className="min-w-0 flex-1 px-2">{t(`lore.index.loadMode.${value}`)}</ToggleGroupItem>)}
            </ToggleGroup>
            <FieldDescription>{t('lore.index.loadModeHint')}</FieldDescription>
          </Field>
          {group && (
            <Field>
              <FieldLabel>{t('lore.index.entryDetail')}</FieldLabel>
              <Select value={detail ?? ''} disabled={busy} onValueChange={v => void update({ kind: 'membership', groupID: group.id, detail: v as LoreIndexMembership['detail'] })}>
                <SelectTrigger className="w-full" aria-label={t('lore.index.entryDetail')}><SelectValue placeholder={t('lore.index.chooseValue')} /></SelectTrigger>
                <SelectContent data-index-control><SelectGroup>
                  <SelectItem value="inherit">{t('lore.index.inherit', { detail: t(`lore.index.detail.${group.default_detail}`) })}</SelectItem>
                  {(['name', 'brief', 'full'] as const).map(v => <SelectItem key={v} value={v}>{t(`lore.index.detail.${v}`)}</SelectItem>)}
                </SelectGroup></SelectContent>
              </Select>
            </Field>
          )}
          {groups.some(c => c.id !== group?.id) && (
            <Field>
              <FieldLabel>{t('lore.index.addToGroup')}</FieldLabel>
              <Select value="" disabled={busy} onValueChange={groupID => void update({ kind: 'link', groupID })}>
                <SelectTrigger className="w-full" aria-label={t('lore.index.addToGroup')}><SelectValue placeholder={t('lore.index.chooseGroup')} /></SelectTrigger>
                <SelectContent data-index-control><SelectGroup>{groups.filter(c => c.id !== group?.id).map(c => <SelectItem key={c.id} value={c.id} className="max-w-72 break-all whitespace-normal">{c.name}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
            </Field>
          )}
          {group && <Button variant="outline" disabled={busy} onClick={() => void update({ kind: 'membership', groupID: group.id, detail: 'remove' })}>{t('lore.index.removeFromGroup')}</Button>}
        </FieldGroup>
      </PopoverContent>
    </Popover>
  )
}

function LoreIndexItems({ projectId, items, groups, group, busy, selecting, onDone, onReorder, onSelect, onUpdate }: {
  projectId: string; items: LoreItem[]; groups: LoreIndexGroup[]; group?: LoreIndexGroup; busy: boolean
  selecting: boolean; onDone: () => void; onReorder: (ids: string[]) => void; onSelect: (id: string) => void; onUpdate: UpdateItems
}) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const selectedItems = items.filter(i => selected.has(i.id))
  const toggle = (id: string) => {
    if (busy) return
    setSelected(cur => { const next = new Set(cur); if (next.has(id)) next.delete(id); else next.add(id); return next })
  }
  const updateSelected: UpdateItems = async (entries, action) => {
    const saved = await onUpdate(entries, action)
    setSelected(cur => new Set([...cur].filter(id => !saved.includes(id))))
    return saved
  }
  return (
    <div className="flex min-w-0 flex-col gap-2" data-testid="lore-index-items">
      {selecting && (
        <div className="flex min-w-0 flex-wrap items-center gap-1">
          <span className="mr-auto text-xs text-muted-foreground" aria-live="polite">{t('lore.index.selectedCount', { count: selectedItems.length })}</span>
          <Button size="sm" variant="ghost" disabled={busy || !items.length} onClick={() => setSelected(new Set(selectedItems.length === items.length ? [] : items.map(i => i.id)))}>
            {t(selectedItems.length === items.length ? 'lore.index.clearSelection' : 'lore.index.selectAll')}
          </Button>
          <LoadingOptions items={selectedItems} groups={groups} group={group} busy={busy} trigger="batch" label={t('lore.index.batchActions')} onUpdate={updateSelected} />
          <Button size="sm" variant="ghost" disabled={busy} onClick={onDone}>{t('lore.index.done')}</Button>
        </div>
      )}
      <LoreIndexSortArea ids={items.map(i => i.id)} layout="grid" onReorder={onReorder}>
        <div className={cn('grid min-w-0', LORE_CARD_LAYOUTS.small)}>
          {items.map(item => (
            <LoreIndexSortableCard key={item.id} id={item.id} name={item.name} disabled={busy || selecting}>
              <LoreItemCard projectId={projectId} item={item} cardSize="small" selected={selecting && selected.has(item.id)}
                onSelect={() => { if (!busy) { if (selecting) toggle(item.id); else onSelect(item.id) } }}
                coverAction={selecting
                  ? <div className="flex size-8 items-center justify-center rounded-md bg-background/90 shadow-sm"><Checkbox checked={selected.has(item.id)} disabled={busy} onCheckedChange={() => toggle(item.id)} aria-label={t('lore.library.selectItem', { name: item.name })} /></div>
                  : <>{!item.enabled && <Badge variant="outline" className="bg-background/90">{t('lore.references.disabled')}</Badge>}<LoadingOptions items={[item]} groups={groups} group={group} busy={busy} trigger="card" label={t('lore.index.loadingOptionsFor', { name: item.name })} onUpdate={onUpdate} /></>} />
            </LoreIndexSortableCard>
          ))}
        </div>
      </LoreIndexSortArea>
    </div>
  )
}

function LoreIndexLinkItems({ items, busy, onLink }: { items: LoreItem[]; busy: boolean; onLink: (items: LoreItem[]) => Promise<string[]> }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const selectedItems = items.filter(i => selected.has(i.id))
  const matches = items.filter(i => [i.name, ...(i.keywords ?? []), ...(i.tags ?? [])].some(v => v.toLowerCase().includes(search.trim().toLowerCase())))
  const changeOpen = (v: boolean) => { if (!busy) { setOpen(v); setSearch(''); setSelected(new Set()) } }
  const link = async () => {
    const saved = new Set(await onLink(selectedItems))
    const remaining = new Set(selectedItems.filter(i => !saved.has(i.id)).map(i => i.id))
    setSelected(remaining)
    if (!remaining.size) setOpen(false)
  }
  return (
    <Popover open={open} onOpenChange={changeOpen}>
      <PopoverTrigger asChild><Button size="sm" variant="outline" disabled={busy || !items.length}><Plus data-icon="inline-start" />{t('lore.index.linkItem')}</Button></PopoverTrigger>
      <PopoverContent align="start" className="max-h-[var(--radix-popover-content-available-height)] w-80 max-w-[calc(100vw-2rem)] gap-0 p-0" aria-label={t('lore.index.linkItem')}>
        <div className="shrink-0 p-2">
          <InputGroup><InputGroupInput value={search} onChange={e => setSearch(e.target.value)} placeholder={t('lore.index.searchItems')} aria-label={t('lore.index.searchItems')} disabled={busy} /><InputGroupAddon><Search /></InputGroupAddon></InputGroup>
        </div>
        <div className="min-h-0 max-h-72 overflow-y-auto p-1">
          <FieldGroup className="gap-0">
            {matches.map(item => (
              <Field key={item.id} orientation="horizontal">
                <FieldLabel className="flex min-w-0 flex-1 cursor-pointer gap-2 rounded-sm p-2 hover:bg-muted">
                  <Checkbox checked={selected.has(item.id)} disabled={busy} onCheckedChange={checked => setSelected(cur => { const next = new Set(cur); if (checked) next.add(item.id); else next.delete(item.id); return next })} />
                  <span className="min-w-0 flex-1 break-words">{item.name}</span>
                  {!item.enabled && <Badge variant="outline">{t('lore.references.disabled')}</Badge>}
                </FieldLabel>
              </Field>
            ))}
          </FieldGroup>
          {!matches.length && <p className="py-6 text-center text-sm text-muted-foreground">{t('lore.references.noMatches')}</p>}
        </div>
        <Separator />
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 p-3">
          <span className="text-xs text-muted-foreground" aria-live="polite">{t('lore.index.selectedCount', { count: selectedItems.length })}</span>
          <div className="flex gap-2">
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => changeOpen(false)}>{t('common.cancel')}</Button>
            <Button size="sm" disabled={busy || !selectedItems.length} onClick={() => void link()}>{t('lore.index.linkSelected')}</Button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  )
}

export function LoreIndexSection({ projectId, group, groups, items, members, mode, busy, open, onOpenChange, onChange, onReorder, onRemove, onSelect, onUpdateItems, onLinkItems, onSave }: {
  projectId: string; group: LoreIndexGroup; groups: LoreIndexGroup[]; items: LoreItem[]; members: LoreItem[]; mode: 'rich' | 'source'; busy: boolean
  open: boolean; onOpenChange: (open: boolean) => void; onChange: (patch: Partial<LoreIndexGroup>) => void
  onReorder: (ids: string[]) => void; onRemove: () => void; onSelect: (id: string) => void; onUpdateItems: UpdateItems
  onLinkItems: (items: LoreItem[]) => Promise<string[]>; onSave: () => void
}) {
  const { t } = useTranslation()
  const [settings, setSettings] = useState(false)
  const [selecting, setSelecting] = useState(false)
  const { containerProps, activatorProps } = useIndexSortable(`custom:${group.id}`, busy)
  const enabledCount = members.filter(i => i.enabled).length
  const available = items.filter(i => !members.some(m => m.id === i.id))
  return (
    <LoreIndexDisclosure {...containerProps} open={open} onOpenChange={expanded => { if (!expanded) setSelecting(false); onOpenChange(expanded) }} className="@container/lore-group min-w-0 rounded-lg border" data-testid="lore-index-section"
      header={
        <div className="flex min-w-0 items-center gap-1 p-1">
          <CollapsibleTrigger asChild>
            <Button {...activatorProps} variant="ghost" className="min-w-0 flex-1 cursor-grab justify-start gap-2 px-2 text-left active:cursor-grabbing data-[state=closed]:[&>svg]:-rotate-90"
              aria-label={t('lore.index.toggleSection', { name: group.name })} title={`${group.name} · ${t('lore.index.memberCount', { count: enabledCount })} · ${t(`lore.index.detail.${group.default_detail}`)}`}>
              <ChevronDown className="size-4 shrink-0 transition-transform" />
              <span className="min-w-0 flex-1 truncate">{group.name}</span>
              <Badge variant="secondary" title={t('lore.index.memberCount', { count: enabledCount })}>{enabledCount}</Badge>
              <span className="hidden shrink-0 text-xs font-normal text-muted-foreground @sm/lore-group:inline">{t(`lore.index.detail.${group.default_detail}`)}</span>
            </Button>
          </CollapsibleTrigger>
          <div className="ml-auto flex shrink-0 items-center gap-1">
            <Popover open={settings} onOpenChange={setSettings}>
              <PopoverTrigger asChild><Button variant="ghost" size="icon-sm" aria-label={t('lore.index.editSection', { name: group.name })} title={t('lore.index.editSection', { name: group.name })}><Pencil /></Button></PopoverTrigger>
              <PopoverContent align="end" className="w-80 max-w-[calc(100vw-2rem)]">
                <FieldGroup className="gap-4">
                  <Field><FieldLabel htmlFor={`title-${group.id}`}>{t('lore.index.sectionName')}</FieldLabel><Input id={`title-${group.id}`} value={group.name} onChange={e => onChange({ name: e.target.value })} /></Field>
                  <Field><FieldLabel htmlFor={`purpose-${group.id}`}>{t('lore.index.purpose')}</FieldLabel><Textarea id={`purpose-${group.id}`} value={group.purpose} onChange={e => onChange({ purpose: e.target.value })} placeholder={t('lore.index.purposeHint')} /></Field>
                  <Button variant="secondary" onClick={() => setSettings(false)}>{t('lore.index.done')}</Button>
                </FieldGroup>
              </PopoverContent>
            </Popover>
            <Button variant="ghost" size="icon-sm" aria-label={t('lore.index.removeSection', { name: group.name })} title={t('lore.index.removeSection', { name: group.name })} onClick={onRemove}><Trash2 /></Button>
            <Button variant="ghost" size="icon-sm" disabled={busy || !members.length} aria-label={t('lore.index.multiSelect')} title={t('lore.index.multiSelect')} aria-pressed={selecting} onClick={() => { setSelecting(!selecting); onOpenChange(true) }}><ListChecks /></Button>
          </div>
        </div>
      }>
      <div className="flex min-w-0 flex-col gap-3 border-t p-3">
        {group.purpose && <p className="break-words text-xs leading-relaxed text-muted-foreground">{group.purpose}</p>}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-muted-foreground">{t('lore.index.defaultDetail')}</span>
            <LoreIndexDetailToggle value={group.default_detail} label={t('lore.index.defaultDetail')} onChange={detail => { if (detail !== 'inherit') onChange({ default_detail: detail }) }} />
          </div>
          <LoreIndexLinkItems items={available} busy={busy} onLink={onLinkItems} />
        </div>
        <LoreIndexItems key={selecting ? 'selecting' : 'browse'} projectId={projectId} items={members} groups={groups} group={group} busy={busy} selecting={selecting} onDone={() => setSelecting(false)} onReorder={onReorder} onSelect={onSelect} onUpdate={onUpdateItems} />
        {!members.length && <p className="text-xs text-muted-foreground">{t('lore.index.noMembers')}</p>}
        <LoreIndexDisclosure defaultOpen={Boolean(group.body_markdown.trim())} className="min-w-0" contentClassName="pt-2"
          header={<CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="h-auto min-h-8 w-full justify-between py-1 data-[state=closed]:[&>svg]:-rotate-90">{t('lore.index.body')}<ChevronDown className="transition-transform" /></Button></CollapsibleTrigger>}>
          <LoreMarkdownEditor projectId={projectId} items={items} onOpenReference={name => { const item = items.find(i => i.name === name); if (item) onSelect(item.id) }} value={group.body_markdown} onChange={body_markdown => onChange({ body_markdown })} mode={mode} aria-label={t('lore.index.bodyFor', { name: group.name })} className="rounded-md border px-3 py-2 [&_.tiptap]:min-h-12!" onSaveShortcut={onSave} />
        </LoreIndexDisclosure>
      </div>
    </LoreIndexDisclosure>
  )
}

export function LoreIndexAutomaticSection({ groupKey, projectId, title, items, groups, detail, busy, open, onOpenChange, onDetail, onReorder, onSelect, onUpdateItems }: {
  groupKey: string; projectId: string; title: string; items: LoreItem[]; groups: LoreIndexGroup[]; detail: LoreIndexDetail; busy: boolean
  open: boolean; onOpenChange: (open: boolean) => void; onDetail: (detail: LoreIndexDetail) => void; onReorder: (ids: string[]) => void; onSelect: (id: string) => void; onUpdateItems: UpdateItems
}) {
  const { t } = useTranslation()
  const [selecting, setSelecting] = useState(false)
  const { containerProps, activatorProps } = useIndexSortable(groupKey, busy)
  return (
    <LoreIndexDisclosure {...containerProps} open={open} onOpenChange={expanded => { if (!expanded) setSelecting(false); onOpenChange(expanded) }} className="@container/lore-group min-w-0 rounded-lg border" data-testid="lore-index-auto-group"
      header={
        <div className="flex min-w-0 flex-wrap items-center gap-2 p-2">
          <CollapsibleTrigger asChild>
            <Button {...activatorProps} variant="ghost" className="h-auto min-h-8 min-w-24 flex-1 cursor-grab justify-start gap-2 whitespace-normal py-1 text-left active:cursor-grabbing data-[state=closed]:[&>svg:first-child]:-rotate-90">
              <ChevronDown className="transition-transform" /><span className="min-w-0 flex-1 break-words">{title}</span>
              <Wand2 aria-label={t('lore.index.automatic')} /><Badge variant="secondary">{items.length}</Badge>
            </Button>
          </CollapsibleTrigger>
          <div className="order-2 w-full @sm/lore-group:order-none @sm/lore-group:w-auto">
            <LoreIndexDetailToggle value={detail} label={t('lore.index.itemDetail', { name: title })} onChange={value => { if (value !== 'inherit') onDetail(value) }} />
          </div>
          <Button variant="ghost" size="icon-sm" disabled={busy || !items.length} aria-label={t('lore.index.multiSelect')} title={t('lore.index.multiSelect')} aria-pressed={selecting} onClick={() => { setSelecting(!selecting); onOpenChange(true) }}><ListChecks /></Button>
        </div>
      }>
      <div className="min-w-0 border-t p-3">
        <LoreIndexItems key={selecting ? 'selecting' : 'browse'} projectId={projectId} items={items} groups={groups} busy={busy} selecting={selecting} onDone={() => setSelecting(false)} onReorder={onReorder} onSelect={onSelect} onUpdate={onUpdateItems} />
      </div>
    </LoreIndexDisclosure>
  )
}

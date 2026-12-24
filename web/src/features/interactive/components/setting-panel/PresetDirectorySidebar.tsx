import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import type { TFunction } from 'i18next'
import { useEffect, useMemo, useState } from 'react'
import { ChevronDown, ChevronsDownUp, ChevronsUpDown, FilePlus2, FileText, FileUp, Plus, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import type { ResourceDirectoryItem, ResourceDirectorySection } from '@/components/resource-directory/types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { SidebarContent, SidebarGroup, SidebarGroupAction, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarInput, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarSeparator } from '@/components/ui/sidebar'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { verticalAxisModifiers } from '@/lib/dnd'
import { cn } from '@/lib/utils'
import { narrativeStyleDescription, narrativeStyleName } from '../../narrative-style'
import { presetModuleOwnership, presetResourceVisibleInMode, type PresetResourceKind, type PresetUsageMode } from '../../preset-ownership'
import { gamePlanningTemplateDescription, gamePlanningTemplateName } from '../../story-helpers'
import type { ActorStateModule, EventPackageModule, GamePlanningTemplate, ImagePreset, RuleSystemModule, Teller } from '../../types'
import { presetStatusLabel } from '../preset-config/PresetEditorChrome'
import { enabledImagePresetSlotCount, normalizedImagePresetSlots } from './ImagePresetEditor'
import { PRESET_META } from './presetResources'

// Keep ownership groups stable: shared, writing-only, then game-only.
const PRESET_DIRECTORY_ORDER: PresetResourceKind[] = ['teller', 'image', 'director', 'actor-state', 'rule', 'event']
const PRESET_DIRECTORY_FILTERS: Array<'all' | PresetUsageMode> = ['all', 'writing', 'game']

export const presetDirectoryEntryId = (kind: PresetResourceKind, itemId: string) => `${kind}:${itemId}`
export function parsePresetDirectoryEntryId(entryId: string): { kind: PresetResourceKind; itemId: string } | null {
  const sep = entryId.indexOf(':')
  return sep > 0 ? { kind: entryId.slice(0, sep) as PresetResourceKind, itemId: entryId.slice(sep + 1) } : null
}

interface PresetDirectoryLists {
  tellers: Teller[]; storyDirectors: GamePlanningTemplate[]; imagePresets: ImagePreset[]
  eventPackages: EventPackageModule[]; ruleSystems: RuleSystemModule[]; actorStates: ActorStateModule[]
}

export function buildPresetDirectorySections({ lists, onCreateKind, t }: {
  lists: PresetDirectoryLists; onCreateKind: (kind: PresetResourceKind) => void; t: TFunction
}): ResourceDirectorySection[] {
  const itemsFor = (kind: PresetResourceKind): ResourceDirectoryItem[] => {
    if (kind === 'director') return lists.storyDirectors.map((d) => ({ id: presetDirectoryEntryId('director', d.id), title: gamePlanningTemplateName(d, t), summary: `${presetStatusLabel(d, t)} · ${t('settingPanel.gamePlanning.summaryCount', { count: d.sections?.length || 0 })}`, searchText: gamePlanningTemplateDescription(d, t) }))
    if (kind === 'teller') return lists.tellers.map((i) => ({ id: presetDirectoryEntryId('teller', i.id), title: narrativeStyleName(i, t), summary: `${presetStatusLabel(i, t)} · ${t('settingPanel.enabledRules', { count: (i.slots || []).filter((s) => s.enabled).length })}`, searchText: narrativeStyleDescription(i, t) }))
    if (kind === 'image') return lists.imagePresets.map((p) => ({ id: presetDirectoryEntryId('image', p.id), title: p.name, summary: `${presetStatusLabel(p, t)} · ${t('settingPanel.imagePreset.ruleCount', { count: enabledImagePresetSlotCount(p), total: normalizedImagePresetSlots(p).length })}`, searchText: p.description || '' }))
    if (kind === 'event') return lists.eventPackages.map((i) => ({ id: presetDirectoryEntryId('event', i.id), title: i.name, summary: `${presetStatusLabel(i, t)} · ${t('settingPanel.eventPackage.summaryCount', { count: i.events?.length || 0 })}`, searchText: i.description || '' }))
    if (kind === 'rule') return lists.ruleSystems.map((i) => ({ id: presetDirectoryEntryId('rule', i.id), title: i.name, summary: t('settingPanel.trpgRule.directorySummary', { policy: t(`settingPanel.trpgRule.failurePolicy.${i.trpg_system?.rule_templates?.[0]?.failure_policy || 'fail_forward'}`), state: lists.actorStates.find((s) => s.id === i.actor_state_id)?.name || t('settingPanel.trpgRule.noActorStateBinding') }), searchText: i.description || '' }))
    return lists.actorStates.map((i) => ({ id: presetDirectoryEntryId('actor-state', i.id), title: i.name, summary: t('settingPanel.actorState.directorySummary', { templates: i.actor_state?.templates?.length || 0, checks: lists.ruleSystems.filter((r) => r.actor_state_id === i.id).length }), searchText: i.description || '' }))
  }
  return PRESET_DIRECTORY_ORDER.map((kind) => ({
    id: kind, label: t(PRESET_META[kind].directoryLabelKey), icon: PRESET_META[kind].icon,
    items: itemsFor(kind), onCreate: () => onCreateKind(kind), createLabel: t(PRESET_META[kind].createLabelKey),
    defaultCollapsed: true, reorderable: true,
  }))
}

export function PresetDirectorySidebar({ sections, activeId, activeSectionId, saving = false, onSelect, onImportNarrativeStyle, onReorderItems }: {
  sections: ResourceDirectorySection[]; activeId: string | null; activeSectionId: PresetResourceKind; saving?: boolean
  onImportNarrativeStyle?: () => void; onSelect: (id: string) => void; onReorderItems: (sectionId: string, orderedItemIds: string[]) => void
}) {
  const { t } = useTranslation()
  const [filter, setFilter] = useState<'all' | PresetUsageMode>('all')
  const [query, setQuery] = useState('')
  const [openSections, setOpenSections] = useState<Record<string, boolean>>({})
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 10 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))

  useEffect(() => { setOpenSections((c) => ({ ...c, [activeSectionId]: true })) }, [activeSectionId])

  const searchWords = useMemo(() => query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean), [query])
  const searching = searchWords.length > 0
  const filteredSections = useMemo(() => (filter === 'all' ? sections : sections.filter((s) => presetResourceVisibleInMode(s.id as PresetResourceKind, filter))), [filter, sections])
  const visibleSections = useMemo(() => filteredSections.map((section) => ({
    section,
    items: searching ? section.items.filter((item) => { const hay = `${item.title}\n${item.summary ?? ''}\n${item.searchText ?? ''}`.toLocaleLowerCase(); return searchWords.every((w) => hay.includes(w)) }) : section.items,
  })).filter(({ items }) => !searching || items.length > 0), [filteredSections, searchWords, searching])

  useEffect(() => {
    if (!searching) return
    setOpenSections((c) => (visibleSections.every(({ section }) => c[section.id] === true) ? c : { ...c, ...Object.fromEntries(visibleSections.map(({ section }) => [section.id, true])) }))
  }, [searching, visibleSections])

  const totalCount = filteredSections.reduce((n, s) => n + s.items.length, 0)
  const sectionIsOpen = (s: ResourceDirectorySection) => openSections[s.id] ?? (searching || s.id === activeSectionId || s.defaultCollapsed === false)
  const allClosed = visibleSections.length > 0 && visibleSections.every(({ section }) => !sectionIsOpen(section))

  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return
    const [a, o] = [String(active.id), String(over.id)]
    const entry = visibleSections.find(({ section, items }) => section.reorderable && items.some((i) => i.id === a) && items.some((i) => i.id === o))
    if (!entry) return
    const ids = entry.items.map((i) => i.id)
    onReorderItems(entry.section.id, arrayMove(ids, ids.indexOf(a), ids.indexOf(o)))
  }

  return (
    <EmbeddedSidebar className="preset-directory nova-sidebar overflow-hidden">
      <SidebarHeader className="gap-3 p-3">
        <div className="flex items-center gap-3 px-1">
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="truncate text-sm font-medium text-sidebar-foreground">{t('settingPanel.tellerDirectory')}</span>
            <span className="truncate text-xs text-muted-foreground">{t('settingPanel.directory.subtitle')}</span>
          </div>
          <Badge variant="secondary" aria-label={t('settingPanel.directory.count', { count: totalCount })}>{totalCount}</Badge>
        </div>
        <ToggleGroup type="single" value={filter} onValueChange={(v) => v && setFilter(v as 'all' | PresetUsageMode)} variant="outline" size="sm" spacing={0} aria-label={t('settingPanel.directory.filterLabel')} className="w-full">
          {PRESET_DIRECTORY_FILTERS.map((v) => <ToggleGroupItem key={v} value={v} className="min-w-0 flex-1">{t(`settingPanel.directory.filter.${v}`)}</ToggleGroupItem>)}
        </ToggleGroup>
        <div className="flex items-center gap-2">
          <div className="relative min-w-0 flex-1">
            <SidebarInput value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('settingPanel.directory.search')} aria-label={t('settingPanel.directory.search')} className="pl-8" />
            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
          </div>
          <Button type="button" size="icon-sm" variant="outline" disabled={visibleSections.length === 0} onClick={() => setOpenSections((c) => ({ ...c, ...Object.fromEntries(visibleSections.map(({ section }) => [section.id, allClosed])) }))} aria-label={allClosed ? t('common.expandAll') : t('common.collapseAll')}>
            {allClosed ? <ChevronsUpDown data-icon="inline-start" /> : <ChevronsDownUp data-icon="inline-start" />}
          </Button>
        </div>
      </SidebarHeader>
      <SidebarSeparator />
      <SidebarContent>
        {visibleSections.length === 0 ? (
          <Empty className="border-0 p-4 text-muted-foreground"><EmptyHeader><EmptyMedia variant="icon"><Search aria-hidden="true" /></EmptyMedia><EmptyTitle>{t('common.searchNoResults')}</EmptyTitle></EmptyHeader></Empty>
        ) : (
          <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={verticalAxisModifiers} onDragEnd={handleDragEnd}>
            {visibleSections.map(({ section, items }) => {
              const open = sectionIsOpen(section), SectionIcon = section.icon
              const reorderable = Boolean(section.reorderable && !searching && items.length > 1)
              const availability = t(`settingPanel.presetAvailability.${presetModuleOwnership(section.id as PresetResourceKind)}`)
              const renderedItems = items.map((item) => <PresetItem key={item.id} item={item} active={activeId === item.id} sortable={reorderable} onSelect={() => onSelect(item.id)} />)
              return (
                <Collapsible key={section.id} open={open} onOpenChange={(nextOpen) => setOpenSections((c) => ({ ...c, [section.id]: nextOpen }))}>
                  <SidebarGroup className="py-1">
                    <SidebarGroupLabel asChild className="gap-1.5 whitespace-nowrap pr-8">
                      <CollapsibleTrigger aria-label={`${open ? t('common.collapse') : t('common.expand')}${section.label}`} aria-expanded={open} title={`${section.label} · ${items.length} · ${availability}`}>
                        <ChevronDown className={cn('transition-transform', !open && '-rotate-90')} aria-hidden="true" />
                        {SectionIcon && <SectionIcon aria-hidden="true" />}
                        <span className="min-w-0 flex-1 truncate text-sidebar-foreground">{section.label}</span>
                        <span className="flex shrink-0 items-center gap-1.5 font-normal text-sidebar-foreground/50"><span>{items.length}</span><span>{availability}</span></span>
                      </CollapsibleTrigger>
                    </SidebarGroupLabel>
                    {section.onCreate && (section.id === 'teller' && onImportNarrativeStyle ? (
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <SidebarGroupAction disabled={saving} aria-label={t('narrativeStyle.directory.add')} className="top-2.5 data-[state=open]:bg-sidebar-accent data-[state=open]:text-sidebar-accent-foreground"><Plus aria-hidden="true" /></SidebarGroupAction>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end" className="w-max min-w-48 max-w-(--radix-dropdown-menu-content-available-width)">
                          <DropdownMenuGroup>
                            <DropdownMenuItem onSelect={section.onCreate}><FilePlus2 aria-hidden="true" />{section.createLabel}</DropdownMenuItem>
                            <DropdownMenuItem onSelect={onImportNarrativeStyle}><FileUp aria-hidden="true" />{t('narrativeStyle.import.title')}</DropdownMenuItem>
                          </DropdownMenuGroup>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    ) : (
                      <SidebarGroupAction type="button" disabled={saving} onClick={section.onCreate} aria-label={section.createLabel ?? `${t('common.create')} ${section.label}`} className="top-2.5"><Plus aria-hidden="true" /></SidebarGroupAction>
                    ))}
                    <CollapsibleContent>
                      <SidebarGroupContent className="pl-2">
                        <SidebarMenu>{reorderable ? <SortableContext items={items.map((i) => i.id)} strategy={verticalListSortingStrategy}>{renderedItems}</SortableContext> : renderedItems}</SidebarMenu>
                      </SidebarGroupContent>
                    </CollapsibleContent>
                  </SidebarGroup>
                </Collapsible>
              )
            })}
          </DndContext>
        )}
      </SidebarContent>
    </EmbeddedSidebar>
  )
}

function PresetItem({ item, active, sortable, onSelect }: { item: ResourceDirectoryItem; active: boolean; sortable: boolean; onSelect: () => void }) {
  const drag = useSortable({ id: item.id, disabled: !sortable })
  return (
    <SidebarMenuItem ref={sortable ? drag.setNodeRef : undefined} style={sortable ? { transform: CSS.Transform.toString(drag.transform), transition: drag.transition } : undefined} className={cn(drag.isDragging && 'z-10 opacity-80')}>
      <SidebarMenuButton type="button" size="lg" isActive={active} aria-current={active ? 'true' : undefined} title={item.summary ? `${item.title}\n${item.summary}` : item.title} onClick={onSelect} {...(sortable ? { ...drag.attributes, ...drag.listeners } : {})}>
        <FileText aria-hidden="true" />
        <span className="grid min-w-0 flex-1 gap-0.5">
          <span className="truncate text-xs text-sidebar-foreground">{item.title}</span>
          {item.summary && <span className="truncate text-[11px] text-sidebar-foreground/60">{item.summary}</span>}
        </span>
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
}

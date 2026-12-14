import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useEffect, useMemo, useState } from 'react'
import { ChevronDown, ChevronsDownUp, ChevronsUpDown, FilePlus2, FileText, FileUp, Plus, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ResourceDirectoryItem, ResourceDirectorySection } from '@/components/resource-directory/types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Empty, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import {
  SidebarContent, SidebarGroup, SidebarGroupAction, SidebarGroupContent, SidebarGroupLabel,
  SidebarHeader, SidebarInput, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarSeparator,
} from '@/components/ui/sidebar'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { verticalAxisModifiers } from '@/lib/dnd'
import { cn } from '@/lib/utils'
import { presetModuleOwnership, presetResourceVisibleInMode, type PresetResourceKind, type PresetUsageMode } from '../../preset-ownership'

type PresetDirectoryFilter = 'all' | PresetUsageMode
const PRESET_DIRECTORY_FILTERS: PresetDirectoryFilter[] = ['all', 'writing', 'game']

interface PresetDirectorySidebarProps {
  sections: ResourceDirectorySection[]
  activeId: string | null
  activeSectionId: PresetResourceKind
  saving?: boolean
  onImportNarrativeStyle?: () => void
  onSelect: (id: string) => void
  onReorderItems: (sectionId: string, orderedItemIds: string[]) => void
}

/** Preset-specific navigation composed from shadcn Sidebar primitives. */
export function PresetDirectorySidebar({
  sections,
  activeId,
  activeSectionId,
  saving = false,
  onSelect,
  onImportNarrativeStyle,
  onReorderItems,
}: PresetDirectorySidebarProps) {
  const { t } = useTranslation()
  const [filter, setFilter] = useState<PresetDirectoryFilter>('all')
  const [query, setQuery] = useState('')
  const [openSections, setOpenSections] = useState<Record<string, boolean>>({})
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 10 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  )

  useEffect(() => {
    setOpenSections((current) => ({ ...current, [activeSectionId]: true }))
  }, [activeSectionId])

  const searchWords = useMemo(() => query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean), [query])
  const searching = searchWords.length > 0
  const filteredSections = useMemo(
    () => (filter === 'all' ? sections : sections.filter((s) => presetResourceVisibleInMode(s.id as PresetResourceKind, filter))),
    [filter, sections],
  )
  const visibleSections = useMemo(() => filteredSections
    .map((section) => ({
      section,
      items: searching
        ? section.items.filter((item) => {
            const hay = `${item.title}\n${item.summary ?? ''}\n${item.searchText ?? ''}`.toLocaleLowerCase()
            return searchWords.every((word) => hay.includes(word))
          })
        : section.items,
    }))
    .filter(({ items }) => !searching || items.length > 0), [filteredSections, searchWords, searching])

  useEffect(() => {
    if (!searching) return
    setOpenSections((current) => (visibleSections.every(({ section }) => current[section.id] === true)
      ? current
      : { ...current, ...Object.fromEntries(visibleSections.map(({ section }) => [section.id, true])) }))
  }, [searching, visibleSections])

  const totalCount = filteredSections.reduce((count, section) => count + section.items.length, 0)
  const sectionIsOpen = (section: ResourceDirectorySection) =>
    openSections[section.id] ?? (searching || section.id === activeSectionId || section.defaultCollapsed === false)
  const allClosed = visibleSections.length > 0 && visibleSections.every(({ section }) => !sectionIsOpen(section))

  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return
    const [activeItemId, overItemId] = [String(active.id), String(over.id)]
    const entry = visibleSections.find(({ section, items }) =>
      section.reorderable && items.some((i) => i.id === activeItemId) && items.some((i) => i.id === overItemId))
    if (!entry) return
    const ids = entry.items.map((item) => item.id)
    onReorderItems(entry.section.id, arrayMove(ids, ids.indexOf(activeItemId), ids.indexOf(overItemId)))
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

        <ToggleGroup
          type="single"
          value={filter}
          onValueChange={(value) => value && setFilter(value as PresetDirectoryFilter)}
          variant="outline"
          size="sm"
          spacing={0}
          aria-label={t('settingPanel.directory.filterLabel')}
          className="w-full"
        >
          {PRESET_DIRECTORY_FILTERS.map((value) => (
            <ToggleGroupItem key={value} value={value} className="min-w-0 flex-1">
              {t(`settingPanel.directory.filter.${value}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>

        <div className="flex items-center gap-2">
          <div className="relative min-w-0 flex-1">
            <SidebarInput
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder={t('settingPanel.directory.search')}
              aria-label={t('settingPanel.directory.search')}
              className="pl-8"
            />
            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
          </div>
          <Button
            type="button"
            size="icon-sm"
            variant="outline"
            disabled={visibleSections.length === 0}
            onClick={() => setOpenSections((c) => ({ ...c, ...Object.fromEntries(visibleSections.map(({ section }) => [section.id, allClosed])) }))}
            aria-label={allClosed ? t('common.expandAll') : t('common.collapseAll')}
          >
            {allClosed ? <ChevronsUpDown data-icon="inline-start" /> : <ChevronsDownUp data-icon="inline-start" />}
          </Button>
        </div>
      </SidebarHeader>

      <SidebarSeparator />
      <SidebarContent>
        {visibleSections.length === 0 ? (
          <Empty className="border-0 p-4 text-muted-foreground">
            <EmptyHeader>
              <EmptyMedia variant="icon"><Search aria-hidden="true" /></EmptyMedia>
              <EmptyTitle>{t('common.searchNoResults')}</EmptyTitle>
            </EmptyHeader>
          </Empty>
        ) : (
          <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={verticalAxisModifiers} onDragEnd={handleDragEnd}>
            {visibleSections.map(({ section, items }) => {
              const open = sectionIsOpen(section)
              const SectionIcon = section.icon
              const reorderable = Boolean(section.reorderable && !searching && items.length > 1)
              const availability = t(`settingPanel.presetAvailability.${presetModuleOwnership(section.id as PresetResourceKind)}`)
              const renderedItems = items.map((item) => (
                <PresetItem key={item.id} item={item} active={activeId === item.id} sortable={reorderable} onSelect={() => onSelect(item.id)} />
              ))
              return (
                <Collapsible key={section.id} open={open} onOpenChange={(nextOpen) => setOpenSections((c) => ({ ...c, [section.id]: nextOpen }))}>
                  <SidebarGroup className="py-1">
                    <SidebarGroupLabel asChild className="gap-1.5 whitespace-nowrap pr-8">
                      <CollapsibleTrigger
                        aria-label={`${open ? t('common.collapse') : t('common.expand')}${section.label}`}
                        aria-expanded={open}
                        title={`${section.label} · ${items.length} · ${availability}`}
                      >
                        <ChevronDown className={cn('transition-transform', !open && '-rotate-90')} aria-hidden="true" />
                        {SectionIcon && <SectionIcon aria-hidden="true" />}
                        <span className="min-w-0 flex-1 truncate text-sidebar-foreground">{section.label}</span>
                        <span className="flex shrink-0 items-center gap-1.5 font-normal text-sidebar-foreground/50">
                          <span>{items.length}</span>
                          <span>{availability}</span>
                        </span>
                      </CollapsibleTrigger>
                    </SidebarGroupLabel>
                    {section.onCreate && (section.id === 'teller' && onImportNarrativeStyle ? (
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <SidebarGroupAction
                            disabled={saving}
                            aria-label={t('narrativeStyle.directory.add')}
                            className="top-2.5 data-[state=open]:bg-sidebar-accent data-[state=open]:text-sidebar-accent-foreground"
                          >
                            <Plus aria-hidden="true" />
                          </SidebarGroupAction>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end" className="w-max min-w-48 max-w-(--radix-dropdown-menu-content-available-width)">
                          <DropdownMenuGroup>
                            <DropdownMenuItem onSelect={section.onCreate}><FilePlus2 aria-hidden="true" />{section.createLabel}</DropdownMenuItem>
                            <DropdownMenuItem onSelect={onImportNarrativeStyle}><FileUp aria-hidden="true" />{t('narrativeStyle.import.title')}</DropdownMenuItem>
                          </DropdownMenuGroup>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    ) : (
                      <SidebarGroupAction
                        type="button"
                        disabled={saving}
                        onClick={section.onCreate}
                        aria-label={section.createLabel ?? `${t('common.create')} ${section.label}`}
                        className="top-2.5"
                      >
                        <Plus aria-hidden="true" />
                      </SidebarGroupAction>
                    ))}
                    <CollapsibleContent>
                      <SidebarGroupContent className="pl-2">
                        <SidebarMenu>
                          {reorderable
                            ? <SortableContext items={items.map((item) => item.id)} strategy={verticalListSortingStrategy}>{renderedItems}</SortableContext>
                            : renderedItems}
                        </SidebarMenu>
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
    <SidebarMenuItem
      ref={sortable ? drag.setNodeRef : undefined}
      style={sortable ? { transform: CSS.Transform.toString(drag.transform), transition: drag.transition } : undefined}
      className={cn(drag.isDragging && 'z-10 opacity-80')}
    >
      <SidebarMenuButton
        type="button"
        size="lg"
        isActive={active}
        aria-current={active ? 'true' : undefined}
        title={item.summary ? `${item.title}\n${item.summary}` : item.title}
        onClick={onSelect}
        {...(sortable ? { ...drag.attributes, ...drag.listeners } : {})}
      >
        <FileText aria-hidden="true" />
        <span className="grid min-w-0 flex-1 gap-0.5">
          <span className="truncate text-xs text-sidebar-foreground">{item.title}</span>
          {item.summary && <span className="truncate text-[11px] text-sidebar-foreground/60">{item.summary}</span>}
        </span>
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
}

import { DndContext, KeyboardSensor, MouseSensor, TouchSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useControllableState } from '@radix-ui/react-use-controllable-state'
import { ChevronDown, ChevronsDownUp, ChevronsUpDown, FileText, Plus, Search } from 'lucide-react'
import { memo, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Empty, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { SidebarContent, SidebarGroup, SidebarGroupAction, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarSeparator } from '@/components/ui/sidebar'
import { verticalAxisModifiers } from '@/lib/dnd'
import { cn } from '@/lib/utils'
import type { ResourceDirectoryItem, ResourceDirectoryPinnedEntry, ResourceDirectorySection } from './types'

const STATUS_TONE = { success: 'bg-[var(--nova-success)]', warning: 'bg-[var(--nova-warning)]', danger: 'bg-destructive', muted: 'bg-muted-foreground', default: 'bg-primary' } as const
const defaultFilterItem = (item: ResourceDirectoryItem, query: string) => {
  const haystack = `${item.title}\n${item.summary ?? ''}\n${item.searchText ?? ''}`.toLowerCase()
  return query.toLowerCase().split(/\s+/).every((word) => haystack.includes(word))
}

interface ResourceDirectoryProps {
  sections: ResourceDirectorySection[]; activeId: string | null; onSelect: (id: string) => void; saving?: boolean
  pinnedEntries?: ResourceDirectoryPinnedEntry[]; searchPlaceholder?: string; query?: string; onQueryChange?: (value: string) => void
  filterItem?: (item: ResourceDirectoryItem, query: string) => boolean; searchAccessory?: ReactNode; headerActions?: ReactNode
  searchDetails?: ReactNode; showExpandCollapseAll?: boolean; expandedSectionId?: string; emptySectionsLast?: boolean
  showSearch?: boolean; headerContent?: ReactNode; emptyContent?: ReactNode
  onReorderItems?: (sectionId: string, orderedItemIds: string[]) => void
}

export function ResourceDirectory({
  sections, activeId, onSelect, saving = false, pinnedEntries, searchPlaceholder, query: queryProp, onQueryChange,
  filterItem = defaultFilterItem, searchAccessory, headerActions, searchDetails, showExpandCollapseAll = false,
  expandedSectionId, emptySectionsLast = false, showSearch = true, headerContent, emptyContent, onReorderItems,
}: ResourceDirectoryProps) {
  const { t } = useTranslation()
  const [query = '', setQuery] = useControllableState({ prop: queryProp, defaultProp: '', onChange: onQueryChange })
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({})
  const trimmed = query.trim(), searching = trimmed.length > 0

  useEffect(() => { if (expandedSectionId) setCollapsedSections((c) => ({ ...c, [expandedSectionId]: false })) }, [expandedSectionId])

  const visibleSections = useMemo(() => {
    const mapped = sections.map((section) => ({ section, items: searching ? section.items.filter((i) => filterItem(i, trimmed)) : section.items }))
    return emptySectionsLast ? [...mapped.filter((e) => e.items.length > 0), ...mapped.filter((e) => e.items.length === 0)] : mapped
  }, [sections, searching, trimmed, filterItem, emptySectionsLast])

  const isCollapsed = (s: ResourceDirectorySection, items: ResourceDirectoryItem[]) => (
    searching ? (collapsedSections[s.id] ?? false) : (collapsedSections[s.id] ?? s.defaultCollapsed ?? items.length === 0)
  )
  const allCollapsed = visibleSections.length > 0 && visibleSections.every(({ section, items }) => isCollapsed(section, items))
  const totalVisible = visibleSections.reduce((sum, e) => sum + e.items.length, 0)

  return (
    <EmbeddedSidebar className="nova-sidebar overflow-hidden">
      {Boolean(headerContent || showSearch || pinnedEntries?.length) && (
        <>
          <SidebarHeader>
            {headerContent}
            {pinnedEntries && pinnedEntries.length > 0 && (
              <SidebarMenu>{pinnedEntries.map((entry) => {
                const Icon = entry.icon, active = activeId === entry.id
                return (
                  <SidebarMenuItem key={entry.id}>
                    <SidebarMenuButton type="button" size={entry.summary ? 'lg' : 'default'} isActive={active} aria-current={active ? 'true' : undefined} onClick={() => onSelect(entry.id)}>
                      <Icon aria-hidden="true" />
                      <span className="grid min-w-0 flex-1 gap-0.5"><span className="truncate text-sidebar-foreground">{entry.label}</span>{entry.summary && <span className="truncate text-[11px] text-sidebar-foreground/60">{entry.summary}</span>}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                )
              })}</SidebarMenu>
            )}
            {showSearch && (
              <div className="flex items-center gap-2">
                <InputGroup className="min-w-0 flex-1">
                  <InputGroupAddon><Search /></InputGroupAddon>
                  <InputGroupInput value={query} onChange={(e) => setQuery(e.target.value)} placeholder={searchPlaceholder ?? t('common.search')} aria-label={searchPlaceholder ?? t('common.search')} />
                  {searchAccessory && <InputGroupAddon align="inline-end">{searchAccessory}</InputGroupAddon>}
                </InputGroup>
                {showExpandCollapseAll && (
                  <Button type="button" variant="outline" size="icon-sm" aria-label={allCollapsed ? t('common.expandAll') : t('common.collapseAll')} title={allCollapsed ? t('common.expandAll') : t('common.collapseAll')}
                    onClick={() => setCollapsedSections((c) => ({ ...c, ...Object.fromEntries(visibleSections.map(({ section }) => [section.id, !allCollapsed])) }))}>
                    {allCollapsed ? <ChevronsUpDown /> : <ChevronsDownUp />}
                  </Button>
                )}
                {headerActions}
              </div>
            )}
            {showSearch && searchDetails}
          </SidebarHeader>
          <SidebarSeparator />
        </>
      )}
      <SidebarContent>
        {searching && totalVisible === 0 ? (
          <Empty className="border-0 p-4 text-muted-foreground"><EmptyHeader><EmptyMedia variant="icon"><Search aria-hidden="true" /></EmptyMedia><EmptyTitle>{t('common.searchNoResults')}</EmptyTitle></EmptyHeader></Empty>
        ) : totalVisible === 0 && emptyContent ? emptyContent : visibleSections.map(({ section, items }) => {
          const SectionIcon = section.icon, collapsed = isCollapsed(section, items)
          const reorderable = Boolean(onReorderItems && section.reorderable && !searching && items.length > 1)
          const rows = items.map((item) => reorderable
            ? <SortableDirectoryItemRow key={item.id} item={item} active={activeId === item.id} onSelect={onSelect} />
            : <DirectoryItemRow key={item.id} item={item} active={activeId === item.id} onSelect={onSelect} />)
          return (
            <Collapsible key={section.id} open={!collapsed} onOpenChange={(open) => setCollapsedSections((c) => ({ ...c, [section.id]: !open }))}>
              <SidebarGroup className="py-1">
                <SidebarGroupLabel asChild className={cn('gap-1.5', section.onCreate && 'pr-8')}>
                  <CollapsibleTrigger aria-label={`${collapsed ? t('common.expand') : t('common.collapse')}${section.label}`} aria-expanded={!collapsed} title={section.description ?? section.label}>
                    <ChevronDown className={cn('transition-transform duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)]', collapsed && '-rotate-90')} aria-hidden="true" />
                    {SectionIcon && <SectionIcon aria-hidden="true" />}
                    <span data-resource-directory-section-label className="min-w-0 flex-1 truncate text-sidebar-foreground">{section.label}</span>
                    <span className="shrink-0 font-normal text-sidebar-foreground/50">{items.length}</span>
                    {section.headerMeta}
                  </CollapsibleTrigger>
                </SidebarGroupLabel>
                {section.onCreate && <SidebarGroupAction type="button" className="top-2.5" disabled={saving} onClick={section.onCreate} aria-label={section.createLabel ?? `${t('common.create')} ${section.label}`}><Plus aria-hidden="true" /></SidebarGroupAction>}
                <CollapsibleContent className="nova-resource-directory-content">
                  <SidebarGroupContent className="pl-2">
                    {reorderable ? <SortableDirectorySection sectionId={section.id} items={items} onReorderItems={onReorderItems!}><SidebarMenu>{rows}</SidebarMenu></SortableDirectorySection> : <SidebarMenu>{rows}</SidebarMenu>}
                  </SidebarGroupContent>
                </CollapsibleContent>
              </SidebarGroup>
            </Collapsible>
          )
        })}
      </SidebarContent>
    </EmbeddedSidebar>
  )
}

function SortableDirectorySection({ sectionId, items, onReorderItems, children }: { sectionId: string; items: ResourceDirectoryItem[]; onReorderItems: NonNullable<ResourceDirectoryProps['onReorderItems']>; children: ReactNode }) {
  const { t } = useTranslation()
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 220, tolerance: 8 } }),
    useSensor(KeyboardSensor, { keyboardCodes: { start: ['Space'], cancel: ['Escape'], end: ['Space', 'Enter'] }, coordinateGetter: sortableKeyboardCoordinates }),
  )
  const ids = useMemo(() => items.map((i) => i.id), [items])
  return (
    <DndContext sensors={sensors} modifiers={verticalAxisModifiers} collisionDetection={closestCenter}
      accessibility={{
        screenReaderInstructions: { draggable: t('common.reorderInstructions') },
        announcements: {
          onDragStart: () => t('common.reorderStarted'),
          onDragOver: ({ over }) => { const i = ids.indexOf(String(over?.id)); return i >= 0 ? t('common.reorderPosition', { position: i + 1, count: items.length }) : undefined },
          onDragEnd: () => t('common.reorderFinished'),
          onDragCancel: () => t('common.reorderCancelled'),
        },
      }}
      onDragEnd={({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return
        const from = ids.indexOf(String(active.id)), to = ids.indexOf(String(over.id))
        if (from >= 0 && to >= 0) onReorderItems(sectionId, arrayMove(ids, from, to))
      }}>
      <SortableContext items={ids} strategy={verticalListSortingStrategy}>{children}</SortableContext>
    </DndContext>
  )
}

const SortableDirectoryItemRow = memo(function SortableDirectoryItemRow({ item, active, onSelect }: { item: ResourceDirectoryItem; active: boolean; onSelect: (id: string) => void }) {
  const sortable = useSortable({ id: item.id })
  return <DirectoryItemRow item={item} active={active} onSelect={onSelect} sortable={sortable} />
})

const DirectoryItemRow = memo(function DirectoryItemRow({ item, active, onSelect, sortable }: { item: ResourceDirectoryItem; active: boolean; onSelect: (id: string) => void; sortable?: ReturnType<typeof useSortable> }) {
  const { t } = useTranslation()
  return (
    <SidebarMenuItem ref={sortable?.setNodeRef} style={{ contentVisibility: 'auto', containIntrinsicSize: item.summary ? 'auto 48px' : 'auto 32px', transform: sortable ? CSS.Transform.toString(sortable.transform) : undefined, transition: sortable?.isDragging ? 'none' : sortable?.transition, zIndex: sortable?.isDragging ? 10 : undefined }}>
      <SidebarMenuButton ref={sortable?.setActivatorNodeRef} type="button" size={item.summary ? 'lg' : 'default'} isActive={active}
        className={cn('cursor-default', item.disabled && 'opacity-50', sortable?.isDragging && 'bg-sidebar-accent')}
        onClick={() => onSelect(item.id)} onDragStart={(e) => e.preventDefault()} aria-current={active ? 'true' : undefined}
        title={item.summary ? `${item.title}\n${item.summary}` : item.title}
        {...sortable?.attributes} {...sortable?.listeners} aria-roledescription={sortable ? t('common.reorderRole') : undefined}>
        <DirectoryItemContent item={item} />
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
})

const DirectoryItemContent = memo(function DirectoryItemContent({ item }: { item: ResourceDirectoryItem }) {
  const ItemIcon = item.icon ?? FileText
  return (
    <>
      {item.thumbnailUrl ? (
        <span className="flex size-5 shrink-0 overflow-hidden rounded-md border border-sidebar-border bg-sidebar">
          <img src={item.thumbnailUrl} loading="lazy" decoding="async" alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
        </span>
      ) : (
        <span className="relative flex size-5 shrink-0 items-center justify-center rounded-md border border-sidebar-border bg-sidebar">
          <ItemIcon className="size-3.5 text-sidebar-foreground/50" />
          {item.status && <span role="img" aria-label={item.status.label} className={cn('absolute -right-1 -top-1 size-2 rounded-full ring-2 ring-background', STATUS_TONE[item.status.tone ?? 'default'])} />}
        </span>
      )}
      <span className="min-w-0 flex-1">
        <span className="block truncate">{item.title}</span>
        {item.summary && <span className="block truncate text-[11px] text-sidebar-foreground/60">{item.summary}</span>}
      </span>
      {item.badges?.map((badge, idx) => badge.tone === 'muted'
        ? <span key={`${badge.label}-${idx}`} className="shrink-0 text-[10px] text-[var(--nova-text-faint)]">{badge.label}</span>
        : <Badge key={`${badge.label}-${idx}`} variant={badge.tone === 'outline' || badge.tone === 'warning' ? 'outline' : 'secondary'} className={cn('shrink-0', badge.tone === 'warning' && 'border-transparent bg-[var(--nova-warning-bg)] text-[var(--nova-warning)]')} aria-label={badge.title}>{badge.label}</Badge>)}
    </>
  )
})

import { DndContext, DragOverlay, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { GripVertical, Plus } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { cn } from '@/lib/utils'

const itemRowCls = (active: boolean) => cn(
  'group flex min-h-11 items-center gap-0.5 rounded-[9px] px-1.5 py-1 text-xs transition-colors',
  active ? 'bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_0_0_1px_var(--nova-border)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
)

export function PresetTabsList<T>({
  items, activeId, getId, getTitle, getSubtitle, addLabel, emptyLabel, layout = 'panel', testIdPrefix = 'preset-tabs-list', onAdd, onActiveIdChange, onItemsChange,
}: {
  items: T[]
  activeId: string
  getId: (item: T, index: number) => string
  getTitle: (item: T, index: number) => string
  getSubtitle?: (item: T, index: number) => string
  addLabel: string
  emptyLabel: string
  layout?: 'panel' | 'rail'
  testIdPrefix?: string
  onAdd: () => void
  onActiveIdChange: (id: string) => void
  onItemsChange: (items: T[]) => void
}) {
  const { t } = useTranslation()
  const [draggingId, setDraggingId] = useState<string | null>(null)
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  )
  const entries = items.map((item, i) => ({ id: getId(item, i), title: getTitle(item, i), subtitle: getSubtitle?.(item, i) || '' }))
  const ids = entries.map((e) => e.id)
  const draggingEntry = draggingId ? entries.find((e) => e.id === draggingId) : null

  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    setDraggingId(null)
    if (!over || active.id === over.id) return
    const [from, to] = [ids.indexOf(String(active.id)), ids.indexOf(String(over.id))]
    if (from >= 0 && to >= 0) onItemsChange(arrayMove(items, from, to))
  }

  return (
    <aside className={cn('flex min-h-0 flex-col overflow-hidden rounded-[12px] border border-[var(--nova-border-soft)] bg-transparent', layout === 'rail' && 'h-full')}>
      <div className="flex min-h-10 items-center justify-between gap-2 border-b border-[var(--nova-border-soft)] px-3 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-xs font-semibold text-[var(--nova-text)]">{emptyLabel}</span>
          <span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{items.length}</span>
        </div>
        <Button className="nova-nav-item rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" variant="outline" size="icon-sm" onClick={onAdd} aria-label={addLabel}>
          <Plus />
        </Button>
      </div>
      <ScrollArea className="min-h-0 flex-1">
        {items.length === 0 ? (
          <div className="m-3 flex min-h-32 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-5 text-center text-xs leading-5 text-[var(--nova-text-faint)]">{emptyLabel}</div>
        ) : (
          <Tabs value={activeId} onValueChange={onActiveIdChange} orientation="vertical" activationMode="automatic" className="min-h-0 gap-0">
            <DndContext sensors={sensors} collisionDetection={closestCenter} onDragStart={(e) => setDraggingId(String(e.active.id))} onDragCancel={() => setDraggingId(null)} onDragEnd={handleDragEnd}>
              <SortableContext items={ids} strategy={verticalListSortingStrategy}>
                <TabsList variant="line" aria-label={emptyLabel} className="flex h-auto w-full flex-col items-stretch justify-start gap-0.5 rounded-none bg-transparent p-1.5">
                  {entries.map((entry) => (
                    <SortableTabItem key={entry.id} {...entry} active={entry.id === activeId} testIdPrefix={testIdPrefix} dragLabel={t('settingPanel.presetConfig.dragItem', { name: entry.title })} />
                  ))}
                </TabsList>
              </SortableContext>
              <DragOverlay>
                {draggingEntry && (
                  <div className={cn(itemRowCls(draggingEntry.id === activeId), 'w-[280px] shadow-[0_18px_45px_rgba(0,0,0,0.22)] ring-1 ring-[var(--nova-accent)]/25')}>
                    <div className="flex size-5 shrink-0 items-center justify-center text-[var(--nova-text-faint)]"><GripVertical className="size-3" /></div>
                    <div className="min-w-0 flex-1 px-1.5 py-1"><ItemLabel title={draggingEntry.title} subtitle={draggingEntry.subtitle} /></div>
                  </div>
                )}
              </DragOverlay>
            </DndContext>
          </Tabs>
        )}
      </ScrollArea>
    </aside>
  )
}

function SortableTabItem({ id, title, subtitle, active, testIdPrefix, dragLabel }: { id: string; title: string; subtitle: string; active: boolean; testIdPrefix: string; dragLabel: string }) {
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging } = useSortable({ id })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={cn(itemRowCls(active), isDragging && 'opacity-35')} data-testid={`${testIdPrefix}-item-${id}`}>
      <button ref={setActivatorNodeRef} type="button" className="flex size-5 shrink-0 cursor-grab items-center justify-center rounded text-[var(--nova-text-faint)] opacity-45 transition-[opacity,color,background] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] hover:opacity-100 focus-visible:opacity-100 active:cursor-grabbing" aria-label={dragLabel} onClick={(e) => e.stopPropagation()} {...attributes} {...listeners}>
        <GripVertical className="size-3" />
      </button>
      <TabsTrigger value={id} className="h-auto min-h-9 min-w-0 flex-1 justify-start rounded-[8px] border-0 bg-transparent px-1.5 py-1 text-left text-xs font-normal text-inherit shadow-none whitespace-normal transition-none after:hidden data-[state=active]:bg-transparent data-[state=active]:text-inherit dark:data-[state=active]:bg-transparent dark:data-[state=active]:text-inherit" data-testid={`${testIdPrefix}-trigger-${id}`}>
        <ItemLabel title={title} subtitle={subtitle} />
      </TabsTrigger>
    </div>
  )
}

function ItemLabel({ title, subtitle }: { title: string; subtitle: string }) {
  return (
    <span className="block min-w-0 flex-1">
      <span className="block truncate font-semibold">{title}</span>
      {subtitle && <span className="mt-px block truncate text-[10px] leading-4 text-[var(--nova-text-faint)]">{subtitle}</span>}
    </span>
  )
}

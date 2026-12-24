import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ComponentProps, type CSSProperties, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { DndContext, DragOverlay, KeyboardSensor, MouseSensor, TouchSensor, closestCenter, useSensor, useSensors, type Announcements, type ClientRect, type Data, type DragEndEvent, type DragMoveEvent, type DragStartEvent, type UniqueIdentifier } from '@dnd-kit/core'
import { sortableKeyboardCoordinates, useSortable } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { Pin, Plus, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuTrigger } from '@/components/ui/context-menu'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { DEFAULT_TOOLTIP_DELAY_MS, Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'

const TAB_TRIGGER_CLASS =
  'group/tab relative h-full w-full min-w-0 max-w-none flex-none justify-start gap-1.5 px-2.5 text-xs rounded-[var(--nova-radius)] border border-transparent bg-transparent after:hidden text-[var(--nova-text-muted)] transition-[color,background-color,border-color] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] data-[state=active]:!border-[var(--nova-border-soft)] data-[state=active]:!bg-[var(--nova-active)] data-[state=active]:!text-[var(--nova-text)] data-[state=active]:!shadow-none aria-selected:border-[var(--nova-border-soft)] aria-selected:bg-[var(--nova-active)] aria-selected:text-[var(--nova-text)] dark:aria-selected:border-[var(--nova-border-soft)] dark:aria-selected:bg-[var(--nova-active)] dark:aria-selected:text-[var(--nova-text)]'

export type WorkbenchTabDropEdge = 'start' | 'end'
export interface WorkbenchTabDropTargetData { workbenchTabContainerId: UniqueIdentifier; workbenchTabDropIndicatorRect: () => DOMRect | null }

/** Stable sort keeping pinned items first (and optionally grouped by bucket). */
export function orderPinnedTabs<T extends { pinned?: boolean }>(tabs: T[], groupRank?: (tab: T) => number): T[] {
  const rank = (tab: T) => (groupRank ? groupRank(tab) * 2 : 0) + (tab.pinned ? 0 : 1)
  return tabs.map((tab, i) => ({ tab, i })).sort((a, b) => rank(a.tab) - rank(b.tab) || a.i - b.i).map((e) => e.tab)
}

/** Pick the next active tab key after closing one item: prefer right neighbour, then left. */
export function nextActiveAfterClose<T>(tabs: readonly T[], closedKey: string, activeKey: string | null, keyOf: (tab: T) => string): string | null {
  if (activeKey !== closedKey) return activeKey
  const index = tabs.findIndex((tab) => keyOf(tab) === closedKey)
  if (index === -1) return activeKey
  const remaining = tabs.filter((tab) => keyOf(tab) !== closedKey)
  return remaining.length === 0 ? null : keyOf(remaining[index] ?? remaining[remaining.length - 1])
}

export const resolveWorkbenchTabDropEdge = (activeRect: Pick<DOMRect, 'left' | 'width'> | null, overRect: Pick<DOMRect, 'left' | 'width'> | null): WorkbenchTabDropEdge =>
  activeRect && overRect && activeRect.left + activeRect.width / 2 > overRect.left + overRect.width / 2 ? 'end' : 'start'

function sortableContainerId(data: Data | undefined): UniqueIdentifier | null {
  const id = data?.workbenchTabContainerId ?? (data?.sortable as { containerId?: unknown } | undefined)?.containerId
  return typeof id === 'string' || typeof id === 'number' ? id : null
}

function revealActiveTab(strip: HTMLElement) {
  const activeTab = strip.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]')
  if (!activeTab) return
  const s = strip.getBoundingClientRect(), a = activeTab.getBoundingClientRect()
  if (a.left < s.left) strip.scrollLeft -= s.left - a.left
  else if (a.right > s.right) strip.scrollLeft += a.right - s.right
}

/** Shared shell for document-style workbench tabs with uniform shrinking and overflow pinning. */
export function WorkbenchTabStrip({ value, onValueChange, children, flowAction, endActions, endActionsVariant = 'separated', tabVariant = 'default', className, ...props }: Omit<ComponentProps<'div'>, 'children'> & {
  value: string; onValueChange: (value: string) => void; children: ReactNode; flowAction?: ReactNode; endActions?: ReactNode; tabVariant?: 'default' | 'line'; endActionsVariant?: 'separated' | 'inline'
}) {
  const stripRef = useRef<HTMLDivElement | null>(null)
  const [overflowing, setOverflowing] = useState(false)
  useEffect(() => {
    const strip = stripRef.current
    if (!strip) return
    const sync = () => { setOverflowing(strip.scrollWidth > strip.clientWidth + 1); revealActiveTab(strip) }
    sync()
    const ro = new ResizeObserver(sync), mo = new MutationObserver(sync)
    ro.observe(strip); mo.observe(strip, { childList: true, subtree: true, characterData: true })
    return () => { ro.disconnect(); mo.disconnect() }
  }, [])
  useLayoutEffect(() => { if (stripRef.current) revealActiveTab(stripRef.current) }, [overflowing, value])

  return (
    <div data-slot="workbench-tab-strip" className={cn('nova-sidebar flex h-9 shrink-0 items-stretch border-b border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs', className)} {...props}>
      <Tabs value={value} onValueChange={onValueChange} className="h-full min-w-0 flex-1 gap-0">
        <TabsList ref={stripRef} variant={tabVariant} style={{ scrollbarWidth: 'none' }} className="!h-full w-full justify-start gap-1 overflow-x-auto overflow-y-hidden overscroll-x-contain rounded-none bg-transparent px-1 py-0 [&::-webkit-scrollbar]:hidden">
          {children}{!overflowing && flowAction}
        </TabsList>
      </Tabs>
      {overflowing && flowAction}
      {endActions && <div className={cn('flex shrink-0 items-center', endActionsVariant === 'separated' ? 'gap-1 border-l border-[var(--nova-border)] px-2' : 'px-1')}>{endActions}</div>}
    </div>
  )
}

export function WorkbenchTabAddButton({ className, children, ...props }: ComponentProps<typeof Button>) {
  return <Button type="button" variant="ghost" size="icon-xs" className={cn('h-7 w-7 shrink-0 self-center rounded-[var(--nova-radius)] border border-transparent bg-transparent text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]', className)} {...props}>{children ?? <Plus className="size-4" />}</Button>
}

/** Shared sortable document tab with overflow tooltip, pin/close control, and context menu. */
export function WorkbenchDocumentTab({ sortableId, value, label, icon, pinned, closeLabel, data, containerId, menuContent, menuClassName = 'min-w-44', onClose, onDoubleClick }: {
  sortableId: UniqueIdentifier; value: string; label: string; icon?: ReactNode; pinned?: boolean; closeLabel: string
  data?: Data; containerId?: UniqueIdentifier; menuContent: ReactNode; menuClassName?: string; onClose: () => void; onDoubleClick?: () => void
}) {
  const { t } = useTranslation()
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging, isOver, active, over } = useSortable({
    id: sortableId, data: { ...data, label, workbenchTabContainerId: containerId, workbenchTabPreviewIcon: icon },
    attributes: { role: 'tab', roleDescription: t('tab.reorderRole'), tabIndex: 0 },
  })
  const style: CSSProperties = { transform: CSS.Transform.toString(transform), transition }
  const a = sortableContainerId(active?.data.current), o = sortableContainerId(over?.data.current)
  const crossContainer = a !== null && o !== null && a !== o

  return (
    <div ref={setNodeRef} style={style} data-dragging={isDragging ? 'true' : undefined} className={cn("relative h-7 min-w-24 max-w-40 flex-[1_1_10rem] self-center after:absolute after:-right-0.5 after:top-2 after:h-3 after:w-px after:rounded-full after:bg-[var(--nova-border-soft)] after:content-[''] last-of-type:after:hidden", isDragging && 'z-20 opacity-35')}>
      {isOver && !isDragging && !crossContainer && <span data-slot="workbench-tab-drop-indicator" data-edge="start" aria-hidden="true" className="pointer-events-none absolute inset-y-0 left-0 z-30 w-0.5 bg-[var(--nova-accent)] shadow-[0_0_8px_var(--nova-accent)]" />}
      <ContextMenu>
        <ContextMenuTrigger asChild>
          <TabsTrigger {...attributes} {...listeners} ref={setActivatorNodeRef} value={value} className={TAB_TRIGGER_CLASS} onDoubleClick={onDoubleClick}>
            {icon && <span className="shrink-0 text-[var(--nova-text-faint)]">{icon}</span>}
            <OverflowTabTitle label={label} />
            {pinned ? <Pin className="size-3 shrink-0 text-[var(--nova-text-faint)]" aria-hidden="true" /> : (
              <span role="button" tabIndex={-1} aria-label={closeLabel} data-slot="workbench-tab-close" onPointerDown={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()} onClick={(e) => { e.stopPropagation(); onClose() }} className="pointer-events-none -ml-1.5 grid h-4 w-0 shrink-0 place-items-center overflow-hidden rounded-sm opacity-0 transition-[width,margin,opacity,background-color] group-hover/tab:pointer-events-auto group-hover/tab:ml-0 group-hover/tab:w-4 group-hover/tab:opacity-100 group-aria-[selected=true]/tab:pointer-events-auto group-aria-[selected=true]/tab:ml-0 group-aria-[selected=true]/tab:w-4 group-aria-[selected=true]/tab:opacity-100 max-md:pointer-events-auto max-md:ml-0 max-md:w-4 max-md:opacity-100 hover:bg-[var(--nova-hover)]">
                <X className="size-3" />
              </span>
            )}
          </TabsTrigger>
        </ContextMenuTrigger>
        <ContextMenuContent className={menuClassName}>{menuContent}</ContextMenuContent>
      </ContextMenu>
    </div>
  )
}

function OverflowTabTitle({ label }: { label: string }) {
  const ref = useRef<HTMLSpanElement | null>(null)
  const [truncated, setTruncated] = useState(false)
  const [open, setOpen] = useState(false)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const measure = () => setTruncated((cur) => { const next = el.scrollWidth > el.clientWidth + 1; return cur === next ? cur : next })
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    return () => observer.disconnect()
  }, [label])
  return (
    <Tooltip open={truncated && open} onOpenChange={(v) => setOpen(truncated && v)} delayDuration={DEFAULT_TOOLTIP_DELAY_MS}>
      <TooltipTrigger asChild><span ref={ref} data-slot="workbench-tab-title" className={cn('min-w-0 flex-1 overflow-hidden whitespace-nowrap text-left', truncated && 'nova-workbench-tab-title-fade')}>{label}</span></TooltipTrigger>
      {truncated && <TooltipContent side="bottom" sideOffset={6} className="max-w-80 break-words">{label}</TooltipContent>}
    </Tooltip>
  )
}

/** Shared drag sensors, floating preview, insertion indicator, and a11y announcements for tab strips. */
export function WorkbenchTabDragContext({ children, onDragEnd }: { children: ReactNode; onDragEnd: (event: DragEndEvent, dragRect: ClientRect | null) => void }) {
  const { t } = useTranslation()
  const [dragPreview, setDragPreview] = useState<{ label: string; icon?: ReactNode } | null>(null)
  const [dropIndicator, setDropIndicator] = useState<{ edge: WorkbenchTabDropEdge; left: number; top: number; height: number } | null>(null)
  const previewRef = useRef<HTMLDivElement | null>(null)
  const frameRef = useRef<number | null>(null)
  const moveRef = useRef<DragMoveEvent | null>(null)
  const sensors = useSensors(useSensor(MouseSensor, { activationConstraint: { distance: 5 } }), useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 8 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))
  const announcements = useMemo<Announcements>(() => {
    const labelOf = (item: { id: UniqueIdentifier; data: { current?: Data } }) => typeof item.data.current?.label === 'string' && item.data.current.label ? item.data.current.label : String(item.id)
    return {
      onDragStart: ({ active }) => t('tab.reorderPickedUp', { label: labelOf(active) }),
      onDragOver: ({ active, over }) => (over ? t('tab.reorderMoving', { label: labelOf(active), target: labelOf(over) }) : undefined),
      onDragEnd: ({ active, over }) => (over ? t('tab.reorderDropped', { label: labelOf(active), target: labelOf(over) }) : t('tab.reorderCancelled', { label: labelOf(active) })),
      onDragCancel: ({ active }) => t('tab.reorderCancelled', { label: labelOf(active) }),
    }
  }, [t])

  const cancelFrame = () => { if (frameRef.current !== null && typeof window !== 'undefined') { window.cancelAnimationFrame(frameRef.current); frameRef.current = null } }
  const syncIndicator = () => {
    if (typeof window === 'undefined') return
    cancelFrame()
    frameRef.current = window.requestAnimationFrame(() => {
      frameRef.current = null
      const event = moveRef.current
      const resolver = event?.over?.data.current?.workbenchTabDropIndicatorRect
      const custom = typeof resolver === 'function' ? (resolver() as DOMRect | null) : null
      if (custom) { setDropIndicator({ edge: 'end', left: custom.left, top: custom.top, height: custom.height }); return }
      const rect = previewRef.current?.getBoundingClientRect()
      const a = sortableContainerId(event?.active.data.current), o = sortableContainerId(event?.over?.data.current)
      if (!rect || !event?.over?.data.current?.sortable || a === null || o === null || a === o) { setDropIndicator(null); return }
      const edge = resolveWorkbenchTabDropEdge(rect, event.over.rect)
      setDropIndicator({ edge, left: edge === 'end' ? event.over.rect.right - 2 : event.over.rect.left, top: event.over.rect.top, height: event.over.rect.height })
    })
  }
  const clearDrag = () => { cancelFrame(); moveRef.current = null; setDragPreview(null); setDropIndicator(null) }
  useEffect(() => cancelFrame, [])

  return (
    <DndContext
      sensors={sensors} collisionDetection={closestCenter}
      accessibility={{ announcements, screenReaderInstructions: { draggable: t('tab.reorderInstructions') } }}
      onDragStart={(e: DragStartEvent) => { const l = e.active.data.current?.label; setDragPreview({ label: typeof l === 'string' && l ? l : String(e.active.id), icon: e.active.data.current?.workbenchTabPreviewIcon as ReactNode }); syncIndicator() }}
      onDragMove={(e: DragMoveEvent) => { moveRef.current = e; syncIndicator() }}
      onDragCancel={clearDrag}
      onDragEnd={(e: DragEndEvent) => { onDragEnd(e, previewRef.current?.getBoundingClientRect() ?? e.active.rect.current.translated); clearDrag() }}
    >
      {children}
      {typeof document !== 'undefined' && createPortal(
        <>
          <DragOverlay adjustScale={false} zIndex={1000}>
            {dragPreview && (
              <div ref={previewRef} data-slot="workbench-tab-drag-overlay" aria-hidden="true" className="nova-sidebar pointer-events-none flex h-7 w-full cursor-grabbing select-none items-center gap-1.5 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-accent)]/60 bg-[var(--nova-surface-2)] px-2.5 text-xs text-[var(--nova-text)] shadow-[0_16px_38px_rgba(0,0,0,0.3)] ring-1 ring-[var(--nova-accent)]/20">
                {dragPreview.icon && <span className="shrink-0 text-[var(--nova-text-faint)]">{dragPreview.icon}</span>}
                <span className="min-w-0 flex-1 truncate text-left">{dragPreview.label}</span>
              </div>
            )}
          </DragOverlay>
          {dropIndicator && <span data-slot="workbench-tab-drop-indicator" data-edge={dropIndicator.edge} aria-hidden="true" className="pointer-events-none fixed z-[1010] w-0.5 bg-[var(--nova-accent)] shadow-[0_0_8px_var(--nova-accent)]" style={{ left: dropIndicator.left, top: dropIndicator.top, height: dropIndicator.height }} />}
        </>,
        document.body,
      )}
    </DndContext>
  )
}

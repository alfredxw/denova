import { useState, type ComponentProps, type KeyboardEventHandler, type PointerEventHandler, type ReactNode } from 'react'
import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { EyeOff, GripVertical, PanelLeft, Settings, SlidersHorizontal, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuSeparator, ContextMenuTrigger } from '@/components/ui/context-menu'
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem } from '@/components/ui/sidebar'
import { Switch } from '@/components/ui/switch'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { desktopBridge } from '@/lib/desktop'
import { verticalAxisModifiers } from '@/lib/dnd'
import { cn } from '@/lib/utils'

export interface WorkbenchSidebarItem {
  id: string
  label: string
  icon: ReactNode
  active: boolean
  onClick: () => void
}

interface WorkbenchAppSidebarProps {
  expanded: boolean
  activityItems: WorkbenchSidebarItem[]
  customizationItems: WorkbenchSidebarItem[]
  hiddenActivityIDs: string[]
  dragDisabled: boolean
  contextSwitcher: ReactNode
  commandTrigger?: ReactNode
  notice?: ReactNode
  messageCenter: ReactNode
  settingsActive: boolean
  maxWidth: number
  currentWidth: number
  onOpenSettings: () => void
  onToggle: () => void
  onReorder: (activeID: string, overID: string) => void
  onCustomizationReorder: (activeID: string, overID: string) => void
  onActivityVisibilityChange: (id: string, visible: boolean) => void
  onResizePointerDown: PointerEventHandler<HTMLDivElement>
  onResizeKeyDown: KeyboardEventHandler<HTMLDivElement>
}

const SCOPE_PREFIX = 'workspace:'
const sortableID = (id: string) => `${SCOPE_PREFIX}${id}`

/** Full-height application navigation; project structure remains a separate context pane. */
export function WorkbenchAppSidebar({
  expanded, activityItems, customizationItems, hiddenActivityIDs, dragDisabled,
  contextSwitcher, commandTrigger, notice, messageCenter, settingsActive, maxWidth, currentWidth,
  onOpenSettings, onToggle, onReorder, onCustomizationReorder, onActivityVisibilityChange, onResizePointerDown, onResizeKeyDown,
}: WorkbenchAppSidebarProps) {
  const { t } = useTranslation()
  const [customizationOpen, setCustomizationOpen] = useState(false)
  const [contextActivityID, setContextActivityID] = useState<string | null>(null)
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 10 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  )
  const contextActivity = activityItems.find((item) => item.id === contextActivityID)
  const toggleLabel = expanded ? t('workbench.activity.toggleCollapse') : t('common.expand')
  const resizeLabel = t('layout.resize.activityBar')

  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    const a = typeof active.id === 'string' && active.id.startsWith(SCOPE_PREFIX) ? active.id.slice(SCOPE_PREFIX.length) : null
    const b = typeof over?.id === 'string' && over.id.startsWith(SCOPE_PREFIX) ? over.id.slice(SCOPE_PREFIX.length) : null
    if (a && b && a !== b) onReorder(a, b)
  }

  return (
    <>
      <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={verticalAxisModifiers} onDragEnd={handleDragEnd}>
        <ContextMenu>
          <ContextMenuTrigger asChild>
            <Sidebar
              collapsible="icon"
              data-slot="sidebar-container"
              className="nova-activity-bar select-none border-r-0! text-[var(--nova-text-muted)]"
              role="navigation"
              aria-label={t('workbench.sidebar.label')}
              onContextMenuCapture={(event) => {
                const target = event.target instanceof Element ? event.target.closest<HTMLElement>('[data-activity-id]') : null
                setContextActivityID(target?.dataset.activityId || null)
              }}
            >
              <SidebarHeader className="gap-2 p-2">
                <ActivityBarBrandRow expanded={expanded} toggleLabel={toggleLabel} onToggle={onToggle} />
                {contextSwitcher}
                {commandTrigger}
              </SidebarHeader>
              <SidebarContent>
                <SidebarGroup className="p-2">
                  <SidebarMenu className="gap-0.5">
                    <SortableContext items={activityItems.map((item) => sortableID(item.id))} strategy={verticalListSortingStrategy}>
                      {activityItems.map((item) => (
                        <SidebarMenuItem key={sortableID(item.id)}>
                          <SortableActivityButton id={sortableID(item.id)} activityID={item.id} dragDisabled={dragDisabled} label={item.label} onClick={item.onClick} active={item.active}>
                            {item.icon}
                          </SortableActivityButton>
                        </SidebarMenuItem>
                      ))}
                    </SortableContext>
                  </SidebarMenu>
                </SidebarGroup>
              </SidebarContent>
              <SidebarFooter className="gap-1 p-2">
                {notice}
                <SidebarMenu className="gap-0.5">
                  <SidebarMenuItem>{messageCenter}</SidebarMenuItem>
                  <SidebarMenuItem>
                    <ActivityButton label={t('workbench.activity.settings')} onClick={onOpenSettings} active={settingsActive} data-onboarding-anchor="activity-settings">
                      <Settings data-icon="inline-start" />
                    </ActivityButton>
                  </SidebarMenuItem>
                </SidebarMenu>
                <div
                  role="separator"
                  tabIndex={0}
                  aria-label={resizeLabel}
                  aria-orientation="vertical"
                  aria-valuemin={0}
                  aria-valuemax={maxWidth}
                  aria-valuenow={expanded ? Math.round(currentWidth) : 0}
                  aria-valuetext={expanded ? t('workbench.sidebar.expandedWidth', { width: Math.round(currentWidth) }) : t('workbench.sidebar.collapsed')}
                  title={resizeLabel}
                  className="nova-activity-bar-resize-handle"
                  onPointerDown={onResizePointerDown}
                  onKeyDown={onResizeKeyDown}
                />
              </SidebarFooter>
            </Sidebar>
          </ContextMenuTrigger>
          <ContextMenuContent className="min-w-48">
            <ContextMenuItem onSelect={onToggle}>
              <PanelLeft />{t(expanded ? 'workbench.sidebar.collapseAction' : 'workbench.sidebar.expandAction')}
            </ContextMenuItem>
            <ContextMenuSeparator />
            {contextActivity ? (
              <>
                <ContextMenuItem disabled={activityItems.length === 1} onSelect={() => onActivityVisibilityChange(contextActivity.id, false)}>
                  <EyeOff />{t('workbench.sidebar.hideAction')}
                </ContextMenuItem>
                <ContextMenuSeparator />
              </>
            ) : null}
            <ContextMenuItem onSelect={() => setCustomizationOpen(true)}>
              <SlidersHorizontal />{t('workbench.sidebar.customizeAction')}
            </ContextMenuItem>
          </ContextMenuContent>
        </ContextMenu>
      </DndContext>
      <SidebarCustomizationDialog
        open={customizationOpen}
        items={customizationItems}
        hiddenItemIDs={hiddenActivityIDs}
        onOpenChange={setCustomizationOpen}
        onReorder={onCustomizationReorder}
        onVisibilityChange={onActivityVisibilityChange}
      />
    </>
  )
}

export function WorkbenchBrandIcon() {
  return <img src="/favicon.svg" alt="Denova" className="size-6 shrink-0 rounded-[7px]" draggable={false} />
}

function ActivityBarBrandRow({ expanded, toggleLabel, onToggle }: { expanded: boolean; toggleLabel: string; onToggle: () => void }) {
  const desktop = desktopBridge()
  if (desktop?.platform === 'win32') return null
  if (desktop?.platform === 'darwin') return <div className="nova-activity-brand-row" aria-hidden="true" />
  if (desktop) {
    return (
      <div className="nova-activity-brand-row flex h-8 items-center gap-2">
        <span className="flex size-8 shrink-0 items-center justify-center"><WorkbenchBrandIcon /></span>
        {expanded && <span className="truncate text-xs font-semibold tracking-wide text-[var(--nova-text)]">Denova</span>}
      </div>
    )
  }
  const toggle = (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button type="button" variant="ghost" size="icon" aria-label={toggleLabel} data-activity-bar-toggle="true" className="size-8 rounded-[var(--nova-radius)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-[var(--nova-field-focus-border)]" onClick={onToggle}>
          <PanelLeft />
        </Button>
      </TooltipTrigger>
      <TooltipContent side={expanded ? 'bottom' : 'right'} align="center">{toggleLabel}</TooltipContent>
    </Tooltip>
  )
  if (expanded) {
    return (
      <div className="nova-activity-brand-row grid h-8 grid-cols-[2rem_minmax(0,1fr)_2rem] items-center gap-2">
        <span className="nova-activity-brand-icon flex size-8 items-center justify-center"><WorkbenchBrandIcon /></span>
        <span className="truncate text-xs font-semibold tracking-wide text-[var(--nova-text)]">Denova</span>
        {toggle}
      </div>
    )
  }
  return (
    <div className="nova-activity-brand-row group/activity-toggle relative flex size-8 items-center justify-center">
      <span className="nova-activity-brand-icon pointer-events-none flex size-8 items-center justify-center opacity-100 transition-opacity group-hover/activity-toggle:opacity-0 group-focus-within/activity-toggle:opacity-0 motion-reduce:transition-none"><WorkbenchBrandIcon /></span>
      <span className="nova-activity-brand-toggle absolute inset-0 flex items-center justify-center opacity-0 transition-opacity group-hover/activity-toggle:opacity-100 group-focus-within/activity-toggle:opacity-100 motion-reduce:transition-none">{toggle}</span>
    </div>
  )
}

function SortableActivityButton({ id, activityID, dragDisabled, ...props }: Omit<ComponentProps<'button'>, 'id'> & {
  id: string; activityID: string; dragDisabled: boolean; label: string; children: ReactNode; active: boolean
}) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id, disabled: dragDisabled })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={isDragging ? 'relative z-20 opacity-80' : undefined}>
      <ActivityButton data-activity-id={activityID} data-onboarding-anchor={`activity-${activityID}`} {...(dragDisabled ? {} : attributes)} {...(dragDisabled ? {} : listeners)} {...props} />
    </div>
  )
}

function ActivityButton({ label, children, className, active = false, ...props }: ComponentProps<'button'> & { label: string; children: ReactNode; active?: boolean }) {
  return (
    <SidebarMenuButton
      tooltip={label}
      isActive={active}
      className={cn(
        'relative h-9 gap-2 text-xs text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] data-[active=true]:bg-[var(--nova-active)] data-[active=true]:text-[var(--nova-text)]',
        desktopBridge() ? 'group-data-[collapsible=icon]:h-12! group-data-[collapsible=icon]:w-full! group-data-[collapsible=icon]:p-1!' : 'group-data-[collapsible=icon]:h-9! group-data-[collapsible=icon]:w-8!',
        className,
      )}
      {...props}
      aria-current={active ? 'page' : undefined}
    >
      <span className="relative z-10 flex size-4 shrink-0 items-center justify-center">{children}</span>
      <span className="relative z-10 min-w-0 truncate text-left font-medium">{label}</span>
    </SidebarMenuButton>
  )
}

function SidebarCustomizationDialog({ open, items, hiddenItemIDs, onOpenChange, onReorder, onVisibilityChange }: {
  open: boolean
  items: Pick<WorkbenchSidebarItem, 'id' | 'label' | 'icon'>[]
  hiddenItemIDs: string[]
  onOpenChange: (open: boolean) => void
  onReorder: (activeID: string, overID: string) => void
  onVisibilityChange: (id: string, visible: boolean) => void
}) {
  const { t } = useTranslation()
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 6 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))
  const hiddenIDs = new Set(hiddenItemIDs)
  const visibleCount = items.filter((item) => !hiddenIDs.has(item.id)).length
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent showCloseButton={false} className="max-h-[min(90dvh,44rem)] grid-rows-[auto_minmax(0,1fr)] gap-5 overflow-hidden p-0 sm:max-w-[36rem]">
        <DialogHeader className="relative gap-1.5 px-5 pt-5 pr-14">
          <DialogTitle className="text-lg">{t('workbench.sidebar.customizeTitle')}</DialogTitle>
          <DialogDescription>{t('workbench.sidebar.customizeDescription')}</DialogDescription>
          <DialogClose asChild>
            <Button type="button" variant="ghost" size="icon-sm" className="absolute top-3 right-3">
              <X /><span className="sr-only">{t('common.close')}</span>
            </Button>
          </DialogClose>
        </DialogHeader>
        <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={({ active, over }) => { if (typeof active.id === 'string' && typeof over?.id === 'string' && active.id !== over.id) onReorder(active.id, over.id) }}>
          <SortableContext items={items.map((item) => item.id)} strategy={verticalListSortingStrategy}>
            <div className="min-h-0 overflow-y-auto px-5 pb-5">
              <div className="overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--nova-surface)]">
                {items.map((item) => {
                  const visible = !hiddenIDs.has(item.id)
                  return <CustomizationRow key={item.id} item={item} visible={visible} disabled={visible && visibleCount === 1} onVisibilityChange={(v) => onVisibilityChange(item.id, v)} />
                })}
              </div>
            </div>
          </SortableContext>
        </DndContext>
      </DialogContent>
    </Dialog>
  )
}

function CustomizationRow({ item, visible, disabled, onVisibilityChange }: {
  item: Pick<WorkbenchSidebarItem, 'id' | 'label' | 'icon'>; visible: boolean; disabled: boolean; onVisibilityChange: (visible: boolean) => void
}) {
  const { t } = useTranslation()
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging } = useSortable({ id: item.id })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={cn('flex min-h-12 items-center gap-2 border-b border-[var(--nova-border)] px-3 text-sm last:border-b-0', isDragging && 'relative z-10 bg-[var(--nova-active)] shadow-sm')}>
      <button ref={setActivatorNodeRef} type="button" className="flex size-7 touch-none items-center justify-center rounded-md text-[var(--nova-text-faint)] outline-none hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-2 focus-visible:ring-[var(--nova-field-focus-border)] active:cursor-grabbing" aria-label={t('workbench.sidebar.dragItem', { label: item.label })} {...attributes} {...listeners}>
        <GripVertical className="size-4" />
      </button>
      <span className="flex size-5 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">{item.icon}</span>
      <span className={cn('min-w-0 flex-1 truncate font-medium', visible ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]')}>{item.label}</span>
      <Switch checked={visible} disabled={disabled} aria-label={t('workbench.sidebar.visibilityLabel', { label: item.label })} onCheckedChange={onVisibilityChange} />
    </div>
  )
}

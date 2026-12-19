import { cloneElement, isValidElement, useEffect, useId, useMemo, useState, type ComponentProps, type CSSProperties, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { AnimatePresence, motion } from 'motion/react'
import {
  BarChart3, BookOpen, Bot, Check, ChevronDown, Clock3, Database, EyeOff, FolderOpen, Gamepad2,
  GripVertical, History, LibraryBig, Loader2, Package, PanelLeft, PenLine, Route, Search, Settings,
  SlidersHorizontal, Sparkles, Star, Terminal, X, type LucideIcon,
} from 'lucide-react'
import { BookCoverThumbnail } from '@/components/Home/BookCoverThumbnail'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import { WorkspaceLayout } from '@/components/layout/workspace-layout'
import { WorkspaceMobileLayout } from '@/components/layout/workspace-mobile-layout'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { MobileWorkspaceHeader, MobileWorkspaceHeaderOutlet, MobileWorkspaceHeaderProvider } from '@/components/layout/mobile-workspace-header'
import { closeMobilePanes, MOBILE_PROJECT_OPEN_EVENT, MOBILE_WRITING_VIEW_EVENT, type MobileWritingView } from '@/components/layout/mobile-pane-events'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuSeparator, ContextMenuTrigger } from '@/components/ui/context-menu'
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarProvider } from '@/components/ui/sidebar'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { commandPaletteShortcutLabel } from '@/features/command-palette/mru'
import { MessageCenterButton } from '@/features/messages/MessageCenter'
import { requestUpdateNotes } from '@/features/settings/update-events'
import type { AutomationMessageNavigation } from '@/features/messages/types'
import { requestAutomationNavigation } from '@/features/automations/automation-navigation'
import { setActivityMessageUnreadCount, useActivitySummary } from '@/features/activity/use-activity-summary'
import { WRITING_AGENT_INIT_EVENT } from '@/features/onboarding/events'
import { usePluginPages } from '@/features/platform/use-plugin-pages'
import { localized } from '@/features/platform/api'
import type { WorkbenchNotice } from '@/features/notices/use-workbench-notice'
import type { InteractiveSubmode } from '@/features/interactive/types'
import { useIsMobile } from '@/hooks/useIsMobile'
import { formatDateTime, formatLocaleNumber } from '@/i18n'
import { desktopBridge } from '@/lib/desktop'
import { verticalAxisModifiers } from '@/lib/dnd'
import { DENOVA_GITHUB_URL } from '@/lib/product-links'
import { cn } from '@/lib/utils'
import type { BookRecord, ChapterStructure, WorkspaceSummary } from '@/lib/api'
import { useWorkspaceStore, type WorkspaceMode } from '@/stores/workspace-store'
import { useActivityBarWidth } from './use-activity-bar-width'
import {
  isActivityItemID, mergeVisibleActivityOrder, readStoredActivityOrder, readStoredHiddenActivityIDs,
  sortActivityItems, storeActivityOrder, storeHiddenActivityIDs, type ActivityItem, type ActivityItemID,
} from './workbench-activity-order'

export type WorkbenchPresentedLayout = 'writing' | 'interactive' | 'full'

interface WorkbenchShellProps {
  mode: WorkspaceMode; presentedLayout: WorkbenchPresentedLayout; currentBookName: string; workspace: string
  books: BookRecord[]; summary: WorkspaceSummary | null; projectVisible: boolean; activityBarExpanded: boolean
  settingsOpen: boolean; developerMode?: boolean; sidebar: ReactNode; main: ReactNode; rightPanelContent: ReactNode
  rightPanelRailVisible?: boolean; centerFocus?: boolean; notice?: WorkbenchNotice | null
  onSetMode: (mode: WorkspaceMode) => void; onToggleActivityBarExpanded: () => void
  onSetInteractiveSubmode: (mode: InteractiveSubmode) => void; onToggleSettings: () => void; onCloseSettings: () => void
  onQuickSwitchBook: (path: string) => Promise<boolean>; onDismissNotice?: () => void
}

const SCOPE_PREFIX = 'workspace:'
const sortableID = (id: string) => `${SCOPE_PREFIX}${id}`
const STATIC_ROUTES: Array<[ActivityItemID, string, WorkspaceMode, LucideIcon, string?]> = [
  ['writing', 'workbench.activity.writing', 'ide', PenLine], ['lore', 'workbench.activity.lore', 'lore', Database],
  ['teller', 'workbench.activity.teller', 'presets', SlidersHorizontal], ['statistics', 'workbench.activity.statistics', 'statistics', BarChart3, 'size-4'],
  ['market', 'workbench.activity.market', 'market', Package, 'size-4'], ['agentchat', 'workbench.activity.agentchat', 'agentchat', Terminal],
  ['books', 'workbench.activity.books', 'books', BookOpen], ['trajectory', 'workbench.activity.trajectory', 'trajectory', Route],
  ['versions', 'workbench.activity.versions', 'versions', History], ['skills', 'workbench.activity.skills', 'skills', Sparkles],
  ['agents', 'workbench.activity.agents', 'agents', Bot],
]

export function WorkbenchShell({
  mode, presentedLayout, currentBookName, workspace, books, summary, projectVisible,
  activityBarExpanded: storedExpanded, settingsOpen, developerMode = false,
  sidebar, main, rightPanelContent, rightPanelRailVisible = false, centerFocus = false, notice,
  onSetMode, onToggleActivityBarExpanded, onSetInteractiveSubmode, onToggleSettings, onCloseSettings, onQuickSwitchBook, onDismissNotice,
}: WorkbenchShellProps) {
  const { t, i18n } = useTranslation()
  const isMobile = useIsMobile()
  const pluginPages = usePluginPages()
  const statisticsEnabled = useQuery(settingsQueryOptions(GLOBAL_SETTINGS_TARGET)).data?.effective.statistics_enabled !== false
  const setCommandOpen = useWorkspaceStore((state) => state.setCommandOpen)
  const [activityOrder, setActivityOrder] = useState<ActivityItemID[]>(readStoredActivityOrder)
  const [hiddenActivityIDs, setHiddenActivityIDs] = useState<ActivityItemID[]>(readStoredHiddenActivityIDs)
  const [customizationOpen, setCustomizationOpen] = useState(false)
  const [contextActivityID, setContextActivityID] = useState<string | null>(null)
  const [mobileProjectOpenNonce, setMobileProjectOpenNonce] = useState(0)
  const activityBarSizing = useActivityBarWidth({ enabled: !isMobile, expanded: storedExpanded, onToggle: onToggleActivityBarExpanded })
  const expanded = activityBarSizing.expanded
  const compactDesktopNav = !expanded && Boolean(desktopBridge())
  const { message_unread_count: messageUnread = 0, automation_inbox_unread_count: automationInboxUnread = 0, automation_running_count: automationRunning = 0 } = useActivitySummary().data ?? {}
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 10 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))
  const [mainContentHost] = useState(() => {
    const host = createStablePortalHost('h-full min-h-0 w-full min-w-0 overflow-hidden')
    if (host) host.dataset.novaWorkbenchMainHost = 'true'
    return host
  })

  const writingContentVisible = presentedLayout === 'writing'
  const isRouteActive = (target: WorkspaceMode) => mode === target && !settingsOpen
  const openRoute = (nextMode: WorkspaceMode) => { if (settingsOpen) onCloseSettings(); onSetMode(nextMode) }
  const openAutomationNotification = (target: AutomationMessageNavigation) => { if (settingsOpen) onCloseSettings(); requestAutomationNavigation(target); onSetMode('automations') }

  const allActivityItems = useMemo<ActivityItem[]>(() => sortActivityItems([
    ...(pluginPages.data ?? []).map((p) => { const id = `plugin:${p.pluginId}/${p.id}` as const; return { id, label: localized(p.title, i18n.language), onClick: () => openRoute(id), active: isRouteActive(id), icon: <BookOpen className="h-4 w-4" /> } }),
    ...STATIC_ROUTES.filter(([id]) => (id !== 'statistics' || statisticsEnabled) && (id !== 'trajectory' || developerMode)).map(([id, key, target, Icon, cls = 'h-4 w-4']) => ({ id, label: t(key), onClick: () => openRoute(target), active: isRouteActive(target), icon: <Icon className={cls} /> })),
    { id: 'story', label: t('workbench.activity.game'), onClick: () => { if (settingsOpen) onCloseSettings(); onSetInteractiveSubmode('story'); onSetMode('interactive') }, active: isRouteActive('interactive'), icon: <Gamepad2 className="h-4 w-4" /> },
    {
      id: 'automations', label: t('workbench.activity.automations'), onClick: () => openRoute('automations'), active: isRouteActive('automations'),
      icon: <span className="relative inline-flex size-3 items-center justify-center"><Clock3 className="size-3" />{automationRunning > 0 && <span className="absolute -bottom-1 -left-1 h-2 w-2 rounded-full bg-[var(--nova-success)] ring-2 ring-[var(--nova-surface)]" />}{automationInboxUnread > 0 && <span className="absolute -right-1.5 -top-1.5 min-w-3 rounded-full bg-[var(--nova-danger-border)] px-0.5 text-center text-[8px] leading-3 text-white">{automationInboxUnread > 9 ? '9+' : automationInboxUnread}</span>}</span>,
    },
  ], activityOrder), [activityOrder, automationInboxUnread, automationRunning, developerMode, i18n.language, mode, pluginPages.data, settingsOpen, statisticsEnabled, t])

  const effectiveHiddenIDs = allActivityItems.length > 0 && allActivityItems.every((i) => hiddenActivityIDs.includes(i.id)) ? hiddenActivityIDs.filter((id) => id !== allActivityItems[0].id) : hiddenActivityIDs
  const activityItems = allActivityItems.filter((i) => !effectiveHiddenIDs.includes(i.id))
  useEffect(() => { if (effectiveHiddenIDs.length !== hiddenActivityIDs.length) { setHiddenActivityIDs(effectiveHiddenIDs); storeHiddenActivityIDs(effectiveHiddenIDs) } }, [effectiveHiddenIDs, hiddenActivityIDs])

  const reorderFrom = (list: ActivityItem[], activeId: string, overId: string) => {
    if (!isActivityItemID(activeId) || !isActivityItemID(overId)) return
    const ids = list.map((i) => i.id), oldIdx = ids.indexOf(activeId), newIdx = ids.indexOf(overId)
    if (oldIdx < 0 || newIdx < 0) return
    const nextOrder = mergeVisibleActivityOrder(arrayMove(ids, oldIdx, newIdx), activityOrder)
    setActivityOrder(nextOrder); storeActivityOrder(nextOrder)
  }
  const handleVisibilityChange = (id: string, visible: boolean) => {
    if (!isActivityItemID(id) || (!visible && activityItems.length <= 1)) return
    const nextHidden = visible ? effectiveHiddenIDs.filter((x) => x !== id) : [...new Set([...effectiveHiddenIDs, id])]
    setHiddenActivityIDs(nextHidden); storeHiddenActivityIDs(nextHidden)
    if (!visible && allActivityItems.find((i) => i.id === id)?.active) allActivityItems.find((i) => !nextHidden.includes(i.id))?.onClick()
  }

  const openUpdateNotice = () => { if (notice?.kind === 'update') requestUpdateNotes({ fromVersion: notice.currentVersion, toVersion: notice.latestVersion }) }
  const mainContentPortal = mainContentHost ? createPortal(main, mainContentHost, 'workbench-main-content') : null
  const mainContentSlot = <StablePortalSlot host={mainContentHost} fallback={main} wrapFallback={false} data-nova-workbench-main-slot="true" className="h-full min-h-0 w-full min-w-0 overflow-hidden" />
  const bookSwitcherBase = { books, currentBookName, currentStructure: summary?.structure, currentChapterCount: summary?.chapter_count, currentWordCount: summary?.total_words, workspace }

  if (isMobile) {
    const mobileProjectSidebar = sidebar && isValidElement<{ mobileOpenNonce?: number }>(sidebar)
      ? cloneElement(sidebar, { mobileOpenNonce: mobileProjectOpenNonce })
      : sidebar
    return (
      <MobileWorkspaceHeaderProvider route={presentedLayout}>
        <WorkspaceMobileLayout
          topBar={<MobileWorkspaceHeaderOutlet title={settingsOpen ? t('workbench.activity.settings') : allActivityItems.find((i) => i.active)?.label || currentBookName} />}
          navigationTools={(
            <div className="nova-mobile-navigation-tools flex min-w-0 flex-col gap-3">
              <div className="nova-mobile-book-context">
                <span className="nova-mobile-section-label">{t('workbench.mobile.currentBook')}</span>
                <BookSwitcher {...bookSwitcherBase} compact onSwitchBook={async (p) => { const ok = await onQuickSwitchBook(p); if (ok) closeMobilePanes(); return ok }} onManageBooks={() => { closeMobilePanes(); openRoute('books') }} />
              </div>
              <div className="nova-mobile-quick-actions grid grid-cols-2 gap-2">
                <Button variant="secondary" className="w-full" onClick={() => { closeMobilePanes(); setCommandOpen(true) }} aria-label={t('command.openButton')}><Search />{t('command.openButton')}</Button>
                <MessageCenterButton showLabel className="!min-h-11 !w-full justify-center" unreadCount={messageUnread} onUnreadCountChange={setActivityMessageUnreadCount} onOpenAutomation={openAutomationNotification} />
              </div>
              <AnimatePresence>{notice && <WorkbenchNoticePill key={`${notice.kind}:${notice.kind === 'update' ? notice.latestVersion : 'star'}`} expanded notice={notice} starSecondaryText="description" onOpenUpdate={() => { closeMobilePanes(); openUpdateNotice() }} onDismiss={onDismissNotice} />}</AnimatePresence>
            </div>
          )}
          main={writingContentVisible ? <MobileWritingWorkspace editor={mainContentSlot} agent={rightPanelContent} /> : mainContentSlot}
          activityItems={allActivityItems}
          projectDrawer={sidebar ? { id: 'project', title: t('workbench.mobile.project'), icon: <PanelLeft className="h-4 w-4" />, side: 'right', content: mobileProjectSidebar, onOpen: () => setMobileProjectOpenNonce((nonce) => nonce + 1) } : undefined}
          settingsItem={{ id: 'settings', label: t('workbench.activity.settings'), icon: <Settings className="h-4 w-4" />, active: settingsOpen, onClick: onToggleSettings }}
          closeLabel={t('common.close')} navigationLabel={t('workbench.mobile.navigation')}
        />
        {mainContentPortal}
      </MobileWorkspaceHeaderProvider>
    )
  }

  const commandShortcut = commandPaletteShortcutLabel()
  const commandTriggerLabel = t('command.triggerTooltip', { shortcut: commandShortcut })
  const resizeLabel = t('layout.resize.activityBar')
  const contextActivity = activityItems.find((i) => i.id === contextActivityID)
  const commandButton = (
    <button type="button" data-testid="workbench-command-trigger" aria-label={commandTriggerLabel} onClick={() => setCommandOpen(true)} className={cn('nova-workbench-context-trigger flex min-w-0 select-none items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] outline-none transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-2 focus-visible:ring-[var(--nova-field-focus-border)]', expanded ? 'h-8 w-full justify-between gap-2 px-2.5 text-[11px]' : compactDesktopNav ? 'h-9 w-full justify-center px-1' : 'h-9 w-8 justify-center p-0')}>
      <span className="flex min-w-0 items-center gap-1.5"><Search aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />{expanded && <span className="truncate font-medium">{t('command.openButton')}</span>}</span>
      {expanded && <kbd className="shrink-0 font-mono text-[10px] text-[var(--nova-text-faint)]">{commandShortcut}</kbd>}
    </button>
  )

  return (
    <MobileWorkspaceHeaderProvider route={presentedLayout}>
      <SidebarProvider open={expanded} style={{ '--sidebar-width': `${activityBarSizing.width}px`, '--sidebar-width-icon': 'var(--nova-desktop-navigation-width, 48px)' } as CSSProperties}>
        <WorkspaceLayout
          appSidebar={(
            <>
              <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={verticalAxisModifiers} onDragEnd={({ active, over }: DragEndEvent) => {
                const strip = (id: unknown) => (typeof id === 'string' && id.startsWith(SCOPE_PREFIX) ? id.slice(SCOPE_PREFIX.length) : null)
                const a = strip(active.id), b = strip(over?.id)
                if (a && b && a !== b) reorderFrom(activityItems, a, b)
              }}>
                <ContextMenu>
                  <ContextMenuTrigger asChild>
                    <Sidebar collapsible="icon" data-slot="sidebar-container" role="navigation" aria-label={t('workbench.sidebar.label')} className="nova-activity-bar select-none border-r-0! text-[var(--nova-text-muted)]" onContextMenuCapture={(e) => setContextActivityID(e.target instanceof Element ? e.target.closest<HTMLElement>('[data-activity-id]')?.dataset.activityId || null : null)}>
                      <SidebarHeader className="gap-2 p-2">
                        <ActivityBarBrandRow expanded={expanded} toggleLabel={t(expanded ? 'workbench.activity.toggleCollapse' : 'common.expand')} onToggle={onToggleActivityBarExpanded} />
                        <BookSwitcher {...bookSwitcherBase} iconOnly={!expanded && !compactDesktopNav} onSwitchBook={onQuickSwitchBook} onManageBooks={() => openRoute('books')} />
                        {expanded ? commandButton : <Tooltip><TooltipTrigger asChild>{commandButton}</TooltipTrigger><TooltipContent side="right" align="center">{commandTriggerLabel}</TooltipContent></Tooltip>}
                      </SidebarHeader>
                      <SidebarContent><SidebarGroup className="p-2"><SidebarMenu className="gap-0.5">
                        <SortableContext items={activityItems.map((i) => sortableID(i.id))} strategy={verticalListSortingStrategy}>
                          {activityItems.map((item) => (
                            <SidebarMenuItem key={sortableID(item.id)}>
                              <SortableActivityButton id={sortableID(item.id)} activityID={item.id} dragDisabled={settingsOpen} label={item.label} onClick={item.onClick} active={item.active}>{item.icon}</SortableActivityButton>
                            </SidebarMenuItem>
                          ))}
                        </SortableContext>
                      </SidebarMenu></SidebarGroup></SidebarContent>
                      <SidebarFooter className="gap-1 p-2">
                        <AnimatePresence>{notice && <WorkbenchNoticePill key={`${notice.kind}:${notice.kind === 'update' ? notice.latestVersion : 'star'}`} expanded={expanded} notice={notice} onOpenUpdate={openUpdateNotice} onDismiss={onDismissNotice} />}</AnimatePresence>
                        <SidebarMenu className="gap-0.5">
                          <SidebarMenuItem><MessageCenterButton className={cn('nova-activity-message-button', compactDesktopNav ? 'h-12! w-full! min-w-0!' : !expanded && 'h-9! w-8! min-w-8!')} showLabel={expanded || compactDesktopNav} unreadCount={messageUnread} onUnreadCountChange={setActivityMessageUnreadCount} onOpenAutomation={openAutomationNotification} /></SidebarMenuItem>
                          <SidebarMenuItem><ActivityButton label={t('workbench.activity.settings')} onClick={onToggleSettings} active={settingsOpen} data-onboarding-anchor="activity-settings"><Settings data-icon="inline-start" /></ActivityButton></SidebarMenuItem>
                        </SidebarMenu>
                        <div role="separator" tabIndex={0} aria-label={resizeLabel} aria-orientation="vertical" aria-valuemin={0} aria-valuemax={activityBarSizing.maxWidth} aria-valuenow={expanded ? Math.round(activityBarSizing.width) : 0} aria-valuetext={expanded ? t('workbench.sidebar.expandedWidth', { width: Math.round(activityBarSizing.width) }) : t('workbench.sidebar.collapsed')} title={resizeLabel} className="nova-activity-bar-resize-handle" onPointerDown={activityBarSizing.onResizePointerDown} onKeyDown={activityBarSizing.onResizeKeyDown} />
                      </SidebarFooter>
                    </Sidebar>
                  </ContextMenuTrigger>
                  <ContextMenuContent className="min-w-48">
                    <ContextMenuItem onSelect={onToggleActivityBarExpanded}><PanelLeft />{t(expanded ? 'workbench.sidebar.collapseAction' : 'workbench.sidebar.expandAction')}</ContextMenuItem>
                    <ContextMenuSeparator />
                    {contextActivity && <><ContextMenuItem disabled={activityItems.length === 1} onSelect={() => handleVisibilityChange(contextActivity.id, false)}><EyeOff />{t('workbench.sidebar.hideAction')}</ContextMenuItem><ContextMenuSeparator /></>}
                    <ContextMenuItem onSelect={() => setCustomizationOpen(true)}><SlidersHorizontal />{t('workbench.sidebar.customizeAction')}</ContextMenuItem>
                  </ContextMenuContent>
                </ContextMenu>
              </DndContext>
              <SidebarCustomizationDialog open={customizationOpen} items={allActivityItems} hiddenItemIDs={effectiveHiddenIDs} onOpenChange={setCustomizationOpen} onReorder={(a, b) => reorderFrom(allActivityItems, a, b)} onVisibilityChange={handleVisibilityChange} />
            </>
          )}
          routeLayoutKey={presentedLayout} sidebar={sidebar} sidebarVisible={writingContentVisible && projectVisible} main={mainContentSlot}
          rightPanel={rightPanelContent} rightPanelVisible={writingContentVisible && Boolean(rightPanelContent)}
          rightPanelRailVisible={rightPanelRailVisible && writingContentVisible && Boolean(rightPanelContent)} centerFocus={centerFocus && writingContentVisible}
        />
      </SidebarProvider>
      {mainContentPortal}
    </MobileWorkspaceHeaderProvider>
  )
}

function MobileWritingWorkspace({ editor, agent }: { editor: ReactNode; agent: ReactNode }) {
  const { t } = useTranslation()
  const [view, setView] = useState<MobileWritingView>('editor')
  useEffect(() => {
    const openAgent = () => setView('agent'), changeView = (e: Event) => setView((e as CustomEvent<MobileWritingView>).detail)
    window.addEventListener(MOBILE_WRITING_VIEW_EVENT, changeView)
    window.addEventListener(WRITING_AGENT_INIT_EVENT, openAgent)
    return () => { window.removeEventListener(MOBILE_WRITING_VIEW_EVENT, changeView); window.removeEventListener(WRITING_AGENT_INIT_EVENT, openAgent) }
  }, [])
  return (
    <Tabs value={view} onValueChange={(v) => { if (v === 'editor' || v === 'agent') setView(v) }} className="flex h-full min-h-0 flex-col gap-0">
      <MobileWorkspaceHeader route="writing">
        <div className="flex min-w-0 flex-1 justify-center">
          <TabsList className="nova-mobile-view-tabs" aria-label={t('workbench.mobile.writingViews')}>
            <TabsTrigger value="editor" className="min-w-20 px-4">{t('workbench.mobile.editor')}</TabsTrigger>
            <TabsTrigger value="agent" className="min-w-20 px-4">{t('workbench.mobile.agent')}</TabsTrigger>
          </TabsList>
        </div>
        <Button variant="ghost" size="icon" aria-label={t('workbench.mobile.files')} onClick={() => window.dispatchEvent(new Event(MOBILE_PROJECT_OPEN_EVENT))}><FolderOpen /></Button>
      </MobileWorkspaceHeader>
      <TabsContent value="editor" forceMount className="mt-0 min-h-0 flex-1 data-[state=inactive]:hidden">{editor}</TabsContent>
      <TabsContent value="agent" forceMount className="mt-0 min-h-0 flex-1 data-[state=inactive]:hidden">{agent}</TabsContent>
    </Tabs>
  )
}

function BookSwitcher({ books, currentBookName, currentChapterCount, currentStructure, currentWordCount, workspace, compact = false, iconOnly = false, onSwitchBook, onManageBooks }: {
  books: BookRecord[]; currentBookName: string; currentStructure?: ChapterStructure; currentChapterCount?: number
  currentWordCount?: number; workspace: string; compact?: boolean; iconOnly?: boolean; onSwitchBook: (path: string) => Promise<boolean>; onManageBooks: () => void
}) {
  const { t } = useTranslation()
  const menuLabelID = useId()
  const [open, setOpen] = useState(false)
  const [switchingPath, setSwitchingPath] = useState('')
  const idx = workspace ? books.findIndex((b) => b.path === workspace) : -2
  const orderedBooks = !workspace ? books
    : idx === -1 ? [{ project_id: '', name: currentBookName, path: workspace, author: '', last_opened_at: '' }, ...books]
      : books.map((b, i) => (i === idx ? { ...b, name: currentBookName || b.name } : b))

  const selectBook = async (book: BookRecord) => {
    if (book.path === workspace) { setOpen(false); return }
    setSwitchingPath(book.path)
    try { if (await onSwitchBook(book.path)) setOpen(false) }
    catch (error) { console.error('[BookSwitcher.tsx] Failed to switch books', { from: workspace, to: book.path, error }) }
    finally { setSwitchingPath('') }
  }
  const detail = (book: BookRecord, current: boolean) => {
    if (current) {
      if (typeof currentChapterCount === 'number' && typeof currentWordCount === 'number') return t(currentStructure === 'sections' ? 'bookStructure.statsSections' : 'workbench.bookSwitcher.stats', { chapters: formatLocaleNumber(currentChapterCount), words: formatLocaleNumber(currentWordCount) })
      return typeof currentChapterCount === 'number' ? t(currentStructure === 'sections' ? 'bookStructure.sectionCount' : 'common.chapters', { count: formatLocaleNumber(currentChapterCount) }) : t('workbench.bookSwitcher.current')
    }
    const lastOpened = formatDateTime(book.last_opened_at)
    return lastOpened ? t('workbench.bookSwitcher.lastOpened', { time: lastOpened }) : book.author.trim() || t('workbench.bookSwitcher.book')
  }
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger asChild>
        <button type="button" data-slot="workbench-context-switcher-trigger" aria-label={t('workbench.bookSwitcher.trigger', { title: currentBookName })} className={cn('nova-workbench-context-trigger flex min-w-0 select-none items-center justify-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] outline-none transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-2 focus-visible:ring-[var(--nova-field-focus-border)] data-[state=open]:border-[var(--nova-field-focus-border)] data-[state=open]:bg-[var(--nova-active)] data-[state=open]:text-[var(--nova-text)]', iconOnly ? 'h-9 w-8 p-0' : compact ? 'h-8 max-w-[34vw] px-2 text-[11px]' : 'h-9 w-full max-w-none justify-start px-2.5 text-[11px]')}>
          <BookOpen aria-hidden="true" className={cn('h-3.5 w-3.5 shrink-0', compact && !iconOnly && 'hidden')} />
          <span className={cn('min-w-0 truncate font-medium', iconOnly && 'sr-only')}>{currentBookName}</span>
          {compact && !iconOnly && <ChevronDown aria-hidden="true" className="ml-auto h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" sideOffset={6} collisionPadding={8} aria-labelledby={menuLabelID} className="max-h-[min(32rem,calc(100vh-3.5rem))] w-[22rem] max-w-[calc(100vw-1rem)] gap-0 overflow-hidden border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)] ring-0">
        <div id={menuLabelID} className="shrink-0 px-3 pb-2 pt-3 text-[11px] font-medium text-[var(--nova-text-faint)]">{t('workbench.bookSwitcher.title')}</div>
        <DropdownMenuGroup className="max-h-[min(21rem,calc(100vh-10rem))] overflow-y-auto px-1.5 pb-1.5">
          {orderedBooks.length > 0 ? orderedBooks.map((book) => {
            const current = book.path === workspace
            return (
              <DropdownMenuItem key={book.path} aria-current={current ? 'page' : undefined} disabled={Boolean(switchingPath)} className={cn('min-h-14 gap-2.5 border-b border-[var(--nova-border)] px-2 py-1.5 last:border-b-0 focus:bg-[var(--nova-hover)] focus:text-[var(--nova-text)]', current && 'bg-[var(--nova-active)]')} onSelect={(e) => { e.preventDefault(); void selectBook(book) }}>
                <BookCoverThumbnail book={book} version={book.cover_updated_at} decorative className="h-11 w-8 shrink-0 rounded-[4px]" iconClassName="h-3.5 w-3.5 text-[var(--nova-text-faint)]" />
                <span className="min-w-0 flex-1"><span className="block truncate text-xs font-medium text-[var(--nova-text)]">{book.name}</span><span className="mt-0.5 block truncate text-[10px] text-[var(--nova-text-faint)]">{detail(book, current)}</span></span>
                {book.path === switchingPath ? <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--nova-text-muted)]" /> : current ? <Check className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" /> : null}
              </DropdownMenuItem>
            )
          }) : <div className="px-3 py-5 text-center text-[11px] text-[var(--nova-text-faint)]">{t('workbench.bookSwitcher.empty')}</div>}
        </DropdownMenuGroup>
        <DropdownMenuSeparator className="mx-0 my-0 bg-[var(--nova-border)]" />
        <DropdownMenuItem className="m-1.5 min-h-9 gap-2 px-2 text-xs text-[var(--nova-text-muted)] focus:bg-[var(--nova-hover)] focus:text-[var(--nova-text)]" onSelect={() => { setOpen(false); onManageBooks() }}><LibraryBig className="h-3.5 w-3.5" />{t('workbench.bookSwitcher.manage')}</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function ActivityBarBrandRow({ expanded, toggleLabel, onToggle }: { expanded: boolean; toggleLabel: string; onToggle: () => void }) {
  const desktop = desktopBridge()
  const icon = <img src="/favicon.svg" alt="Denova" className="size-6 shrink-0 rounded-[7px]" draggable={false} />
  if (desktop?.platform === 'win32') return null
  if (desktop?.platform === 'darwin') return <div className="nova-activity-brand-row" aria-hidden="true" />
  if (desktop) return <div className="nova-activity-brand-row flex h-8 items-center gap-2"><span className="flex size-8 shrink-0 items-center justify-center">{icon}</span>{expanded && <span className="truncate text-xs font-semibold tracking-wide text-[var(--nova-text)]">Denova</span>}</div>
  const toggle = (
    <Tooltip>
      <TooltipTrigger asChild><Button type="button" variant="ghost" size="icon" aria-label={toggleLabel} data-activity-bar-toggle="true" className="size-8 rounded-[var(--nova-radius)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-[var(--nova-field-focus-border)]" onClick={onToggle}><PanelLeft /></Button></TooltipTrigger>
      <TooltipContent side={expanded ? 'bottom' : 'right'} align="center">{toggleLabel}</TooltipContent>
    </Tooltip>
  )
  return expanded ? (
    <div className="nova-activity-brand-row grid h-8 grid-cols-[2rem_minmax(0,1fr)_2rem] items-center gap-2">
      <span className="nova-activity-brand-icon flex size-8 items-center justify-center">{icon}</span>
      <span className="truncate text-xs font-semibold tracking-wide text-[var(--nova-text)]">Denova</span>{toggle}
    </div>
  ) : (
    <div className="nova-activity-brand-row group/activity-toggle relative flex size-8 items-center justify-center">
      <span className="nova-activity-brand-icon pointer-events-none flex size-8 items-center justify-center opacity-100 transition-opacity group-hover/activity-toggle:opacity-0 group-focus-within/activity-toggle:opacity-0 motion-reduce:transition-none">{icon}</span>
      <span className="nova-activity-brand-toggle absolute inset-0 flex items-center justify-center opacity-0 transition-opacity group-hover/activity-toggle:opacity-100 group-focus-within/activity-toggle:opacity-100 motion-reduce:transition-none">{toggle}</span>
    </div>
  )
}

function SortableActivityButton({ id, activityID, dragDisabled, ...props }: Omit<ComponentProps<'button'>, 'id'> & { id: string; activityID: string; dragDisabled: boolean; label: string; children: ReactNode; active: boolean }) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id, disabled: dragDisabled })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={isDragging ? 'relative z-20 opacity-80' : undefined}>
      <ActivityButton data-activity-id={activityID} data-onboarding-anchor={`activity-${activityID}`} {...(dragDisabled ? {} : { ...attributes, ...listeners })} {...props} />
    </div>
  )
}

function ActivityButton({ label, children, className, active = false, ...props }: ComponentProps<'button'> & { label: string; children: ReactNode; active?: boolean }) {
  return (
    <SidebarMenuButton tooltip={label} isActive={active} aria-current={active ? 'page' : undefined} {...props} className={cn('relative h-9 gap-2 text-xs text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] data-[active=true]:bg-[var(--nova-active)] data-[active=true]:text-[var(--nova-text)]', desktopBridge() ? 'group-data-[collapsible=icon]:h-12! group-data-[collapsible=icon]:w-full! group-data-[collapsible=icon]:p-1!' : 'group-data-[collapsible=icon]:h-9! group-data-[collapsible=icon]:w-8!', className)}>
      <span className="relative z-10 flex size-4 shrink-0 items-center justify-center">{children}</span>
      <span className="relative z-10 min-w-0 truncate text-left font-medium">{label}</span>
    </SidebarMenuButton>
  )
}

function SidebarCustomizationDialog({ open, items, hiddenItemIDs, onOpenChange, onReorder, onVisibilityChange }: {
  open: boolean; items: Pick<ActivityItem, 'id' | 'label' | 'icon'>[]; hiddenItemIDs: string[]; onOpenChange: (open: boolean) => void
  onReorder: (activeID: string, overID: string) => void; onVisibilityChange: (id: string, visible: boolean) => void
}) {
  const { t } = useTranslation()
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 6 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))
  const hiddenIDs = new Set(hiddenItemIDs), visibleCount = items.filter((item) => !hiddenIDs.has(item.id)).length
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent showCloseButton={false} className="max-h-[min(90dvh,44rem)] grid-rows-[auto_minmax(0,1fr)] gap-5 overflow-hidden p-0 sm:max-w-[36rem]">
        <DialogHeader className="relative gap-1.5 px-5 pt-5 pr-14">
          <DialogTitle className="text-lg">{t('workbench.sidebar.customizeTitle')}</DialogTitle>
          <DialogDescription>{t('workbench.sidebar.customizeDescription')}</DialogDescription>
          <DialogClose asChild><Button type="button" variant="ghost" size="icon-sm" className="absolute top-3 right-3"><X /><span className="sr-only">{t('common.close')}</span></Button></DialogClose>
        </DialogHeader>
        <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={({ active, over }) => { if (typeof active.id === 'string' && typeof over?.id === 'string' && active.id !== over.id) onReorder(active.id, over.id) }}>
          <SortableContext items={items.map((i) => i.id)} strategy={verticalListSortingStrategy}>
            <div className="min-h-0 overflow-y-auto px-5 pb-5"><div className="overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--nova-surface)]">
              {items.map((item) => { const visible = !hiddenIDs.has(item.id); return <CustomizationRow key={item.id} item={item} visible={visible} disabled={visible && visibleCount === 1} t={t} onVisibilityChange={(v) => onVisibilityChange(item.id, v)} /> })}
            </div></div>
          </SortableContext>
        </DndContext>
      </DialogContent>
    </Dialog>
  )
}

function CustomizationRow({ item, visible, disabled, t, onVisibilityChange }: { item: Pick<ActivityItem, 'id' | 'label' | 'icon'>; visible: boolean; disabled: boolean; t: TFunction; onVisibilityChange: (visible: boolean) => void }) {
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging } = useSortable({ id: item.id })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={cn('flex min-h-12 items-center gap-2 border-b border-[var(--nova-border)] px-3 text-sm last:border-b-0', isDragging && 'relative z-10 bg-[var(--nova-active)] shadow-sm')}>
      <button ref={setActivatorNodeRef} type="button" className="flex size-7 touch-none items-center justify-center rounded-md text-[var(--nova-text-faint)] outline-none hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-2 focus-visible:ring-[var(--nova-field-focus-border)] active:cursor-grabbing" aria-label={t('workbench.sidebar.dragItem', { label: item.label })} {...attributes} {...listeners}><GripVertical className="size-4" /></button>
      <span className="flex size-5 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">{item.icon}</span>
      <span className={cn('min-w-0 flex-1 truncate font-medium', visible ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]')}>{item.label}</span>
      <Switch checked={visible} disabled={disabled} aria-label={t('workbench.sidebar.visibilityLabel', { label: item.label })} onCheckedChange={onVisibilityChange} />
    </div>
  )
}

function WorkbenchNoticePill({ notice, expanded, starSecondaryText = 'action', onOpenUpdate, onDismiss }: { notice: WorkbenchNotice; expanded: boolean; starSecondaryText?: 'action' | 'description'; onOpenUpdate: () => void; onDismiss?: () => void }) {
  const { t } = useTranslation()
  const isStar = notice.kind === 'star'
  return (
    <motion.div initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 4 }} transition={{ duration: 0.16 }} className={`relative z-20 flex items-center overflow-hidden rounded-[var(--nova-radius)] border bg-[var(--nova-surface)]/95 text-[11px] text-[var(--nova-text)] shadow-[var(--nova-shadow)] backdrop-blur ${isStar ? 'border-[var(--nova-warning)]' : 'border-[var(--nova-accent)]'} ${expanded ? 'w-full' : 'w-44 -translate-x-1'}`}>
      {notice.kind === 'update' ? (
        <button type="button" className="min-w-0 flex-1 truncate px-2 py-1.5 text-left" onClick={onOpenUpdate}>{t(notice.ready ? 'workbench.updateNotice.ready' : 'workbench.updateNotice.available', { version: notice.latestVersion })}</button>
      ) : (
        <a href={DENOVA_GITHUB_URL} target="_blank" rel="noopener noreferrer" className="flex min-w-0 flex-1 items-center gap-2 px-2 py-1.5 text-left hover:bg-[var(--nova-hover)]" aria-label={t('workbench.starNotice.action')} onClick={onDismiss}>
          <Star className="h-3.5 w-3.5 shrink-0 fill-[var(--nova-warning)]/20 text-[var(--nova-warning)]" />
          {expanded ? <span className="min-w-0"><span className="block truncate font-medium">{t('workbench.starNotice.title')}</span><span className="mt-0.5 line-clamp-2 block text-[10px] leading-4 text-[var(--nova-text-muted)]">{t(starSecondaryText === 'description' ? 'workbench.starNotice.description' : 'workbench.starNotice.action')}</span></span> : <span className="min-w-0 truncate font-medium">{t('workbench.starNotice.action')}</span>}
        </a>
      )}
      <button type="button" className="mr-1 flex h-5 w-5 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" aria-label={t(isStar ? 'workbench.starNotice.dismiss' : 'workbench.updateNotice.dismiss')} onClick={onDismiss}><X className="h-3.5 w-3.5" /></button>
    </motion.div>
  )
}

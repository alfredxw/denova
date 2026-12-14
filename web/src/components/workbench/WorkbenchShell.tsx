import { useEffect, useMemo, useState, type CSSProperties, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { arrayMove } from '@dnd-kit/sortable'
import { motion } from 'motion/react'
import { BarChart3, BookOpen, Bot, Clock3, Database, Gamepad2, History, Package, PanelLeft, PenLine, Route, Search, Settings, SlidersHorizontal, Sparkles, Star, Terminal, X } from 'lucide-react'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import { WorkspaceLayout } from '@/components/layout/workspace-layout'
import { WorkspaceMobileLayout } from '@/components/layout/workspace-mobile-layout'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { MobileWorkspaceHeaderOutlet, MobileWorkspaceHeaderProvider } from '@/components/layout/mobile-workspace-header'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { Button } from '@/components/ui/button'
import { SidebarProvider } from '@/components/ui/sidebar'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { commandPaletteShortcutLabel } from '@/features/command-palette/WorkbenchCommandPalette'
import { MessageCenterButton } from '@/features/messages/MessageCenter'
import { requestUpdateNotes } from '@/features/settings/update-events'
import type { AutomationMessageNavigation } from '@/features/messages/types'
import { requestAutomationNavigation } from '@/features/automations/automation-navigation'
import { setActivityMessageUnreadCount, useActivitySummary } from '@/features/activity/use-activity-summary'
import { usePluginPages } from '@/features/platform/use-plugin-pages'
import { localized } from '@/features/platform/api'
import type { WorkbenchNotice } from '@/features/notices/use-workbench-notice'
import type { InteractiveSubmode } from '@/features/interactive/types'
import { useIsMobile } from '@/hooks/useIsMobile'
import { desktopBridge } from '@/lib/desktop'
import { DENOVA_GITHUB_URL } from '@/lib/product-links'
import { cn } from '@/lib/utils'
import type { BookRecord, WorkspaceSummary } from '@/lib/api'
import { useWorkspaceStore, type WorkspaceMode } from '@/stores/workspace-store'
import { BookSwitcher } from './BookSwitcher'
import { MobileWritingWorkspace } from './MobileWritingWorkspace'
import { WorkbenchAppSidebar } from './WorkbenchAppSidebar'
import { useActivityBarWidth } from './use-activity-bar-width'
import {
  isActivityItemID,
  mergeVisibleActivityOrder,
  readStoredActivityOrder,
  readStoredHiddenActivityIDs,
  sortActivityItems,
  storeActivityOrder,
  storeHiddenActivityIDs,
  type ActivityItem,
  type ActivityItemID,
} from './workbench-activity-order'

export type WorkbenchPresentedLayout = 'writing' | 'interactive' | 'full'

interface WorkbenchShellProps {
  mode: WorkspaceMode
  presentedLayout: WorkbenchPresentedLayout
  currentBookName: string
  workspace: string
  books: BookRecord[]
  summary: WorkspaceSummary | null
  projectVisible: boolean
  activityBarExpanded: boolean
  settingsOpen: boolean
  developerMode?: boolean
  sidebar: ReactNode
  main: ReactNode
  rightPanelContent: ReactNode
  rightPanelRailVisible?: boolean
  centerFocus?: boolean
  notice?: WorkbenchNotice | null
  onSetMode: (mode: WorkspaceMode) => void
  onToggleActivityBarExpanded: () => void
  onSetInteractiveSubmode: (mode: InteractiveSubmode) => void
  onToggleSettings: () => void
  onCloseSettings: () => void
  onQuickSwitchBook: (path: string) => Promise<boolean>
  onDismissNotice?: () => void
}

const ACTIVITY_BAR_COLLAPSED_WIDTH = 48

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
  const activityBarSizing = useActivityBarWidth({ enabled: !isMobile, expanded: storedExpanded, onToggle: onToggleActivityBarExpanded })
  const expanded = activityBarSizing.expanded
  const compactDesktopNav = !expanded && Boolean(desktopBridge())
  const activitySummary = useActivitySummary().data
  const messageUnread = activitySummary?.message_unread_count ?? 0
  const automationInboxUnread = activitySummary?.automation_inbox_unread_count ?? 0
  const automationRunning = activitySummary?.automation_running_count ?? 0
  const [mainContentHost] = useState(() => {
    const host = createStablePortalHost('h-full min-h-0 w-full min-w-0 overflow-hidden')
    if (host) host.dataset.novaWorkbenchMainHost = 'true'
    return host
  })

  const writingContentVisible = presentedLayout === 'writing'
  const isRouteActive = (target: WorkspaceMode) => mode === target && !settingsOpen
  const openRoute = (nextMode: WorkspaceMode) => { if (settingsOpen) onCloseSettings(); onSetMode(nextMode) }
  const openAutomationNotification = (target: AutomationMessageNavigation) => {
    if (settingsOpen) onCloseSettings()
    requestAutomationNavigation(target)
    onSetMode('automations')
  }

  const allActivityItems = useMemo<ActivityItem[]>(() => {
    const items: ActivityItem[] = [
      ...(pluginPages.data ?? []).map((page) => {
        const id = `plugin:${page.pluginId}/${page.id}` as const
        return { id, label: localized(page.title, i18n.language), onClick: () => openRoute(id), active: isRouteActive(id), icon: <BookOpen className="h-4 w-4" /> }
      }),
      { id: 'writing', label: t('workbench.activity.writing'), onClick: () => openRoute('ide'), active: isRouteActive('ide'), icon: <PenLine className="h-4 w-4" /> },
      { id: 'story', label: t('workbench.activity.game'), onClick: () => { if (settingsOpen) onCloseSettings(); onSetInteractiveSubmode('story'); onSetMode('interactive') }, active: isRouteActive('interactive'), icon: <Gamepad2 className="h-4 w-4" /> },
      { id: 'lore', label: t('workbench.activity.lore'), onClick: () => openRoute('lore'), active: isRouteActive('lore'), icon: <Database className="h-4 w-4" /> },
      { id: 'teller', label: t('workbench.activity.teller'), onClick: () => openRoute('presets'), active: isRouteActive('presets'), icon: <SlidersHorizontal className="h-4 w-4" /> },
      ...(statisticsEnabled ? [{ id: 'statistics' as const, label: t('workbench.activity.statistics'), onClick: () => openRoute('statistics'), active: isRouteActive('statistics'), icon: <BarChart3 className="size-4" /> }] : []),
      { id: 'market', label: t('workbench.activity.market'), onClick: () => openRoute('market'), active: isRouteActive('market'), icon: <Package className="size-4" /> },
      { id: 'agentchat', label: t('workbench.activity.agentchat'), onClick: () => openRoute('agentchat'), active: isRouteActive('agentchat'), icon: <Terminal className="h-4 w-4" /> },
      { id: 'books', label: t('workbench.activity.books'), onClick: () => openRoute('books'), active: isRouteActive('books'), icon: <BookOpen className="h-4 w-4" /> },
      ...(developerMode ? [{ id: 'trajectory' as const, label: t('workbench.activity.trajectory'), onClick: () => openRoute('trajectory'), active: isRouteActive('trajectory'), icon: <Route className="h-4 w-4" /> }] : []),
      { id: 'versions', label: t('workbench.activity.versions'), onClick: () => openRoute('versions'), active: isRouteActive('versions'), icon: <History className="h-4 w-4" /> },
      { id: 'skills', label: t('workbench.activity.skills'), onClick: () => openRoute('skills'), active: isRouteActive('skills'), icon: <Sparkles className="h-4 w-4" /> },
      { id: 'agents', label: t('workbench.activity.agents'), onClick: () => openRoute('agents'), active: isRouteActive('agents'), icon: <Bot className="h-4 w-4" /> },
      {
        id: 'automations',
        label: t('workbench.activity.automations'),
        onClick: () => openRoute('automations'),
        active: isRouteActive('automations'),
        icon: <ActivityIconBadge count={automationInboxUnread} running={automationRunning > 0}><Clock3 className="size-3" /></ActivityIconBadge>,
      },
    ]
    return sortActivityItems(items, activityOrder)
  }, [activityOrder, automationInboxUnread, automationRunning, developerMode, i18n.language, mode, pluginPages.data, settingsOpen, statisticsEnabled, t])

  const effectiveHiddenIDs = useMemo(() => {
    const hasVisible = allActivityItems.some((item) => !hiddenActivityIDs.includes(item.id))
    return hasVisible || allActivityItems.length === 0 ? hiddenActivityIDs : hiddenActivityIDs.filter((id) => id !== allActivityItems[0].id)
  }, [allActivityItems, hiddenActivityIDs])

  const activityItems = useMemo(() => {
    const hidden = new Set(effectiveHiddenIDs)
    return allActivityItems.filter((item) => !hidden.has(item.id))
  }, [allActivityItems, effectiveHiddenIDs])

  useEffect(() => {
    if (effectiveHiddenIDs.length === hiddenActivityIDs.length) return
    setHiddenActivityIDs(effectiveHiddenIDs)
    storeHiddenActivityIDs(effectiveHiddenIDs)
  }, [effectiveHiddenIDs, hiddenActivityIDs])

  const reorderFrom = (list: ActivityItem[]) => (activeId: string, overId: string) => {
    if (!isActivityItemID(activeId) || !isActivityItemID(overId)) return
    const ids = list.map((item) => item.id)
    const oldIndex = ids.indexOf(activeId)
    const newIndex = ids.indexOf(overId)
    if (oldIndex === -1 || newIndex === -1) return
    const nextOrder = mergeVisibleActivityOrder(arrayMove(ids, oldIndex, newIndex), activityOrder)
    setActivityOrder(nextOrder)
    storeActivityOrder(nextOrder)
  }

  const handleVisibilityChange = (id: string, visible: boolean) => {
    if (!isActivityItemID(id)) return
    if (!visible && activityItems.length <= 1) return
    const nextHidden = visible ? effectiveHiddenIDs.filter((item) => item !== id) : [...new Set([...effectiveHiddenIDs, id])]
    setHiddenActivityIDs(nextHidden)
    storeHiddenActivityIDs(nextHidden)
    if (!visible && allActivityItems.find((item) => item.id === id)?.active) {
      allActivityItems.find((item) => !nextHidden.includes(item.id))?.onClick()
    }
  }

  const openUpdateNotice = () => {
    if (notice?.kind === 'update') requestUpdateNotes({ fromVersion: notice.currentVersion, toVersion: notice.latestVersion })
  }
  const mainContentPortal = mainContentHost ? createPortal(main, mainContentHost, 'workbench-main-content') : null
  const mainContentSlot = (
    <StablePortalSlot host={mainContentHost} fallback={main} wrapFallback={false} data-nova-workbench-main-slot="true" className="h-full min-h-0 w-full min-w-0 overflow-hidden" />
  )

  if (isMobile) {
    return (
      <MobileWorkspaceHeaderProvider route={presentedLayout}>
        <WorkspaceMobileLayout
          topBar={<MobileWorkspaceHeaderOutlet title={settingsOpen ? t('workbench.activity.settings') : allActivityItems.find((item) => item.active)?.label || currentBookName} />}
          navigationTools={(
            <div className="nova-mobile-navigation-tools flex min-w-0 flex-col gap-3">
              <div className="nova-mobile-book-context">
                <span className="nova-mobile-section-label">{t('workbench.mobile.currentBook')}</span>
                <BookSwitcher
                  books={books} currentBookName={currentBookName} currentStructure={summary?.structure} currentChapterCount={summary?.chapter_count} currentWordCount={summary?.total_words}
                  workspace={workspace} compact
                  onSwitchBook={async (path) => { const switched = await onQuickSwitchBook(path); if (switched) closeMobilePanes(); return switched }}
                  onManageBooks={() => { closeMobilePanes(); openRoute('books') }}
                />
              </div>
              <div className="nova-mobile-quick-actions grid grid-cols-2 gap-2">
                <Button variant="secondary" className="w-full" onClick={() => { closeMobilePanes(); setCommandOpen(true) }} aria-label={t('command.openButton')}>
                  <Search />{t('command.openButton')}
                </Button>
                <MessageCenterButton showLabel className="!min-h-11 !w-full justify-center" unreadCount={messageUnread} onUnreadCountChange={setActivityMessageUnreadCount} onOpenAutomation={openAutomationNotification} />
              </div>
              {notice && <WorkbenchNoticePill expanded notice={notice} starSecondaryText="description" onOpenUpdate={() => { closeMobilePanes(); openUpdateNotice() }} onDismiss={onDismissNotice} />}
            </div>
          )}
          main={writingContentVisible ? <MobileWritingWorkspace editor={mainContentSlot} agent={rightPanelContent} /> : mainContentSlot}
          activityItems={allActivityItems}
          projectDrawer={sidebar ? { id: 'project', title: t('workbench.mobile.project'), icon: <PanelLeft className="h-4 w-4" />, side: 'right', content: sidebar } : undefined}
          settingsItem={{ id: 'settings', label: t('workbench.activity.settings'), icon: <Settings className="h-4 w-4" />, active: settingsOpen, onClick: onToggleSettings }}
          closeLabel={t('common.close')}
          navigationLabel={t('workbench.mobile.navigation')}
        />
        {mainContentPortal}
      </MobileWorkspaceHeaderProvider>
    )
  }

  const commandShortcut = commandPaletteShortcutLabel()
  const commandTriggerLabel = t('command.triggerTooltip', { shortcut: commandShortcut })
  const commandButton = (
    <button
      type="button"
      data-testid="workbench-command-trigger"
      aria-label={commandTriggerLabel}
      onClick={() => setCommandOpen(true)}
      className={cn(
        'nova-workbench-context-trigger flex min-w-0 select-none items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] outline-none transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:ring-2 focus-visible:ring-[var(--nova-field-focus-border)]',
        expanded ? 'h-8 w-full justify-between gap-2 px-2.5 text-[11px]' : compactDesktopNav ? 'h-9 w-full justify-center px-1' : 'h-9 w-8 justify-center p-0',
      )}
    >
      <span className="flex min-w-0 items-center gap-1.5">
        <Search aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />
        {expanded && <span className="truncate font-medium">{t('command.openButton')}</span>}
      </span>
      {expanded && <kbd className="shrink-0 font-mono text-[10px] text-[var(--nova-text-faint)]">{commandShortcut}</kbd>}
    </button>
  )

  return (
    <MobileWorkspaceHeaderProvider route={presentedLayout}>
      <SidebarProvider
        open={expanded}
        style={{ '--sidebar-width': `${activityBarSizing.width}px`, '--sidebar-width-icon': `var(--nova-desktop-navigation-width, ${ACTIVITY_BAR_COLLAPSED_WIDTH}px)` } as CSSProperties}
      >
        <WorkspaceLayout
          appSidebar={(
            <WorkbenchAppSidebar
              expanded={expanded}
              activityItems={activityItems}
              customizationItems={allActivityItems}
              hiddenActivityIDs={effectiveHiddenIDs}
              dragDisabled={settingsOpen}
              contextSwitcher={
                <BookSwitcher
                  books={books} currentBookName={currentBookName} currentStructure={summary?.structure} currentChapterCount={summary?.chapter_count} currentWordCount={summary?.total_words}
                  workspace={workspace} iconOnly={!expanded && !compactDesktopNav}
                  onSwitchBook={onQuickSwitchBook} onManageBooks={() => openRoute('books')}
                />
              }
              commandTrigger={expanded ? commandButton : <Tooltip><TooltipTrigger asChild>{commandButton}</TooltipTrigger><TooltipContent side="right" align="center">{commandTriggerLabel}</TooltipContent></Tooltip>}
              notice={notice ? <WorkbenchNoticePill expanded={expanded} notice={notice} onOpenUpdate={openUpdateNotice} onDismiss={onDismissNotice} /> : undefined}
              messageCenter={
                <MessageCenterButton
                  className={cn('nova-activity-message-button', compactDesktopNav ? 'h-12! w-full! min-w-0!' : !expanded && 'h-9! w-8! min-w-8!')}
                  showLabel={expanded || compactDesktopNav}
                  unreadCount={messageUnread}
                  onUnreadCountChange={setActivityMessageUnreadCount}
                  onOpenAutomation={openAutomationNotification}
                />
              }
              settingsActive={settingsOpen}
              maxWidth={activityBarSizing.maxWidth}
              currentWidth={activityBarSizing.width}
              onOpenSettings={onToggleSettings}
              onToggle={onToggleActivityBarExpanded}
              onReorder={reorderFrom(activityItems)}
              onCustomizationReorder={reorderFrom(allActivityItems)}
              onActivityVisibilityChange={handleVisibilityChange}
              onResizePointerDown={activityBarSizing.onResizePointerDown}
              onResizeKeyDown={activityBarSizing.onResizeKeyDown}
            />
          )}
          routeLayoutKey={presentedLayout}
          sidebar={sidebar}
          sidebarVisible={writingContentVisible && projectVisible}
          main={mainContentSlot}
          rightPanel={rightPanelContent}
          rightPanelVisible={writingContentVisible && Boolean(rightPanelContent)}
          rightPanelRailVisible={rightPanelRailVisible && writingContentVisible && Boolean(rightPanelContent)}
          centerFocus={centerFocus && writingContentVisible}
        />
      </SidebarProvider>
      {mainContentPortal}
    </MobileWorkspaceHeaderProvider>
  )
}

function WorkbenchNoticePill({ notice, expanded, starSecondaryText = 'action', onOpenUpdate, onDismiss }: {
  notice: WorkbenchNotice; expanded: boolean; starSecondaryText?: 'action' | 'description'; onOpenUpdate: () => void; onDismiss?: () => void
}) {
  const { t } = useTranslation()
  const isStar = notice.kind === 'star'
  return (
    <motion.div
      initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 4 }} transition={{ duration: 0.16 }}
      className={`relative z-20 flex items-center overflow-hidden rounded-[var(--nova-radius)] border bg-[var(--nova-surface)]/95 text-[11px] text-[var(--nova-text)] shadow-[var(--nova-shadow)] backdrop-blur ${isStar ? 'border-[var(--nova-warning)]' : 'border-[var(--nova-accent)]'} ${expanded ? 'w-full' : 'w-44 -translate-x-1'}`}
    >
      {notice.kind === 'update' ? (
        <button type="button" className="min-w-0 flex-1 truncate px-2 py-1.5 text-left" onClick={onOpenUpdate}>
          {t(notice.ready ? 'workbench.updateNotice.ready' : 'workbench.updateNotice.available', { version: notice.latestVersion })}
        </button>
      ) : (
        <a href={DENOVA_GITHUB_URL} target="_blank" rel="noopener noreferrer" className="flex min-w-0 flex-1 items-center gap-2 px-2 py-1.5 text-left hover:bg-[var(--nova-hover)]" aria-label={t('workbench.starNotice.action')} onClick={onDismiss}>
          <Star className="h-3.5 w-3.5 shrink-0 fill-[var(--nova-warning)]/20 text-[var(--nova-warning)]" />
          {expanded ? (
            <span className="min-w-0">
              <span className="block truncate font-medium">{t('workbench.starNotice.title')}</span>
              <span className="mt-0.5 line-clamp-2 block text-[10px] leading-4 text-[var(--nova-text-muted)]">
                {t(starSecondaryText === 'description' ? 'workbench.starNotice.description' : 'workbench.starNotice.action')}
              </span>
            </span>
          ) : <span className="min-w-0 truncate font-medium">{t('workbench.starNotice.action')}</span>}
        </a>
      )}
      <button type="button" className="mr-1 flex h-5 w-5 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" aria-label={t(isStar ? 'workbench.starNotice.dismiss' : 'workbench.updateNotice.dismiss')} onClick={onDismiss}>
        <X className="h-3.5 w-3.5" />
      </button>
    </motion.div>
  )
}

function ActivityIconBadge({ count, running, children }: { count: number; running?: boolean; children: ReactNode }) {
  return (
    <span className="relative inline-flex size-3 items-center justify-center">
      {children}
      {running && <span className="absolute -bottom-1 -left-1 h-2 w-2 rounded-full bg-[var(--nova-success)] ring-2 ring-[var(--nova-surface)]" />}
      {count > 0 && <span className="absolute -right-1.5 -top-1.5 min-w-3 rounded-full bg-[var(--nova-danger-border)] px-0.5 text-center text-[8px] leading-3 text-white">{count > 9 ? '9+' : count}</span>}
    </span>
  )
}

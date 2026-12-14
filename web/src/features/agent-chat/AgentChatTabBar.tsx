import { useCallback, useRef, useState, type ReactNode } from 'react'
import { useDroppable, type ClientRect, type Data, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, horizontalListSortingStrategy } from '@dnd-kit/sortable'
import { useTranslation } from 'react-i18next'
import { Bot, Database, FileDiff, FolderTree, History, Maximize2, MessageCircle, MessageCirclePlus, Minimize2, PanelRightClose, PanelRightOpen, Pencil, PenLine, Pin, PinOff, SplitSquareHorizontal, TerminalSquare } from 'lucide-react'
import { EmptyState } from '@/components/common/EmptyState'
import type { AdaptiveSurfaceControls } from '@/components/layout/adaptive-surface'
import { MobilePaneTrigger } from '@/components/layout/mobile-pane-trigger'
import { Button } from '@/components/ui/button'
import { ContextMenuItem, ContextMenuSeparator } from '@/components/ui/context-menu'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { resolveWorkbenchTabDropEdge, WorkbenchDocumentTab, WorkbenchTabAddButton, WorkbenchTabDragContext, WorkbenchTabStrip, type WorkbenchTabDropTargetData } from '@/components/workbench/WorkbenchTabStrip'
import { cn } from '@/lib/utils'
import type { AgentChatProject } from './api'
import { RenameDialog } from './AgentChatDialogs'
import { otherTabIds, tabIdsAfter, tabKey, tabsInGroup, type AgentChatProjectTabState, type AgentChatWorkbenchState } from './tab-state'
import { agentChatPageIdsForProjectType, type AgentChatGroupId, type AgentChatPageId, type AgentChatTab, type TerminalCommandProfile, type TerminalProfileId } from './types'

export type AgentChatPaneControls = Pick<AdaptiveSurfaceControls, 'isMobile' | 'openPaneId' | 'openLeft' | 'openRight' | 'closePane'>
export const DESKTOP_SECONDARY_PANE_CONTROLS: AgentChatPaneControls = { isMobile: false, openPaneId: null, openLeft: () => {}, openRight: () => {}, closePane: () => {} }

export interface AgentChatPaneActions {
  onFocus: (g: AgentChatGroupId) => void; onActivate: (g: AgentChatGroupId, tabID: string) => void; onClose: (tabIDs: string[]) => void
  onRename: (tabID: string, title: string) => void; onTogglePin: (tabID: string) => void; onMoveTab: (src: string, g: AgentChatGroupId, before: string | null) => void
  onNewAgentTab: (g: AgentChatGroupId) => void; onNewTerminalTab: (g: AgentChatGroupId, id: TerminalProfileId, name?: string) => void
  onOpenFiles: (g: AgentChatGroupId) => void; onOpenPage: (g: AgentChatGroupId, pageID: AgentChatPageId) => void
  onShowSecondary: () => void; onHideSecondary: () => void; onToggleExpanded?: () => void
}

type TabDropData =
  | (Data & { kind: 'agent-chat-tab'; projectId: string; group: AgentChatGroupId; tabId: string; label: string })
  | (Data & WorkbenchTabDropTargetData & { kind: 'agent-chat-tab-strip'; projectId: string; group: AgentChatGroupId; label: string })

const PAGE_ICONS: Record<AgentChatPageId, ReactNode> = { reader: <PenLine className="size-3.5" />, lore: <Database className="size-3.5" />, versions: <History className="size-3.5" /> }
const TAB_ICONS = { agent: <MessageCircle className="size-3.5" />, subagent: <Bot className="size-3.5" />, terminal: <TerminalSquare className="size-3.5" />, files: <FolderTree className="size-3.5" />, review: <FileDiff className="size-3.5" /> }
const sortableId = (projectId: string, tabId: string) => `agent-chat-tab\u0000${projectId}\u0000${tabId}`
const stripDropId = (projectId: string, group: AgentChatGroupId) => `agent-chat-tab-strip\u0000${projectId}\u0000${group}`
const isTabDropData = (v: Data | undefined): v is TabDropData =>
  Boolean(v && (v.kind === 'agent-chat-tab' || v.kind === 'agent-chat-tab-strip') && typeof v.projectId === 'string' && (v.group === 'primary' || v.group === 'secondary') && (v.kind !== 'agent-chat-tab' || typeof v.tabId === 'string'))

function dropBeforeId(tabs: AgentChatTab[], sourceId: string, group: AgentChatGroupId, overId: string | null, placeAfter = false): string | null {
  const source = tabs.find((t) => t.id === sourceId)
  if (!source) return sourceId
  if (!overId) return null
  const ids = tabsInGroup(tabs, group).map((t) => t.id)
  const targetIdx = ids.indexOf(overId)
  if (targetIdx < 0) return sourceId
  if (source.group === group) { const srcIdx = ids.indexOf(sourceId); if (srcIdx < 0 || srcIdx === targetIdx) return sourceId; ids.splice(targetIdx, 0, ...ids.splice(srcIdx, 1)) }
  else ids.splice(targetIdx + (placeAfter ? 1 : 0), 0, sourceId)
  return ids[ids.indexOf(sourceId) + 1] ?? null
}

/** One drag context spans both Agent Chat panes so a single gesture can reorder or relocate a tab. */
export function AgentChatTabDragContext({ workbench, children, onMoveTab }: { workbench: AgentChatWorkbenchState; children: ReactNode; onMoveTab: (projectId: string, sourceId: string, group: AgentChatGroupId, beforeId: string | null) => void }) {
  const handleDragEnd = useCallback((event: DragEndEvent, dragRect: ClientRect | null) => {
    if (!event.over || event.active.id === event.over.id) return
    const source = event.active.data.current; const target = event.over.data.current
    if (!isTabDropData(source) || source.kind !== 'agent-chat-tab' || !isTabDropData(target) || source.projectId !== target.projectId) return
    const state = workbench.projects[source.projectId]; const sourceTab = state?.tabs.find((t) => t.id === source.tabId)
    if (!state || !sourceTab) return
    const targetTabId = target.kind === 'agent-chat-tab' ? target.tabId : null
    if (targetTabId && !state.tabs.some((t) => t.id === targetTabId && t.group === target.group)) return
    const placeAfter = target.kind === 'agent-chat-tab' && sourceTab.group !== target.group && resolveWorkbenchTabDropEdge(dragRect, event.over.rect) === 'end'
    const beforeId = dropBeforeId(state.tabs, source.tabId, target.group, targetTabId, placeAfter)
    if (beforeId !== source.tabId) onMoveTab(source.projectId, source.tabId, target.group, beforeId)
  }, [onMoveTab, workbench.projects])
  return <WorkbenchTabDragContext onDragEnd={handleDragEnd}>{children}</WorkbenchTabDragContext>
}

/** Renders one workbench pane with its sortable tab strip, secondary split controls, and mounted tab layers. */
export function AgentChatProjectGroup(props: {
  project: AgentChatProject; state: AgentChatProjectTabState; group: AgentChatGroupId; paneVisible: boolean; expanded: boolean
  mobileControls: AgentChatPaneControls; mountedTabKeys: ReadonlySet<string>; terminalCommands: TerminalCommandProfile[]
  tabTitle: (tab: AgentChatTab) => string; renderTab: (tab: AgentChatTab, active: boolean) => ReactNode; actions: AgentChatPaneActions
}) {
  const groupTabs = tabsInGroup(props.state.tabs, props.group)
  // Hidden panes without mounted tabs skip hook and droppable registration.
  if (!props.paneVisible && !groupTabs.some((tab) => props.mountedTabKeys.has(tabKey(props.project.id, tab.id)))) return null
  return <MountedAgentChatProjectGroup {...props} groupTabs={groupTabs} />
}

function MountedAgentChatProjectGroup({ project, state, group, groupTabs, paneVisible, expanded, mobileControls, mountedTabKeys, terminalCommands, tabTitle, renderTab, actions }: {
  project: AgentChatProject; state: AgentChatProjectTabState; group: AgentChatGroupId; groupTabs: AgentChatTab[]; paneVisible: boolean; expanded: boolean
  mobileControls: AgentChatPaneControls; mountedTabKeys: ReadonlySet<string>; terminalCommands: TerminalCommandProfile[]
  tabTitle: (tab: AgentChatTab) => string; renderTab: (tab: AgentChatTab, active: boolean) => ReactNode; actions: AgentChatPaneActions
}) {
  const { t } = useTranslation()
  const [renaming, setRenaming] = useState<{ id: string; value: string } | null>(null)
  const dropIndicatorRef = useRef<HTMLSpanElement | null>(null)
  const dropId = stripDropId(project.id, group)
  const { isOver, setNodeRef } = useDroppable({
    id: dropId,
    data: { kind: 'agent-chat-tab-strip', projectId: project.id, group, label: t(group === 'primary' ? 'agentChat.tabs.primaryWorkspace' : 'agentChat.tabs.secondaryWorkspace'), workbenchTabContainerId: dropId, workbenchTabDropIndicatorRect: () => dropIndicatorRef.current?.getBoundingClientRect() ?? null } satisfies TabDropData,
  })

  const activeID = state.activeTabIds[group]; const pageIds = agentChatPageIdsForProjectType(project.type)
  const opposite: AgentChatGroupId = group === 'primary' ? 'secondary' : 'primary'
  const hasSecondary = tabsInGroup(state.tabs, 'secondary').length > 0
  const secondaryShown = hasSecondary && (mobileControls.isMobile ? mobileControls.openPaneId === 'agent-chat-secondary' : state.secondaryVisible)
  const showEndActions = mobileControls.isMobile ? group === 'primary' : group === (state.secondaryVisible && hasSecondary ? 'secondary' : 'primary')
  const openIn = (fn: () => void, target: AgentChatGroupId) => { fn(); if (target === 'secondary' && mobileControls.isMobile) mobileControls.openRight() }

  const renderNewMenu = (target: AgentChatGroupId) => {
    const pageItem = (id: AgentChatPageId) => pageIds.includes(id) ? <DropdownMenuItem onSelect={() => openIn(() => actions.onOpenPage(target, id), target)}>{PAGE_ICONS[id]}{t(`agentChat.page.${id}`)}</DropdownMenuItem> : null
    return (
      <DropdownMenuContent align="end" className="min-w-48">
        <DropdownMenuItem disabled={project.status !== 'available'} onSelect={() => openIn(() => actions.onNewAgentTab(target), target)}><MessageCirclePlus />{t('agentChat.tabs.newChat')}</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => openIn(() => actions.onNewTerminalTab(target, 'shell'), target)}><TerminalSquare />{t('agentChat.tabs.newTerminal')}</DropdownMenuItem>
        {terminalCommands.map((c) => <DropdownMenuItem key={c.id} onSelect={() => openIn(() => actions.onNewTerminalTab(target, c.id, c.name), target)}><TerminalSquare />{c.name}</DropdownMenuItem>)}
        <DropdownMenuSeparator />{pageItem('reader')}
        <DropdownMenuItem onSelect={() => openIn(() => actions.onOpenFiles(target), target)}><FolderTree />{t('files.title')}</DropdownMenuItem>
        {pageItem('lore')}{pageItem('versions')}
      </DropdownMenuContent>
    )
  }

  const splitBtn = (
    <Button type="button" variant="ghost" size="icon-xs" className="h-7 w-8 shrink-0 rounded-lg"
      aria-label={t(secondaryShown ? 'agentChat.tabs.hideSecondary' : 'agentChat.tabs.showSecondary')} aria-pressed={hasSecondary ? secondaryShown : undefined}
      onClick={hasSecondary ? (secondaryShown ? actions.onHideSecondary : actions.onShowSecondary) : undefined}>
      {secondaryShown ? <PanelRightClose className="size-4" /> : <PanelRightOpen className="size-4" />}
    </Button>
  )
  const expandLabel = t(expanded ? 'agentChat.tabs.restoreSecondary' : 'agentChat.tabs.expandSecondary')
  const endActions = !showEndActions ? undefined : hasSecondary ? (
    <>
      {secondaryShown && actions.onToggleExpanded ? <Button type="button" variant="ghost" size="icon-xs" className="h-7 w-8 shrink-0 rounded-lg" aria-label={expandLabel} title={expandLabel} aria-pressed={expanded} onClick={actions.onToggleExpanded}>{expanded ? <Minimize2 className="size-4" /> : <Maximize2 className="size-4" />}</Button> : null}
      {splitBtn}
    </>
  ) : <DropdownMenu><DropdownMenuTrigger asChild>{splitBtn}</DropdownMenuTrigger>{renderNewMenu('secondary')}</DropdownMenu>

  return (
    <>
      <div data-agent-chat-group={group} className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-bg)]"
        onPointerDownCapture={() => { if (state.focusedGroup !== group) actions.onFocus(group) }} onFocusCapture={() => { if (state.focusedGroup !== group) actions.onFocus(group) }}>
        <div className="flex items-center gap-1 bg-[var(--nova-surface)] pl-1.5 md:pl-0">
          {group === 'primary' && mobileControls.isMobile ? <MobilePaneTrigger side="left" className="size-7 shrink-0 max-lg:hidden" label={t('agentChat.sidebar.projects')} onClick={mobileControls.openLeft} /> : null}
          <div ref={setNodeRef} className="h-full min-w-0 flex-1" data-agent-chat-tab-group={group}>
            <SortableContext id={dropId} items={groupTabs.map((tab) => sortableId(project.id, tab.id))} strategy={horizontalListSortingStrategy}>
              <WorkbenchTabStrip value={activeID ?? ''} onValueChange={(tabID) => actions.onActivate(group, tabID)} endActions={endActions} endActionsVariant="inline" className={cn('pr-1', isOver && 'bg-[var(--nova-hover)]')}
                flowAction={<DropdownMenu><DropdownMenuTrigger asChild><WorkbenchTabAddButton aria-label={t('agentChat.tabs.new')} /></DropdownMenuTrigger>{renderNewMenu(group)}</DropdownMenu>}>
                {groupTabs.map((tab) => {
                  const label = tabTitle(tab)
                  return (
                    <WorkbenchDocumentTab key={tab.id} sortableId={sortableId(project.id, tab.id)} value={tab.id} label={label}
                      icon={tab.kind === 'page' ? PAGE_ICONS[tab.pageId] : TAB_ICONS[tab.kind]} pinned={tab.pinned} closeLabel={t('agentChat.tabs.close', { title: label })} containerId={dropId}
                      data={{ kind: 'agent-chat-tab', projectId: project.id, group, tabId: tab.id, label } satisfies TabDropData}
                      onClose={() => actions.onClose([tab.id])} onDoubleClick={tab.kind === 'subagent' ? undefined : () => setRenaming({ id: tab.id, value: label })}
                      menuContent={(
                        <>
                          {tab.kind !== 'subagent' ? <><ContextMenuItem onSelect={() => setRenaming({ id: tab.id, value: label })}><Pencil />{t('agentChat.tabs.rename')}</ContextMenuItem><ContextMenuItem onSelect={() => actions.onTogglePin(tab.id)}>{tab.pinned ? <PinOff /> : <Pin />}{t(tab.pinned ? 'agentChat.tabs.unpin' : 'agentChat.tabs.pin')}</ContextMenuItem></> : null}
                          <ContextMenuItem onSelect={() => actions.onMoveTab(tab.id, opposite, null)}><SplitSquareHorizontal />{t(group === 'primary' ? 'agentChat.tabs.moveRight' : 'agentChat.tabs.moveLeft')}</ContextMenuItem>
                          <ContextMenuSeparator />
                          <ContextMenuItem onSelect={() => actions.onClose([tab.id])}>{t('agentChat.tabs.closeTab')}</ContextMenuItem>
                          <ContextMenuItem onSelect={() => actions.onClose(otherTabIds(state.tabs, tab.id))}>{t('agentChat.tabs.closeOthers')}</ContextMenuItem>
                          <ContextMenuItem onSelect={() => actions.onClose(tabIdsAfter(state.tabs, tab.id))}>{t('agentChat.tabs.closeToRight')}</ContextMenuItem>
                        </>
                      )}
                    />
                  )
                })}
                {isOver ? <span ref={dropIndicatorRef} data-slot="workbench-tab-strip-drop-indicator" aria-hidden="true" className="h-full w-0.5 shrink-0 opacity-0" /> : null}
              </WorkbenchTabStrip>
            </SortableContext>
          </div>
        </div>
        <div className="relative min-h-0 flex-1">
          {!groupTabs.length ? <EmptyState variant="page" icon={MessageCirclePlus} title={t('agentChat.empty.title')} description={t('agentChat.empty.description')} action={{ label: t('agentChat.tabs.newChat'), onClick: () => actions.onNewAgentTab(group) }} />
            : groupTabs.map((tab) => {
              const active = paneVisible && tab.id === activeID
              if (!active && !mountedTabKeys.has(tabKey(project.id, tab.id))) return null
              return <section key={tab.id} hidden={!active} aria-hidden={!active} className="absolute inset-0 flex min-h-0 flex-col">{renderTab(tab, active)}</section>
            })}
        </div>
      </div>
      <RenameDialog open={renaming !== null} initialValue={renaming?.value ?? ''} title={t('agentChat.tabs.renameTitle')} description={t('agentChat.tabs.renameDescription')} confirmLabel={t('common.confirm')}
        onOpenChange={(open) => { if (!open) setRenaming(null) }} onRename={(v) => { if (renaming) actions.onRename(renaming.id, v) }} />
    </>
  )
}

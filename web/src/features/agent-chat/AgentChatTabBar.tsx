import { useCallback, useRef, useState, type ReactNode } from 'react'
import { useDroppable, type ClientRect, type Data, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, horizontalListSortingStrategy } from '@dnd-kit/sortable'
import { useTranslation } from 'react-i18next'
import { Bot, FileDiff, FolderTree, MessageCircle, Pencil, Pin, PinOff, SplitSquareHorizontal, TerminalSquare } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ContextMenuItem, ContextMenuSeparator } from '@/components/ui/context-menu'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import {
  resolveWorkbenchTabDropEdge,
  WorkbenchDocumentTab,
  WorkbenchTabAddButton,
  WorkbenchTabDragContext,
  WorkbenchTabStrip,
  type WorkbenchTabDropTargetData,
} from '@/components/workbench/WorkbenchTabStrip'
import { cn } from '@/lib/utils'
import { AGENT_CHAT_PAGE_ICONS, AgentChatNewTabMenuItems } from './AgentChatNewTabMenuItems'
import { tabGroup, tabsInGroup, type AgentChatWorkbenchState } from './tab-state'
import type { AgentChatGroupId, AgentChatPageId, AgentChatTab, TerminalCommandProfile, TerminalProfileId } from './types'

interface AgentChatTabDragData extends Data {
  kind: 'agent-chat-tab'
  projectId: string
  group: AgentChatGroupId
  tabId: string
  label: string
}

interface AgentChatTabStripDropData extends Data, WorkbenchTabDropTargetData {
  kind: 'agent-chat-tab-strip'
  projectId: string
  group: AgentChatGroupId
  label: string
}

type AgentChatTabDropData = AgentChatTabDragData | AgentChatTabStripDropData

const agentChatTabSortableId = (projectId: string, tabId: string) => `agent-chat-tab\u0000${projectId}\u0000${tabId}`
const agentChatTabStripDropId = (projectId: string, group: AgentChatGroupId) => `agent-chat-tab-strip\u0000${projectId}\u0000${group}`

function isAgentChatTabDropData(value: Data | undefined): value is AgentChatTabDropData {
  if (!value || (value.kind !== 'agent-chat-tab' && value.kind !== 'agent-chat-tab-strip')) return false
  return typeof value.projectId === 'string' && (value.group === 'primary' || value.group === 'secondary')
    && (value.kind !== 'agent-chat-tab' || typeof value.tabId === 'string')
}

function agentChatDropBeforeId(tabs: AgentChatTab[], sourceId: string, group: AgentChatGroupId, overId: string | null, placeAfter = false): string | null {
  const source = tabs.find((tab) => tab.id === sourceId)
  if (!source) return sourceId
  if (!overId) return null
  const targetTabs = tabsInGroup(tabs, group)
  const targetIndex = targetTabs.findIndex((tab) => tab.id === overId)
  if (targetIndex < 0) return sourceId
  const ids = targetTabs.map((tab) => tab.id)
  if (tabGroup(source) === group) {
    const sourceIndex = ids.indexOf(sourceId)
    if (sourceIndex < 0 || sourceIndex === targetIndex) return sourceId
    const [movedId] = ids.splice(sourceIndex, 1)
    ids.splice(targetIndex, 0, movedId)
  } else {
    ids.splice(targetIndex + (placeAfter ? 1 : 0), 0, sourceId)
  }
  return ids[ids.indexOf(sourceId) + 1] ?? null
}

/** One drag context spans both Agent Chat panes so a single gesture can reorder or relocate a tab. */
export function AgentChatTabDragContext({ workbench, children, onMoveTab }: {
  workbench: AgentChatWorkbenchState
  children: ReactNode
  onMoveTab: (projectId: string, sourceId: string, group: AgentChatGroupId, beforeId: string | null) => void
}) {
  const handleDragEnd = useCallback((event: DragEndEvent, dragRect: ClientRect | null) => {
    if (!event.over || event.active.id === event.over.id) return
    const source = event.active.data.current
    const target = event.over.data.current
    if (!isAgentChatTabDropData(source) || source.kind !== 'agent-chat-tab') return
    if (!isAgentChatTabDropData(target) || source.projectId !== target.projectId) return
    const state = workbench.projects[source.projectId]
    const sourceTab = state?.tabs.find((tab) => tab.id === source.tabId)
    if (!state || !sourceTab) return
    const targetTabId = target.kind === 'agent-chat-tab' ? target.tabId : null
    if (targetTabId && !state.tabs.some((tab) => tab.id === targetTabId && tabGroup(tab) === target.group)) return
    const placeAfter = target.kind === 'agent-chat-tab' && tabGroup(sourceTab) !== target.group && resolveWorkbenchTabDropEdge(dragRect, event.over.rect) === 'end'
    const beforeId = agentChatDropBeforeId(state.tabs, source.tabId, target.group, targetTabId, placeAfter)
    if (beforeId !== source.tabId) onMoveTab(source.projectId, source.tabId, target.group, beforeId)
  }, [onMoveTab, workbench.projects])

  return <WorkbenchTabDragContext onDragEnd={handleDragEnd}>{children}</WorkbenchTabDragContext>
}

interface AgentChatTabBarProps {
  projectId: string
  group: AgentChatGroupId
  tabs: AgentChatTab[]
  activeTabId: string | null
  tabTitle: (tab: AgentChatTab) => string
  newChatDisabled?: boolean
  terminalCommands: TerminalCommandProfile[]
  pageIds: readonly AgentChatPageId[]
  endActions?: ReactNode
  onActivate: (tabId: string) => void
  onClose: (tabId: string) => void
  onCloseOthers: (tabId: string) => void
  onCloseToRight: (tabId: string) => void
  onRename: (tabId: string, title: string) => void
  onTogglePin: (tabId: string) => void
  onMoveTab: (sourceId: string, group: AgentChatGroupId, beforeId: string | null) => void
  onNewAgentTab: (group: AgentChatGroupId) => void
  onNewTerminalTab: (group: AgentChatGroupId, profileId: TerminalProfileId, profileName?: string) => void
  onOpenFiles: (group: AgentChatGroupId) => void
  onOpenPage: (group: AgentChatGroupId, pageId: AgentChatPageId) => void
}

function tabIcon(tab: AgentChatTab) {
  switch (tab.kind) {
    case 'agent': return <MessageCircle className="size-3.5" />
    case 'subagent': return <Bot className="size-3.5" />
    case 'terminal': return <TerminalSquare className="size-3.5" />
    case 'files': return <FolderTree className="size-3.5" />
    case 'page': return AGENT_CHAT_PAGE_ICONS[tab.pageId]
    case 'review': return <FileDiff className="size-3.5" />
  }
}

export function AgentChatTabBar({
  projectId, group, tabs, activeTabId, tabTitle, newChatDisabled = false, terminalCommands, pageIds, endActions,
  onActivate, onClose, onCloseOthers, onCloseToRight, onRename, onTogglePin, onMoveTab,
  onNewAgentTab, onNewTerminalTab, onOpenFiles, onOpenPage,
}: AgentChatTabBarProps) {
  const { t } = useTranslation()
  const [renaming, setRenaming] = useState<{ id: string; value: string } | null>(null)
  const stripDropIndicatorRef = useRef<HTMLSpanElement | null>(null)
  const stripDropId = agentChatTabStripDropId(projectId, group)
  const { isOver: isStripDropTarget, setNodeRef: setStripDropRef } = useDroppable({
    id: stripDropId,
    data: {
      kind: 'agent-chat-tab-strip',
      projectId,
      group,
      label: t(group === 'primary' ? 'agentChat.tabs.primaryWorkspace' : 'agentChat.tabs.secondaryWorkspace'),
      workbenchTabContainerId: stripDropId,
      workbenchTabDropIndicatorRect: () => stripDropIndicatorRef.current?.getBoundingClientRect() ?? null,
    } satisfies AgentChatTabStripDropData,
  })
  const oppositeGroup: AgentChatGroupId = group === 'primary' ? 'secondary' : 'primary'
  const submitRename = () => { if (!renaming) return; onRename(renaming.id, renaming.value); setRenaming(null) }

  const newTabMenu = (
    <DropdownMenu>
      <DropdownMenuTrigger asChild><WorkbenchTabAddButton aria-label={t('agentChat.tabs.new')} /></DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48">
        <AgentChatNewTabMenuItems
          group={group}
          newChatDisabled={newChatDisabled}
          terminalCommands={terminalCommands}
          pageIds={pageIds}
          onNewAgentTab={onNewAgentTab}
          onNewTerminalTab={onNewTerminalTab}
          onOpenFiles={onOpenFiles}
          onOpenPage={onOpenPage}
        />
      </DropdownMenuContent>
    </DropdownMenu>
  )

  return (
    <>
      <div ref={setStripDropRef} className="h-full" data-agent-chat-tab-group={group}>
        <SortableContext id={stripDropId} items={tabs.map((tab) => agentChatTabSortableId(projectId, tab.id))} strategy={horizontalListSortingStrategy}>
          <WorkbenchTabStrip
            value={activeTabId ?? ''}
            onValueChange={onActivate}
            flowAction={newTabMenu}
            endActions={endActions}
            endActionsVariant="inline"
            className={cn('pr-1', isStripDropTarget && 'bg-[var(--nova-hover)]')}
          >
            {tabs.map((tab) => {
              const label = tabTitle(tab)
              return (
                <WorkbenchDocumentTab
                  key={tab.id}
                  sortableId={agentChatTabSortableId(projectId, tab.id)}
                  value={tab.id}
                  label={label}
                  icon={tabIcon(tab)}
                  pinned={tab.pinned}
                  closeLabel={t('agentChat.tabs.close', { title: label })}
                  data={{ kind: 'agent-chat-tab', projectId, group, tabId: tab.id, label } satisfies AgentChatTabDragData}
                  containerId={stripDropId}
                  onClose={() => onClose(tab.id)}
                  onDoubleClick={tab.kind === 'subagent' ? undefined : () => setRenaming({ id: tab.id, value: label })}
                  menuContent={(
                    <>
                      {tab.kind !== 'subagent' ? (
                        <>
                          <ContextMenuItem onSelect={() => setRenaming({ id: tab.id, value: label })}><Pencil />{t('agentChat.tabs.rename')}</ContextMenuItem>
                          <ContextMenuItem onSelect={() => onTogglePin(tab.id)}>{tab.pinned ? <PinOff /> : <Pin />}{t(tab.pinned ? 'agentChat.tabs.unpin' : 'agentChat.tabs.pin')}</ContextMenuItem>
                        </>
                      ) : null}
                      <ContextMenuItem onSelect={() => onMoveTab(tab.id, oppositeGroup, null)}>
                        <SplitSquareHorizontal />{t(group === 'primary' ? 'agentChat.tabs.moveRight' : 'agentChat.tabs.moveLeft')}
                      </ContextMenuItem>
                      <ContextMenuSeparator />
                      <ContextMenuItem onSelect={() => onClose(tab.id)}>{t('agentChat.tabs.closeTab')}</ContextMenuItem>
                      <ContextMenuItem onSelect={() => onCloseOthers(tab.id)}>{t('agentChat.tabs.closeOthers')}</ContextMenuItem>
                      <ContextMenuItem onSelect={() => onCloseToRight(tab.id)}>{t('agentChat.tabs.closeToRight')}</ContextMenuItem>
                    </>
                  )}
                />
              )
            })}
            {isStripDropTarget ? <span ref={stripDropIndicatorRef} data-slot="workbench-tab-strip-drop-indicator" aria-hidden="true" className="h-full w-0.5 shrink-0 opacity-0" /> : null}
          </WorkbenchTabStrip>
        </SortableContext>
      </div>

      <Dialog open={renaming !== null} onOpenChange={(open) => { if (!open) setRenaming(null) }}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t('agentChat.tabs.renameTitle')}</DialogTitle>
            <DialogDescription>{t('agentChat.tabs.renameDescription')}</DialogDescription>
          </DialogHeader>
          <Input
            autoFocus
            value={renaming?.value ?? ''}
            onChange={(event) => setRenaming((current) => (current ? { ...current, value: event.target.value } : current))}
            onKeyDown={(event) => { if (event.key === 'Enter') submitRename() }}
            aria-label={t('agentChat.tabs.renameTitle')}
          />
          <DialogFooter>
            <Button type="button" variant="ghost" size="sm" onClick={() => setRenaming(null)}>{t('common.cancel')}</Button>
            <Button type="button" size="sm" onClick={submitRename}>{t('common.confirm')}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

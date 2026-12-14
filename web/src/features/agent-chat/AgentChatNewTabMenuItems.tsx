import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Database, FolderTree, History, Maximize2, MessageCirclePlus, Minimize2, PanelRightClose, PanelRightOpen, PenLine, TerminalSquare } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import type { AgentChatGroupId, AgentChatPageId, TerminalCommandProfile, TerminalProfileId } from './types'

export const AGENT_CHAT_PAGE_ICONS: Record<AgentChatPageId, ReactNode> = {
  reader: <PenLine className="size-3.5" />,
  lore: <Database className="size-3.5" />,
  versions: <History className="size-3.5" />,
}

export interface AgentChatNewTabMenuItemsProps {
  group: AgentChatGroupId
  newChatDisabled?: boolean
  terminalCommands: TerminalCommandProfile[]
  pageIds: readonly AgentChatPageId[]
  onNewAgentTab: (group: AgentChatGroupId) => void
  onNewTerminalTab: (group: AgentChatGroupId, profileId: TerminalProfileId, profileName?: string) => void
  onOpenFiles: (group: AgentChatGroupId) => void
  onOpenPage: (group: AgentChatGroupId, pageId: AgentChatPageId) => void
}

/** Shared creation choices keep the ordinary New Tab and secondary-pane launchers consistent. */
export function AgentChatNewTabMenuItems({
  group, newChatDisabled = false, terminalCommands, pageIds, onNewAgentTab, onNewTerminalTab, onOpenFiles, onOpenPage,
}: AgentChatNewTabMenuItemsProps) {
  const { t } = useTranslation()
  const pageItem = (id: AgentChatPageId) => pageIds.includes(id) ? (
    <DropdownMenuItem onSelect={() => onOpenPage(group, id)}>{AGENT_CHAT_PAGE_ICONS[id]}{t(`agentChat.page.${id}`)}</DropdownMenuItem>
  ) : null

  return (
    <>
      <DropdownMenuItem disabled={newChatDisabled} onSelect={() => onNewAgentTab(group)}><MessageCirclePlus />{t('agentChat.tabs.newChat')}</DropdownMenuItem>
      <DropdownMenuItem onSelect={() => onNewTerminalTab(group, 'shell')}><TerminalSquare />{t('agentChat.tabs.newTerminal')}</DropdownMenuItem>
      {terminalCommands.map((command) => (
        <DropdownMenuItem key={command.id} onSelect={() => onNewTerminalTab(group, command.id, command.name)}>
          <TerminalSquare />{command.name}
        </DropdownMenuItem>
      ))}
      <DropdownMenuSeparator />
      {pageItem('reader')}
      <DropdownMenuItem onSelect={() => onOpenFiles(group)}><FolderTree />{t('files.title')}</DropdownMenuItem>
      {pageItem('lore')}
      {pageItem('versions')}
    </>
  )
}

/** Split controls in the rightmost visible tab strip. */
export function AgentChatSecondaryPaneControl({
  visible, hasTabs, expanded = false, onToggleExpanded, onShow, onHide, ...menuProps
}: Omit<AgentChatNewTabMenuItemsProps, 'group'> & {
  visible: boolean
  hasTabs: boolean
  expanded?: boolean
  onToggleExpanded?: () => void
  onShow: () => void
  onHide: () => void
}) {
  const { t } = useTranslation()
  const Icon = visible ? PanelRightClose : PanelRightOpen
  const expandLabel = t(expanded ? 'agentChat.tabs.restoreSecondary' : 'agentChat.tabs.expandSecondary')
  const button = (
    <Button
      type="button"
      variant="ghost"
      size="icon-xs"
      className="h-7 w-8 shrink-0 rounded-lg"
      aria-label={t(visible ? 'agentChat.tabs.hideSecondary' : 'agentChat.tabs.showSecondary')}
      aria-pressed={hasTabs ? visible : undefined}
      onClick={hasTabs ? (visible ? onHide : onShow) : undefined}
    >
      <Icon className="size-4" />
    </Button>
  )

  if (hasTabs) {
    return (
      <>
        {visible && onToggleExpanded && (
          <Button type="button" variant="ghost" size="icon-xs" className="h-7 w-8 shrink-0 rounded-lg" aria-label={expandLabel} title={expandLabel} aria-pressed={expanded} onClick={onToggleExpanded}>
            {expanded ? <Minimize2 className="size-4" /> : <Maximize2 className="size-4" />}
          </Button>
        )}
        {button}
      </>
    )
  }

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>{button}</DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48">
        <AgentChatNewTabMenuItems group="secondary" {...menuProps} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

import { useEffect, useRef, useState, type CSSProperties } from 'react'
import { useSortable } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Bot, ChevronRight, CircleAlert, Clock3, Folder, FolderOpen, Loader2, MoreHorizontal, Pencil, Pin, PinOff, Plus, Trash2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { DeferredContent } from '@/components/common/DeferredContent'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuTrigger } from '@/components/ui/context-menu'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { customAgentsForRuntime } from '@/features/agents/CustomAgentSelect'
import { projectSettingsTarget, settingsQueryOptions } from '@/features/settings/query'
import { PluginActionsMenuItem } from '@/features/platform/PluginWorkspace'
import { queryClient } from '@/lib/query-client'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import type { AgentChatProject, AgentChatSession } from './api'
import { AgentChatProjectDetailsCard } from './AgentChatProjectDetailsCard'
import type { AgentChatActivityStatus, AgentChatSidebarActivity } from './sidebar-activity'

const RECENT_CONVERSATION_PAGE_SIZE = 5

export interface AgentChatSidebarProjectDragData {
  kind: 'project'
  projectID: string
}

export const projectSortableID = (projectID: string) => `agent-chat-project:${projectID}`

interface AgentChatSidebarProjectProps {
  deferContent?: boolean
  project: AgentChatProject
  active: boolean
  expanded: boolean
  manualSorting: boolean
  pinned: boolean
  activities: readonly AgentChatSidebarActivity[]
  onToggle: () => void
  onCreateSession: (customAgentId?: string) => void
  onTogglePinned: () => void
  onRename: () => void
  onRelink: () => void
  onArchive: () => void
  onOpenHistory: () => void
  onOpenSession: (session: AgentChatSession) => void
  onRenameSession: (session: AgentChatSession) => void
  onDeleteSession: (session: AgentChatSession) => void
  onOpenActivity: (activity: AgentChatSidebarActivity) => void
}

const STATUS_TONE: Record<AgentChatActivityStatus, string> = {
  running: 'text-[var(--nova-success)]',
  ready: 'text-[var(--nova-success)]',
  connecting: 'text-[var(--nova-warning)]',
  error: 'text-[var(--nova-danger)]',
  idle: 'text-[var(--nova-text-faint)]',
  exited: 'text-[var(--nova-text-faint)]',
}

/** One sortable Project with stable recent conversations, live status, and terminal entries. */
export function AgentChatSidebarProject(props: AgentChatSidebarProjectProps) {
  const sortable = useSortable({
    id: projectSortableID(props.project.id),
    data: { kind: 'project', projectID: props.project.id } satisfies AgentChatSidebarProjectDragData,
    disabled: !props.manualSorting,
  })
  const style: CSSProperties = { transform: CSS.Transform.toString(sortable.transform), transition: sortable.transition }
  return (
    <div ref={sortable.setNodeRef} style={style} className={`mb-1 ${sortable.isDragging ? 'relative z-20 opacity-80' : ''}`}>
      <DeferredContent
        eager={!props.deferContent}
        placeholder={(
          <button type="button" ref={sortable.setActivatorNodeRef} {...(props.manualSorting ? sortable.attributes : {})} {...(props.manualSorting ? sortable.listeners : {})} onClick={props.onToggle} className="w-full truncate rounded px-2 py-1.5 text-left text-xs">
            {props.project.name || props.project.path}
          </button>
        )}
      >
        <AgentChatSidebarProjectContent {...props} sortable={sortable} />
      </DeferredContent>
    </div>
  )
}

function AgentChatSidebarProjectContent(props: AgentChatSidebarProjectProps & { sortable: ReturnType<typeof useSortable> }) {
  const {
    project, active, expanded, manualSorting, pinned, activities, onToggle, onCreateSession,
    onTogglePinned, onRename, onRelink, onArchive, onOpenHistory, onOpenSession, onRenameSession,
    onDeleteSession, onOpenActivity, sortable,
  } = props
  const { t } = useTranslation()
  const [visibleLimit, setVisibleLimit] = useState(RECENT_CONVERSATION_PAGE_SIZE)
  useEffect(() => { if (!expanded) setVisibleLimit(RECENT_CONVERSATION_PAGE_SIZE) }, [expanded])

  const name = project.name || project.path
  const sessionIDs = new Set(project.sessions.map((s) => s.id))
  const activityBySessionID = new Map<string, AgentChatSidebarActivity>()
  const supplemental: AgentChatSidebarActivity[] = []
  for (const activity of activities) {
    if (activity.kind === 'agent' && activity.sessionId && sessionIDs.has(activity.sessionId)) activityBySessionID.set(activity.sessionId, activity)
    else supplemental.push(activity)
  }
  const recent = project.sessions.slice(0, visibleLimit)
  const recentIDs = new Set(recent.map((s) => s.id))
  const visibleSessions = [...recent, ...project.sessions.filter((s) => !recentIDs.has(s.id) && activityBySessionID.has(s.id))]
  const hasExpandable = Boolean(project.error || visibleSessions.length > 0 || supplemental.length > 0 || project.total > 0)
  const managed = project.type === 'agents'
  const ProjectIcon = project.type === 'general' || managed ? Bot : (expanded ? FolderOpen : Folder)

  const renderProjectMenuItems = (Item: typeof DropdownMenuItem | typeof ContextMenuItem, includeContextIcons: boolean) => (
    <>
      {!managed ? <Item onSelect={onRename}>{includeContextIcons ? <Pencil /> : null}{t('agentChat.project.rename')}</Item> : null}
      {!managed ? <Item onSelect={onRelink}>{t('agentChat.project.relink')}</Item> : null}
      <Item onSelect={onTogglePinned}>{pinned ? <PinOff /> : <Pin />}{t(pinned ? 'agentChat.sidebar.unpinProject' : 'agentChat.sidebar.pinProject')}</Item>
      {!managed ? <Item variant={includeContextIcons ? 'destructive' : 'default'} className={includeContextIcons ? undefined : 'text-[var(--nova-danger)]'} onSelect={onArchive}>{t('agentChat.project.archive')}</Item> : null}
    </>
  )

  return (
    <div>
      <ContextMenu>
        <AgentChatProjectDetailsCard project={project} active={active} manualSorting={manualSorting}>
          <ContextMenuTrigger asChild>
            <div data-current-project={active ? 'true' : undefined} className={cn('group flex items-center gap-0.5 rounded-[var(--nova-radius)] px-0.5 transition-colors', active ? 'bg-[var(--nova-surface-2)]' : 'hover:bg-[var(--nova-hover)]')}>
              <button
                ref={sortable.setActivatorNodeRef}
                data-slot="agent-chat-project-toggle"
                data-project-id={project.id}
                type="button"
                {...(manualSorting ? sortable.attributes : {})}
                {...(manualSorting ? sortable.listeners : {})}
                onClick={onToggle}
                aria-expanded={hasExpandable ? expanded : undefined}
                aria-label={hasExpandable ? t(expanded ? 'agentChat.sidebar.collapseProject' : 'agentChat.sidebar.expandProject', { name }) : name}
                aria-current={active ? 'location' : undefined}
                aria-description={manualSorting ? t('agentChat.sidebar.longPressToReorder') : undefined}
                className={`flex min-w-0 flex-1 items-center gap-1.5 rounded-[var(--nova-radius)] py-1.5 pl-1 text-left outline-none focus-visible:bg-[var(--nova-active)] ${manualSorting ? 'cursor-default' : ''}`}
              >
                <ChevronRight data-slot="agent-chat-project-chevron" aria-hidden="true" className={cn('size-3.5 shrink-0 text-[var(--nova-text-faint)] transition-transform duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)]', expanded && 'rotate-90', !hasExpandable && 'invisible')} />
                <ProjectIcon className={cn('size-3.5 shrink-0', active ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-muted)]')} />
                <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{name}</span>
                {project.status === 'missing' ? <CircleAlert className="size-3 shrink-0 text-[var(--nova-warning)]" aria-label={t('agentChat.project.missing')} /> : null}
                {pinned ? <Pin className="size-3 shrink-0 text-[var(--nova-text-faint)]" aria-hidden="true" /> : null}
              </button>
              {project.total > 0 ? (
                <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100" onClick={onOpenHistory} aria-label={t('agentChat.sidebar.openAllConversationsIn', { name })}>
                  <Clock3 />
                </Button>
              ) : null}
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-0 transition-opacity group-hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100" aria-label={t('agentChat.sidebar.projectActions', { name })}>
                    <MoreHorizontal />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="min-w-36">
                  <PluginActionsMenuItem projectId={project.id} context="general" />
                  {renderProjectMenuItems(DropdownMenuItem, false)}
                </DropdownMenuContent>
              </DropdownMenu>
              <NewProjectConversationButton project={project} onCreate={onCreateSession} />
            </div>
          </ContextMenuTrigger>
        </AgentChatProjectDetailsCard>
        <ContextMenuContent className="min-w-40">{renderProjectMenuItems(ContextMenuItem, true)}</ContextMenuContent>
      </ContextMenu>

      {hasExpandable ? (
        <div
          data-slot="agent-chat-project-content"
          data-state={expanded ? 'open' : 'closed'}
          aria-hidden={!expanded}
          inert={!expanded}
          className={cn('grid transition-[grid-template-rows,opacity] duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)]', expanded ? 'grid-rows-[1fr] opacity-100' : 'grid-rows-[0fr] opacity-0')}
        >
          <div className="min-h-0 overflow-hidden">
            <div className="ml-3 mt-1 border-l border-[var(--nova-border-soft)] pl-1.5">
              {project.error ? <p className="px-2 py-2 text-[11px] text-[var(--nova-danger)]">{project.error}</p> : null}
              {expanded && (visibleSessions.length > 0 || supplemental.length > 0) ? (
                <div className="pb-1 pt-1">
                  {visibleSessions.map((session) => (
                    <ConversationRow
                      key={session.id} session={session} activity={activityBySessionID.get(session.id)}
                      onOpen={() => onOpenSession(session)} onRename={() => onRenameSession(session)} onDelete={() => onDeleteSession(session)}
                      deletable={project.sessions.length > 1}
                    />
                  ))}
                  {supplemental.map((activity) => (
                    <ActivityButton key={activity.id} title={activity.title} focused={activity.focused} status={activity.status} mono={activity.kind !== 'agent'} onOpen={() => onOpenActivity(activity)} />
                  ))}
                </div>
              ) : null}
              {visibleLimit < project.sessions.length ? (
                <div className="px-1.5 py-1">
                  <button type="button" onClick={() => setVisibleLimit((cur) => cur + RECENT_CONVERSATION_PAGE_SIZE)} aria-label={t('agentChat.sidebar.showMoreIn', { name })} className="shrink-0 py-1 text-left text-[10px] font-medium text-[var(--nova-text-faint)] outline-none transition-colors hover:text-[var(--nova-text-muted)] focus-visible:text-[var(--nova-text)] focus-visible:underline focus-visible:underline-offset-2">
                    {t('agentChat.sidebar.showMore')}
                  </button>
                </div>
              ) : null}
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}

function NewProjectConversationButton({ project, onCreate }: { project: AgentChatProject; onCreate: (customAgentId?: string) => void }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [loading, setLoading] = useState(false)
  const pending = useRef(false)
  const options = settingsQueryOptions(projectSettingsTarget(project.id))
  const settings = useQuery({ ...options, enabled: false }, queryClient)
  const kind = project.type === 'book' ? 'ide' : 'general'
  const agents = customAgentsForRuntime(settings.data?.effective.custom_agents, kind)
  const activate = async (next: boolean) => {
    if (!next) { setOpen(false); return }
    if (pending.current) return
    pending.current = true; setLoading(true)
    try {
      const fresh = await queryClient.fetchQuery({ ...options, staleTime: 0 })
      if (customAgentsForRuntime(fresh.effective.custom_agents, kind).length) setOpen(true)
      else onCreate()
    } catch (error) {
      console.error('[agent-chat] loading Project Agent choices failed', { projectId: project.id, error })
      toast.error(t('agentChat.sidebar.createFailed'))
    } finally { pending.current = false; setLoading(false) }
  }
  return (
    <DropdownMenu open={open} onOpenChange={(next) => { void activate(next) }}>
      <DropdownMenuTrigger asChild>
        <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-60 transition-opacity hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100" disabled={project.status !== 'available' || loading} aria-label={t('agentChat.sidebar.newChatIn', { name: project.name || project.path })}>
          {loading ? <Loader2 className="animate-spin" /> : <Plus />}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48">
        <DropdownMenuItem onSelect={() => onCreate('')}>{t(kind === 'ide' ? 'agents.ide.title' : 'agents.general.title')}</DropdownMenuItem>
        {agents.map((agent) => <DropdownMenuItem key={agent.id} onSelect={() => onCreate(agent.id)}><Bot />{agent.name}</DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function ActivityButton({ title, focused, status, mono, ariaLabel, slot, onOpen }: {
  title: string; focused: boolean; status?: AgentChatActivityStatus; mono?: boolean; ariaLabel?: string; slot?: string; onOpen: () => void
}) {
  const { t } = useTranslation()
  return (
    <button
      data-slot={slot}
      type="button"
      onClick={onOpen}
      aria-label={ariaLabel}
      aria-current={focused ? 'page' : undefined}
      className={cn(
        'flex w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-1.5 py-1.5 text-left outline-none transition-colors focus-visible:bg-[var(--nova-active)] focus-visible:text-[var(--nova-text)]',
        focused ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
      )}
    >
      <span className={cn('min-w-0 flex-1 truncate text-[11px]', mono && 'font-mono text-[10px]')}>{title}</span>
      {status ? (
        <span className={`inline-flex shrink-0 items-center gap-1 text-[9px] ${STATUS_TONE[status]}`}>
          <span aria-hidden="true" className={`size-1.5 rounded-full bg-current ${status === 'running' || status === 'connecting' ? 'animate-pulse' : ''}`} />
          <span>{t(`agentChat.sidebar.status.${status}`)}</span>
        </span>
      ) : null}
    </button>
  )
}

function ConversationRow({ session, activity, onOpen, onRename, onDelete, deletable }: {
  session: AgentChatSession; activity?: AgentChatSidebarActivity; onOpen: () => void; onRename: () => void; onDelete: () => void; deletable: boolean
}) {
  const { t } = useTranslation()
  const title = session.title || t('chat.untitledSession')
  const running = activity?.status === 'running'
  return (
    <ContextMenu>
      <ContextMenuTrigger asChild>
        <ActivityButton
          slot="agent-chat-conversation-row"
          title={title}
          focused={activity?.focused ?? false}
          status={activity?.status}
          ariaLabel={activity ? `${title} · ${t(`agentChat.sidebar.status.${activity.status}`)}` : t('agentChat.history.openSession', { title })}
          onOpen={onOpen}
        />
      </ContextMenuTrigger>
      <ContextMenuContent className="min-w-40">
        <ContextMenuItem onSelect={onRename}><Pencil />{t('chat.renameSession')}</ContextMenuItem>
        <ContextMenuItem variant="destructive" disabled={!deletable || running} onSelect={onDelete}>
          <Trash2 />{running ? t('agentChat.sidebar.deleteRunning') : t('chat.deleteSession')}
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  )
}

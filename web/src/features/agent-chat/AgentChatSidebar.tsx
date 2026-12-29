import { startTransition, useEffect, useLayoutEffect, useMemo, useRef, useState, type ComponentRef, type CSSProperties, type ReactElement, type ReactNode } from 'react'
import { DndContext, KeyboardSensor, MouseSensor, TouchSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useQuery } from '@tanstack/react-query'
import { AnimatePresence, motion, useIsPresent, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { ArrowDownUp, Bot, Check, ChevronRight, CircleAlert, Clock3, Folder, FolderOpen, Loader2, MoreHorizontal, PanelLeft, Pencil, Pin, PinOff, Plus, Trash2 } from 'lucide-react'
import { DeferredContent } from '@/components/common/DeferredContent'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuTrigger } from '@/components/ui/context-menu'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { HoverCard, HoverCardContent, HoverCardTrigger } from '@/components/ui/hover-card'
import { customAgentsForRuntime } from '@/features/agents/CustomAgentSelect'
import { novaEase } from '@/features/motion/motion-tokens'
import { PluginActionsMenuItem } from '@/features/platform/PluginWorkspace'
import { projectSettingsTarget, settingsQueryOptions } from '@/features/settings/query'
import { queryClient } from '@/lib/query-client'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { reorderAgentChatProjects, type AgentChatProject, type AgentChatSession } from './api'
import type { AgentChatActivityStatus, AgentChatSidebarActivity } from './tab-state'

const SORT_MODES = ['updated', 'opened', 'manual'] as const
type SortMode = (typeof SORT_MODES)[number]
interface SidebarPrefs { sortMode: SortMode; pinnedProjects: string[]; manualProjectOrder: string[]; projectOpenedAt: Record<string, number> }

const PREFS_KEY = 'nova.agentchat.sidebarPreferences.v1'
const DEFAULT_PREFS: SidebarPrefs = { sortMode: 'updated', pinnedProjects: [], manualProjectOrder: [], projectOpenedAt: {} }
const STATUS_TONE: Record<AgentChatActivityStatus, string> = {
  running: 'text-[var(--nova-success)]', ready: 'text-[var(--nova-success)]', connecting: 'text-[var(--nova-warning)]',
  error: 'text-[var(--nova-danger)]', idle: 'text-[var(--nova-text-faint)]', exited: 'text-[var(--nova-text-faint)]',
}
const sortableId = (id: string) => `agent-chat-project:${id}`
const strList = (v: unknown) => (Array.isArray(v) ? [...new Set(v.filter((x): x is string => typeof x === 'string' && Boolean(x)))] : [])
const updatedAt = (p: AgentChatProject) => p.sessions.reduce((max, s) => { const t = Date.parse(s.updated_at || s.created_at); return Number.isFinite(t) ? Math.max(max, t) : max }, 0)

function readPrefs(): SidebarPrefs {
  if (typeof window === 'undefined') return DEFAULT_PREFS
  try {
    const raw = window.localStorage.getItem(PREFS_KEY)
    if (!raw) return DEFAULT_PREFS
    const v = JSON.parse(raw) as Record<string, unknown>
    return {
      sortMode: typeof v.sortMode === 'string' && (SORT_MODES as readonly string[]).includes(v.sortMode) ? (v.sortMode as SortMode) : 'updated',
      pinnedProjects: strList(v.pinnedProjects), manualProjectOrder: strList(v.manualProjectOrder),
      projectOpenedAt: v.projectOpenedAt && typeof v.projectOpenedAt === 'object' ? Object.fromEntries(Object.entries(v.projectOpenedAt).filter(([k, n]) => k && typeof n === 'number' && Number.isFinite(n) && n > 0)) : {},
    }
  } catch (error) { console.warn('[AgentChatSidebar] parsing preferences failed', { error }); return DEFAULT_PREFS }
}

function normalizePrefs(prefs: SidebarPrefs, projects: AgentChatProject[]): SidebarPrefs {
  const byKey = new Map(projects.flatMap((p) => [[p.id, p.id], [p.path, p.id]] as const))
  const mapIds = (list: string[]) => [...new Set(list.map((k) => byKey.get(k)).filter((id): id is string => Boolean(id)))]
  const manual = mapIds(prefs.manualProjectOrder)
  if (manual.length) for (const p of projects) if (!manual.includes(p.id)) manual.push(p.id)
  return { ...prefs, pinnedProjects: mapIds(prefs.pinnedProjects), manualProjectOrder: manual, projectOpenedAt: Object.fromEntries(Object.entries(prefs.projectOpenedAt).flatMap(([k, v]) => { const id = byKey.get(k); return id ? [[id, v]] : [] })) }
}

function orderProjects(projects: AgentChatProject[], prefs: SidebarPrefs): AgentChatProject[] {
  const pinned = new Set(prefs.pinnedProjects); const rank = new Map(prefs.manualProjectOrder.map((id, i) => [id, i])); const fb = prefs.manualProjectOrder.length + projects.length
  const primary = prefs.sortMode === 'manual' ? (p: AgentChatProject) => fb - (rank.get(p.id) ?? fb) : prefs.sortMode === 'opened' ? (p: AgentChatProject) => prefs.projectOpenedAt[p.id] || 0 : updatedAt
  const secondary = prefs.sortMode === 'opened' ? updatedAt : () => 0
  return projects.map((item, i) => ({ item, i }))
    .sort((a, b) => Number(pinned.has(b.item.id)) - Number(pinned.has(a.item.id)) || primary(b.item) - primary(a.item) || secondary(b.item) - secondary(a.item) || a.i - b.i)
    .map(({ item }) => item)
}

export interface AgentChatActivitySidebarProps {
  projects: AgentChatProject[]; activitiesByProject: ReadonlyMap<string, readonly AgentChatSidebarActivity[]>
  loading: boolean; error: string; activeProjectId: string; projectDirectoryBusy: boolean
  onSelectProject: (project: AgentChatProject) => void; onOpenActivity: (project: AgentChatProject, activity: AgentChatSidebarActivity) => void
  onOpenSession: (project: AgentChatProject, session: AgentChatSession) => void; onRenameSession: (project: AgentChatProject, session: AgentChatSession) => void
  onDeleteSession: (project: AgentChatProject, session: AgentChatSession) => void; onCreateSession: (project: AgentChatProject, customAgentId?: string) => void
  onOpenHistory: (project?: AgentChatProject) => void; onAddProject: () => void
  onRenameProject: (project: AgentChatProject) => void; onRelinkProject: (project: AgentChatProject) => void; onArchiveProject: (project: AgentChatProject) => void
  onNavigate?: () => void
}

/** Project navigation with live work, bounded recent conversations, and durable history access. */
export function AgentChatActivitySidebar(props: AgentChatActivitySidebarProps) {
  const { projects, activitiesByProject, loading, error, activeProjectId, projectDirectoryBusy, onAddProject, onOpenHistory, onNavigate } = props
  const { t } = useTranslation()
  const [prefs, setPrefs] = useState<SidebarPrefs>(readPrefs)
  useEffect(() => { setPrefs((cur) => normalizePrefs(cur, projects)) }, [projects])
  useEffect(() => {
    if (typeof window === 'undefined') return
    try { window.localStorage.setItem(PREFS_KEY, JSON.stringify(prefs)) } catch (err) { console.warn('[AgentChatSidebar] persisting preferences failed', { error: err }) }
  }, [prefs])

  const ordered = useMemo(() => orderProjects(projects, prefs), [prefs, projects])
  const sensors = useSensors(useSensor(MouseSensor, { activationConstraint: { delay: 180, tolerance: 5 } }), useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 8 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }))

  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    const a = active.data.current as { kind?: string; projectID?: string } | undefined
    const o = over?.data.current as { kind?: string; projectID?: string } | undefined
    if (a?.kind !== 'project' || o?.kind !== 'project' || !a.projectID || !o.projectID || a.projectID === o.projectID) return
    setPrefs((cur) => {
      if (cur.sortMode !== 'manual') return cur
      const ids = orderProjects(projects, cur).map((p) => p.id)
      const from = ids.indexOf(a.projectID!); const to = ids.indexOf(o.projectID!)
      if (from === -1 || to === -1) return cur
      ids.splice(to, 0, ...ids.splice(from, 1))
      void reorderAgentChatProjects(ids).catch((err) => console.error('[AgentChatSidebar] persisting project order failed', { error: err }))
      return { ...cur, manualProjectOrder: ids }
    })
  }

  return (
    <div className="flex h-full min-h-0 flex-col border-r border-[var(--nova-border)] bg-[var(--nova-surface)]">
      <div data-agent-chat-sidebar-header className="flex h-9 shrink-0 items-center gap-1 pl-2.5 pr-1">
        <span className="min-w-0 flex-1 truncate text-[10px] font-medium uppercase tracking-wide text-[var(--nova-text-faint)]">{t('agentChat.sidebar.projects')}</span>
        <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" disabled={projectDirectoryBusy} onClick={onAddProject} aria-label={t('agentChat.project.add')}>{projectDirectoryBusy ? <Loader2 className="animate-spin" /> : <Plus />}</Button>
        <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" onClick={() => { onNavigate?.(); onOpenHistory() }} aria-label={t('agentChat.history.open')}><Clock3 /></Button>
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button type="button" variant="ghost" size="icon-xs" className="shrink-0" aria-label={t('agentChat.sidebar.sort.label', { mode: t(`agentChat.sidebar.sort.${prefs.sortMode}`) })}><ArrowDownUp /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="min-w-40">
            {SORT_MODES.map((mode) => (
              <DropdownMenuItem key={mode} aria-current={mode === prefs.sortMode ? 'true' : undefined} onSelect={() => setPrefs((cur) => normalizePrefs(mode === 'manual' && !cur.manualProjectOrder.length ? { ...cur, sortMode: mode, manualProjectOrder: orderProjects(projects, cur).map((p) => p.id) } : { ...cur, sortMode: mode }, projects))}>
                <Check className={mode === prefs.sortMode ? '' : 'opacity-0'} />{t(`agentChat.sidebar.sort.${mode}`)}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>

      <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
        <div className="min-h-0 flex-1 overflow-y-auto p-1.5 pt-0">
          {error ? <InlineErrorNotice className="mb-2" message={error} title={t('agentChat.sidebar.loadFailed')} /> : null}
          {loading && !projects.length ? <LoadingState label={t('router.loading')} variant="panel" className="min-h-0 px-0 py-1" />
            : !projects.length ? <p className="px-2 py-3 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agentChat.sidebar.noProjects')}</p> : (
              <SortableContext items={ordered.map((p) => sortableId(p.id))} strategy={verticalListSortingStrategy}>
                {ordered.map((project) => (
                  <SidebarProjectItem
                    key={project.id} project={project} deferContent={projects.length > 30} activeProjectId={activeProjectId}
                    manualSorting={prefs.sortMode === 'manual'} pinned={prefs.pinnedProjects.includes(project.id)}
                    activities={activitiesByProject.get(project.id) ?? []} sidebar={props}
                    onRecordOpened={() => setPrefs((cur) => ({ ...cur, projectOpenedAt: { ...cur.projectOpenedAt, [project.id]: Date.now() } }))}
                    onTogglePinned={() => setPrefs((cur) => ({ ...cur, pinnedProjects: cur.pinnedProjects.includes(project.id) ? cur.pinnedProjects.filter((v) => v !== project.id) : [project.id, ...cur.pinnedProjects] }))}
                  />
                ))}
              </SortableContext>
            )}
        </div>
      </DndContext>
    </div>
  )
}

function SidebarProjectItem({ project, deferContent, activeProjectId, manualSorting, pinned, activities, sidebar, onRecordOpened, onTogglePinned }: {
  project: AgentChatProject; deferContent: boolean; activeProjectId: string; manualSorting: boolean; pinned: boolean
  activities: readonly AgentChatSidebarActivity[]; sidebar: AgentChatActivitySidebarProps; onRecordOpened: () => void; onTogglePinned: () => void
}) {
  const { t } = useTranslation()
  const active = project.id === activeProjectId
  const [expanded, setExpanded] = useState(active)
  const [renderContent, setRenderContent] = useState(active)
  const [visibleLimit, setVisibleLimit] = useState(5)
  const rowTogglePending = useRef(false)
  useLayoutEffect(() => { if (active && !rowTogglePending.current) setExpanded(true); rowTogglePending.current = false }, [active, activeProjectId])
  useLayoutEffect(() => { if (expanded) setRenderContent(true) }, [expanded])
  useEffect(() => { if (!expanded) setVisibleLimit(5) }, [expanded])

  const sortable = useSortable({ id: sortableId(project.id), data: { kind: 'project', projectID: project.id }, disabled: !manualSorting })
  const style: CSSProperties = { transform: CSS.Transform.toString(sortable.transform), transition: sortable.transition }
  const openAction = (fn: () => void) => { onRecordOpened(); sidebar.onNavigate?.(); fn(); closeMobilePanes() }
  const handleToggle = () => {
    rowTogglePending.current = !active; setExpanded((c) => !c); sidebar.onNavigate?.()
    if (active) sidebar.onSelectProject(project); else startTransition(() => { onRecordOpened(); sidebar.onSelectProject(project) })
  }

  const name = project.name || project.path
  const sessionIDs = new Set(project.sessions.map((s) => s.id))
  const activityBySession = new Map<string, AgentChatSidebarActivity>()
  const supplemental: AgentChatSidebarActivity[] = []
  for (const a of activities) { if (a.kind === 'agent' && a.sessionId && sessionIDs.has(a.sessionId)) activityBySession.set(a.sessionId, a); else supplemental.push(a) }
  const recent = project.sessions.slice(0, visibleLimit)
  const recentIDs = new Set(recent.map((s) => s.id))
  const visibleSessions = [...recent, ...project.sessions.filter((s) => !recentIDs.has(s.id) && activityBySession.has(s.id))]
  const hasExpandable = Boolean(project.error || visibleSessions.length || supplemental.length || project.total > 0)
  const managed = project.type === 'agents'
  const ProjectIcon = project.type === 'general' || managed ? Bot : (expanded ? FolderOpen : Folder)
  const dragProps = manualSorting ? { ...sortable.attributes, ...sortable.listeners } : {}

  const menuItems = (Item: typeof DropdownMenuItem | typeof ContextMenuItem, ctx: boolean) => (
    <>
      {!managed ? <Item onSelect={() => sidebar.onRenameProject(project)}>{ctx ? <Pencil /> : null}{t('agentChat.project.rename')}</Item> : null}
      {!managed ? <Item onSelect={() => sidebar.onRelinkProject(project)}>{t('agentChat.project.relink')}</Item> : null}
      <Item onSelect={onTogglePinned}>{pinned ? <PinOff /> : <Pin />}{t(pinned ? 'agentChat.sidebar.unpinProject' : 'agentChat.sidebar.pinProject')}</Item>
      {!managed ? <Item variant={ctx ? 'destructive' : 'default'} className={ctx ? undefined : 'text-[var(--nova-danger)]'} onSelect={() => sidebar.onArchiveProject(project)}>{t('agentChat.project.archive')}</Item> : null}
    </>
  )

  return (
    <div ref={sortable.setNodeRef} style={style} className={`mb-1 ${sortable.isDragging ? 'relative z-20 opacity-80' : ''}`}>
      <DeferredContent eager={!deferContent} placeholder={<button type="button" ref={sortable.setActivatorNodeRef} {...dragProps} onClick={handleToggle} className="w-full truncate rounded px-2 py-1.5 text-left text-xs">{name}</button>}>
        <div>
          <ContextMenu>
            <AgentChatProjectDetailsCard project={project} active={active} manualSorting={manualSorting}>
              <ContextMenuTrigger asChild>
                <div data-current-project={active ? 'true' : undefined} className={cn('group flex items-center gap-0.5 rounded-[var(--nova-radius)] px-0.5 transition-colors', active ? 'bg-[var(--nova-surface-2)]' : 'hover:bg-[var(--nova-hover)]')}>
                  <button ref={sortable.setActivatorNodeRef} data-slot="agent-chat-project-toggle" data-project-id={project.id} type="button" {...dragProps} onClick={handleToggle}
                    aria-expanded={hasExpandable ? expanded : undefined} aria-current={active ? 'location' : undefined}
                    aria-label={hasExpandable ? t(expanded ? 'agentChat.sidebar.collapseProject' : 'agentChat.sidebar.expandProject', { name }) : name}
                    aria-description={manualSorting ? t('agentChat.sidebar.longPressToReorder') : undefined}
                    className={`flex min-w-0 flex-1 items-center gap-1.5 rounded-[var(--nova-radius)] py-1.5 pl-1 text-left outline-none focus-visible:bg-[var(--nova-active)] ${manualSorting ? 'cursor-default' : ''}`}>
                    <ChevronRight data-slot="agent-chat-project-chevron" aria-hidden="true" className={cn('size-3.5 shrink-0 text-[var(--nova-text-faint)] transition-transform duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)]', expanded && 'rotate-90', !hasExpandable && 'invisible')} />
                    <ProjectIcon className={cn('size-3.5 shrink-0', active ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-muted)]')} />
                    <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{name}</span>
                    {project.status === 'missing' ? <CircleAlert className="size-3 shrink-0 text-[var(--nova-warning)]" aria-label={t('agentChat.project.missing')} /> : null}
                    {pinned ? <Pin className="size-3 shrink-0 text-[var(--nova-text-faint)]" aria-hidden="true" /> : null}
                  </button>
                  {project.total > 0 ? <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100" onClick={() => { sidebar.onNavigate?.(); sidebar.onOpenHistory(project) }} aria-label={t('agentChat.sidebar.openAllConversationsIn', { name })}><Clock3 /></Button> : null}
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild><Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-0 transition-opacity group-hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100" aria-label={t('agentChat.sidebar.projectActions', { name })}><MoreHorizontal /></Button></DropdownMenuTrigger>
                    <DropdownMenuContent align="end" className="min-w-36"><PluginActionsMenuItem projectId={project.id} context="general" />{menuItems(DropdownMenuItem, false)}</DropdownMenuContent>
                  </DropdownMenu>
                  <NewProjectConversationButton project={project} onCreate={(id) => openAction(() => sidebar.onCreateSession(project, id))} />
                </div>
              </ContextMenuTrigger>
            </AgentChatProjectDetailsCard>
            <ContextMenuContent className="min-w-40">{menuItems(ContextMenuItem, true)}</ContextMenuContent>
          </ContextMenu>

          {hasExpandable ? (
            <div data-slot="agent-chat-project-content" data-state={expanded ? 'open' : 'closed'} aria-hidden={!expanded} inert={!expanded}
              onTransitionEnd={(e) => { if (e.target === e.currentTarget && e.propertyName === 'grid-template-rows' && !expanded) setRenderContent(false) }}
              className={cn('grid transition-[grid-template-rows,opacity] duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)]', expanded ? 'grid-rows-[1fr] opacity-100' : 'grid-rows-[0fr] opacity-0')}>
              <div className="min-h-0 overflow-hidden">
                <div className="ml-3 mt-1 border-l border-[var(--nova-border-soft)] pl-1.5">
                  {project.error ? <p className="px-2 py-2 text-[11px] text-[var(--nova-danger)]">{project.error}</p> : null}
                  {(expanded || renderContent) && (visibleSessions.length > 0 || supplemental.length > 0) ? (
                    <div className="py-1">
                      {visibleSessions.map((session) => {
                        const a = activityBySession.get(session.id)
                        const title = session.title || t('chat.untitledSession')
                        const running = a?.status === 'running'
                        return (
                          <ContextMenu key={session.id}>
                            <ContextMenuTrigger asChild>
                              <ActivityButton slot="agent-chat-conversation-row" title={title} focused={a?.focused ?? false} status={a?.status}
                                ariaLabel={a ? `${title} · ${t(`agentChat.sidebar.status.${a.status}`)}` : t('agentChat.history.openSession', { title })}
                                onOpen={() => openAction(() => sidebar.onOpenSession(project, session))} />
                            </ContextMenuTrigger>
                            <ContextMenuContent className="min-w-40">
                              <ContextMenuItem onSelect={() => sidebar.onRenameSession(project, session)}><Pencil />{t('chat.renameSession')}</ContextMenuItem>
                              <ContextMenuItem variant="destructive" disabled={project.sessions.length <= 1 || running} onSelect={() => sidebar.onDeleteSession(project, session)}>
                                <Trash2 />{running ? t('agentChat.sidebar.deleteRunning') : t('chat.deleteSession')}
                              </ContextMenuItem>
                            </ContextMenuContent>
                          </ContextMenu>
                        )
                      })}
                      {supplemental.map((a) => <ActivityButton key={a.id} title={a.title} focused={a.focused} status={a.status} mono={a.kind !== 'agent'} onOpen={() => openAction(() => sidebar.onOpenActivity(project, a))} />)}
                    </div>
                  ) : null}
                  {visibleLimit < project.sessions.length ? (
                    <div className="px-1.5 py-1">
                      <button type="button" onClick={() => setVisibleLimit((c) => c + 5)} aria-label={t('agentChat.sidebar.showMoreIn', { name })}
                        className="shrink-0 py-1 text-left text-[10px] font-medium text-[var(--nova-text-faint)] outline-none transition-colors hover:text-[var(--nova-text-muted)] focus-visible:text-[var(--nova-text)] focus-visible:underline focus-visible:underline-offset-2">{t('agentChat.sidebar.showMore')}</button>
                    </div>
                  ) : null}
                </div>
              </div>
            </div>
          ) : null}
        </div>
      </DeferredContent>
    </div>
  )
}

function NewProjectConversationButton({ project, onCreate }: { project: AgentChatProject; onCreate: (customAgentId?: string) => void }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false); const [loading, setLoading] = useState(false); const pending = useRef(false)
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
      if (customAgentsForRuntime(fresh.effective.custom_agents, kind).length) setOpen(true); else onCreate()
    } catch (error) { console.error('[AgentChatSidebar] loading Project Agent choices failed', { projectId: project.id, error }); toast.error(t('agentChat.sidebar.createFailed')) }
    finally { pending.current = false; setLoading(false) }
  }
  return (
    <DropdownMenu open={open} onOpenChange={(next) => { void activate(next) }}>
      <DropdownMenuTrigger asChild>
        <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 opacity-60 transition-opacity hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100"
          disabled={project.status !== 'available' || loading} aria-label={t('agentChat.sidebar.newChatIn', { name: project.name || project.path })}>{loading ? <Loader2 className="animate-spin" /> : <Plus />}</Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48">
        <DropdownMenuItem onSelect={() => onCreate('')}>{t(kind === 'ide' ? 'agents.ide.title' : 'agents.general.title')}</DropdownMenuItem>
        {agents.map((a) => <DropdownMenuItem key={a.id} onSelect={() => onCreate(a.id)}><Bot />{a.name}</DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function ActivityButton({ title, focused, status, mono, ariaLabel, slot, onOpen }: { title: string; focused: boolean; status?: AgentChatActivityStatus; mono?: boolean; ariaLabel?: string; slot?: string; onOpen: () => void }) {
  const { t } = useTranslation()
  return (
    <button data-slot={slot} type="button" onClick={onOpen} aria-label={ariaLabel} aria-current={focused ? 'page' : undefined}
      className={cn('flex w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-1.5 py-1.5 text-left outline-none transition-colors focus-visible:bg-[var(--nova-active)] focus-visible:text-[var(--nova-text)]',
        focused ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')}>
      <span className={cn('min-w-0 flex-1 truncate text-[11px]', mono && 'font-mono text-[10px]')}>{title}</span>
      {status ? <span className={`inline-flex shrink-0 items-center gap-1 text-[9px] ${STATUS_TONE[status]}`}><span aria-hidden="true" className={`size-1.5 rounded-full bg-current ${status === 'running' || status === 'connecting' ? 'animate-pulse' : ''}`} /><span>{t(`agentChat.sidebar.status.${status}`)}</span></span> : null}
    </button>
  )
}

/** Shows complete Project identity beside the navigation without covering neighboring rows. */
export function AgentChatProjectDetailsCard({ project, active, manualSorting, children }: { project: AgentChatProject; active: boolean; manualSorting: boolean; children: ReactElement }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const trigger = useRef<ComponentRef<typeof HoverCardTrigger>>(null)
  const Icon = project.type === 'general' || project.type === 'agents' ? Bot : Folder
  return (
    <HoverCard open={open} openDelay={800} closeDelay={150} onOpenChange={(next) => { const el = trigger.current; setOpen(next && Boolean(el && (el.matches(':hover') || el.contains(el.ownerDocument.activeElement)))) }}>
      <HoverCardTrigger ref={trigger} asChild>{children}</HoverCardTrigger>
      <HoverCardContent data-slot="agent-chat-project-details" side="right" align="start" sideOffset={8} collisionPadding={12}
        className="w-60 rounded-xl border border-[var(--nova-border)] bg-[var(--nova-surface)] p-3 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
        <div className="flex min-w-0 items-center gap-2">
          <Icon aria-hidden="true" className={cn('size-4 shrink-0', active ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-muted)]')} />
          <span className="min-w-0 break-words text-xs font-medium leading-4">{project.name || project.path}</span>
        </div>
        <code className="mt-2 block break-all rounded-md bg-[var(--nova-surface-2)] px-2 py-1.5 text-[10px] leading-4 text-[var(--nova-text-muted)]">{project.path}</code>
        {manualSorting ? <p className="mt-2 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('agentChat.sidebar.longPressToReorder')}</p> : null}
      </HoverCardContent>
    </HoverCard>
  )
}

/** Fixed desktop toggle with a transient hover/focus preview; only pinning changes persisted layout. */
export function AgentChatSidebarToggle({ visible, onToggle, tree }: { visible: boolean; onToggle: () => void; tree: AgentChatActivitySidebarProps }) {
  const { t } = useTranslation()
  const [peeking, setPeeking] = useState(false)
  const timers = useRef<{ open: number | null; close: number | null }>({ open: null, close: null })
  const clear = (k?: 'open' | 'close') => { for (const key of k ? [k] : (['open', 'close'] as const)) if (timers.current[key] !== null) { window.clearTimeout(timers.current[key]!); timers.current[key] = null } }
  const schedulePeek = () => { clear('close'); if (!visible && !peeking && timers.current.open === null) timers.current.open = window.setTimeout(() => { timers.current.open = null; setPeeking(true) }, 120) }
  const closePeek = () => { clear(); timers.current.close = window.setTimeout(() => { timers.current.close = null; setPeeking(false) }, 160) }
  useEffect(() => () => clear(), [])

  return (
    <div className="pointer-events-none absolute inset-0 z-40" data-agent-chat-sidebar-toggle onMouseEnter={schedulePeek} onMouseLeave={closePeek} onFocusCapture={schedulePeek} onBlurCapture={closePeek}
      onKeyDown={(e) => { if (e.key === 'Escape') { clear(); setPeeking(false) } }}>
      <Button className="pointer-events-auto absolute left-2 top-1.5" type="button" variant="ghost" size="icon-xs"
        onClick={() => { clear(); setPeeking(false); onToggle() }} aria-label={t(visible ? 'agentChat.sidebar.hide' : 'agentChat.sidebar.show')} aria-pressed={visible}><PanelLeft /></Button>
      <AnimatePresence>{peeking && !visible ? <SidebarPeek><AgentChatActivitySidebar {...tree} onNavigate={() => setPeeking(false)} /></SidebarPeek> : null}</AnimatePresence>
    </div>
  )
}

function SidebarPeek({ children }: { children: ReactNode }) {
  const present = useIsPresent(); const reduced = useReducedMotionConfig()
  return (
    <motion.div data-agent-chat-sidebar-peek aria-hidden={!present} inert={!present} style={{ pointerEvents: present ? 'auto' : 'none' }}
      className="absolute bottom-0 left-0 top-9 w-[clamp(240px,20vw,300px)] overflow-hidden rounded-b-xl border border-[var(--nova-border)] bg-[var(--nova-surface)] shadow-xl"
      initial={{ opacity: 0, x: reduced ? 0 : -12 }} animate={{ opacity: 1, x: 0 }} exit={{ opacity: 0, x: reduced ? 0 : -12 }} transition={{ duration: reduced ? 0 : 0.16, ease: novaEase }}>
      {children}
    </motion.div>
  )
}

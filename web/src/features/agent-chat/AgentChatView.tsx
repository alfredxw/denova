import { ProjectDevelopmentTools } from '@/features/platform/ProjectDevelopmentTools'
import { useIsMobile } from '@/hooks/useIsMobile'
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { FolderPlus, FolderX } from 'lucide-react'
import { toast } from '@/lib/toast'
import { EmptyState } from '@/components/common/EmptyState'
import { LoadingState } from '@/components/common/LoadingState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import type { AdaptiveSurfaceControls } from '@/components/layout/adaptive-surface'
import type { WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import type { AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import type { ToolNavigationIntent, ToolNavigationTarget } from '@/components/Chat/tool-navigation'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { ReviewFeedbackComment, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { workspaceChangeImpact, workspaceChangePaths, type WorkspaceChangeMetadata } from '@/features/changes/types'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { useProjectFileEvents } from '@/hooks/useProjectFileEvents'
import {
  addAgentChatProject, archiveAgentChatProject, createAgentChatSession, deleteAgentChatSession,
  getAgentChatProjects, relinkAgentChatProject, renameAgentChatProject, renameAgentChatSession,
  selectAgentChatProjectDirectory, type AgentChatProject, type AgentChatSession,
} from './api'
import { AgentChatActivitySidebar, type AgentChatActivitySidebarProps } from './AgentChatActivitySidebar'
import { AgentChatAddProjectDialog } from './AgentChatAddProjectDialog'
import { AgentChatProjectGroup, DESKTOP_SECONDARY_PANE_CONTROLS, type AgentChatPaneControls } from './AgentChatProjectGroup'
import { AgentChatSecondaryPaneControl } from './AgentChatNewTabMenuItems'
import { AgentChatSessionHistoryDialog } from './AgentChatSessionHistoryDialog'
import { AgentChatSidebarToggle } from './AgentChatSidebarToggle'
import { AgentChatTabContent } from './AgentChatTabContent'
import type { AgentChatConversationState } from './AgentChatConversationTab'
import { AgentChatTabDragContext } from './AgentChatTabBar'
import { agentChatSessionBindingKey } from './sidebar-activity'
import { pendingAgentChatSessionNavigation } from './session-navigation'
import {
  createTabId, draftSessionTitle, emptyProjectTabState, incrementProjectRefreshSignals,
  persistSidebarVisible, persistWorkbenchState, readSidebarVisible, readStoredWorkbenchState,
  reconcileWorkbenchProjects, tabGroup, tabsInGroup, type AgentChatProjectTabState,
} from './tab-state'
import { terminalTabLabel } from './terminal/TerminalTabView'
import { useTerminalSessionLifecycle } from './terminal/use-terminal-session-lifecycle'
import { useAgentChatActivityNavigator } from './use-agent-chat-activity-navigator'
import { useAgentChatSessionNavigation } from './use-agent-chat-session-navigation'
import { mountedAgentChatTabKey, useAgentChatTabWorkbench } from './use-agent-chat-tab-workbench'
import { useAgentChatTerminalTabs } from './use-agent-chat-terminal-tabs'
import {
  AGENT_CHAT_GROUP_IDS, agentChatPageIdsForProjectType, type AgentChatDocumentReviewNavigation,
  type AgentChatAgentTab, type AgentChatGroupId, type AgentChatPageId, type AgentChatPageRenderContext,
  type AgentChatReviewRenderContext, type AgentChatReviewTab, type AgentChatSubAgentTab, type AgentChatTab,
} from './types'
import './workspace-surface.css'

interface AgentChatViewProps {
  composerSettings: WritingComposerSettingsController
  tellers: Teller[]
  imagePresets: ImagePreset[]
  novaDir?: string
  autoSaveEnabled?: boolean
  autoSaveDelayMs?: number
  renderPage: (projectId: string, workspace: string, pageId: AgentChatPageId, context: AgentChatPageRenderContext) => ReactNode
  renderReview: (tab: AgentChatReviewTab, disabled: boolean, context: AgentChatReviewRenderContext) => ReactNode
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
  onBeforeCreateBook?: () => Promise<boolean>
  onBookCreated?: (workspace: string) => void | Promise<void>
  onBooksChange?: () => void | Promise<void>
  onWorkspaceChanged?: (projectId: string, workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}

type RenameModalState =
  | { kind: 'project'; project: AgentChatProject }
  | { kind: 'session'; project: AgentChatProject; session: AgentChatSession }

type ConfirmModalState =
  | { kind: 'deleteSession'; project: AgentChatProject; session: AgentChatSession }
  | { kind: 'archiveProject'; project: AgentChatProject }

/** User-level AgentChat workspace with per-project persisted tab layouts and independent runtimes. */
export function AgentChatView({
  composerSettings, tellers, imagePresets, novaDir = '', autoSaveEnabled = true, autoSaveDelayMs = 1200,
  renderPage, renderReview, onFlushHandlerChange, onBeforeCreateBook, onBookCreated, onBooksChange, onWorkspaceChanged,
}: AgentChatViewProps) {
  const isPhone = useIsMobile()
  const { t } = useTranslation()
  const [projects, setProjects] = useState<AgentChatProject[]>([])
  const [projectsLoading, setProjectsLoading] = useState(true)
  const [projectsError, setProjectsError] = useState('')
  const [expandedProjectId, setExpandedProjectId] = useState<string | null>(null)
  const [workbench, setWorkbench] = useState(readStoredWorkbenchState)
  const [toolNavByProject, setToolNavByProject] = useState<Record<string, ToolNavigationIntent>>({})
  const [historyModal, setHistoryModal] = useState<{ open: boolean; projectId: string }>({ open: false, projectId: '' })
  const [addProjectOpen, setAddProjectOpen] = useState(false)
  const [renameModal, setRenameModal] = useState<RenameModalState | null>(null)
  const [confirmModal, setConfirmModal] = useState<ConfirmModalState | null>(null)
  const [projectDirectoryBusy, setProjectDirectoryBusy] = useState(false)
  const [mountedTabKeys, setMountedTabKeys] = useState<ReadonlySet<string>>(() => new Set())
  const [conversationStates, setConversationStates] = useState<Record<string, AgentChatConversationState>>({})
  const [liveRunningBindings, setLiveRunningBindings] = useState<ReadonlySet<string>>(() => new Set())
  const [filesEditorRefreshSignals, setFilesEditorRefreshSignals] = useState<ReadonlyMap<string, number>>(() => new Map())
  const [filesTreeRefreshSignals, setFilesTreeRefreshSignals] = useState<ReadonlyMap<string, number>>(() => new Map())
  const [projectPageRefreshSignals, setProjectPageRefreshSignals] = useState<ReadonlyMap<string, number>>(() => new Map())
  const [documentReviewNavigation, setDocumentReviewNavigation] = useState<AgentChatDocumentReviewNavigation | null>(null)

  const workbenchRef = useRef(workbench); workbenchRef.current = workbench
  const projectsRef = useRef(projects); projectsRef.current = projects
  const projectDirectoryBusyRef = useRef(false)
  const liveRunningBindingsRef = useRef<ReadonlySet<string>>(new Set())
  const refreshSeqRef = useRef(0)
  const navNonceRef = useRef(0)
  const toolNavNonceRef = useRef(0)
  const tabFlushHandlersRef = useRef(new Map<string, EditorFlushHandler>())

  const { bindTerminalSession, markTerminalTabsClosing } = useTerminalSessionLifecycle(workbench, projectsLoading, setWorkbench)

  const patchProjectTabs = useCallback((projectID: string, mapTab: (tab: AgentChatTab) => AgentChatTab) => {
    setWorkbench((cur) => {
      const state = cur.projects[projectID]
      return state ? { ...cur, projects: { ...cur.projects, [projectID]: { ...state, tabs: state.tabs.map(mapTab) } } } : cur
    })
  }, [])

  const applyReconciledProjects = useCallback((next: AgentChatProject[]) => {
    setProjects(next)
    setWorkbench((cur) => {
      const reconciled = reconcileWorkbenchProjects(cur, next)
      const activeProjectId = reconciled.activeProjectId || next.find((p) => p.current)?.id || next[0]?.id || ''
      return { ...reconciled, activeProjectId }
    })
  }, [])

  const refreshProjects = useCallback(async (): Promise<AgentChatProject[] | null> => {
    const seq = ++refreshSeqRef.current
    try {
      const next = await getAgentChatProjects()
      if (refreshSeqRef.current !== seq) return null
      applyReconciledProjects(next)
      setProjectsError('')
      const openBindings = new Set<string>()
      for (const [projectID, state] of Object.entries(workbenchRef.current.projects)) {
        for (const tab of state.tabs) if (tab.kind === 'agent') openBindings.add(agentChatSessionBindingKey(projectID, tab.sessionId))
      }
      const curLive = liveRunningBindingsRef.current
      const retained = new Set([...curLive].filter((k) => openBindings.has(k)))
      if (retained.size !== curLive.size) { liveRunningBindingsRef.current = retained; setLiveRunningBindings(retained) }
      return next
    } catch (error) {
      if (refreshSeqRef.current !== seq) return null
      console.error('[AgentChatView] loading projects failed', { error })
      setProjectsError(error instanceof Error ? error.message : String(error))
      return null
    } finally {
      if (refreshSeqRef.current === seq) setProjectsLoading(false)
    }
  }, [applyReconciledProjects])

  useEffect(() => { void refreshProjects() }, [refreshProjects])
  useEffect(() => {
    const onVisible = () => { if (document.visibilityState === 'visible') void refreshProjects() }
    window.addEventListener('focus', onVisible)
    document.addEventListener('visibilitychange', onVisible)
    return () => { window.removeEventListener('focus', onVisible); document.removeEventListener('visibilitychange', onVisible) }
  }, [refreshProjects])
  useEffect(() => { if (!projectsLoading) persistWorkbenchState(workbench) }, [projectsLoading, workbench])

  useEffect(() => {
    if (projectsLoading) return
    setMountedTabKeys((cur) => {
      let next: Set<string> | null = null
      const mount = (projectID: string, tabID: string) => {
        const key = mountedAgentChatTabKey(projectID, tabID)
        if (!cur.has(key)) { next ??= new Set(cur); next.add(key) }
      }
      const activeState = workbench.projects[workbench.activeProjectId]
      if (activeState?.activeTabIds.primary) mount(workbench.activeProjectId, activeState.activeTabIds.primary)
      if (activeState?.secondaryVisible && activeState.activeTabIds.secondary) mount(workbench.activeProjectId, activeState.activeTabIds.secondary)
      for (const project of projects) {
        const running = new Set(project.sessions.filter((s) => s.running).map((s) => s.id))
        if (running.size === 0) continue
        for (const tab of workbench.projects[project.id]?.tabs ?? []) {
          if (tab.kind === 'agent' && running.has(tab.sessionId)) mount(project.id, tab.id)
        }
      }
      return next ?? cur
    })
  }, [projects, projectsLoading, workbench.activeProjectId, workbench.projects])

  const registerTabFlushHandler = useCallback((projectID: string, tabId: string, handler: EditorFlushHandler | null) => {
    const key = mountedAgentChatTabKey(projectID, tabId)
    if (handler) tabFlushHandlersRef.current.set(key, handler)
    else tabFlushHandlersRef.current.delete(key)
  }, [])

  const flushTabDrafts = useCallback(async (keys?: ReadonlySet<string>): Promise<boolean> => {
    for (const [key, flush] of tabFlushHandlersRef.current) {
      if (keys && !keys.has(key)) continue
      try { if (!(await flush())) return false }
      catch (error) { console.error('[AgentChatView] flushing tab draft failed', { key, error }); return false }
    }
    return true
  }, [])

  const flushProjectDrafts = useCallback((projectID: string) => {
    const tabs = workbenchRef.current.projects[projectID]?.tabs ?? []
    return flushTabDrafts(new Set(tabs.map((tab) => mountedAgentChatTabKey(projectID, tab.id))))
  }, [flushTabDrafts])

  useEffect(() => { onFlushHandlerChange?.(flushTabDrafts); return () => onFlushHandlerChange?.(null) }, [flushTabDrafts, onFlushHandlerChange])

  const { activateTab, closeTabs, focusGroup, hideSecondaryPane, openTab, relocateTab, renameTab, showSecondaryPane, togglePinTab } = useAgentChatTabWorkbench({
    workbenchRef, setWorkbench, setMountedTabKeys, flushTabDrafts, tabFlushHandlersRef, markTerminalTabsClosing,
  })
  const { commands: terminalCommands, statuses: terminalStatuses, openTerminal, updateTitle: updateTerminalTitle, handleStatusChange: handleTerminalStatusChange } = useAgentChatTerminalTabs({ setWorkbench, openTab })

  const handleConversationStateChange = useCallback((projectID: string, tabID: string, state: AgentChatConversationState) => {
    const key = mountedAgentChatTabKey(projectID, tabID)
    setConversationStates((cur) => {
      const prev = cur[key]
      if (prev?.sessionId === state.sessionId && prev.messages === state.messages && prev.isStreaming === state.isStreaming && prev.onResolveAsk === state.onResolveAsk) return cur
      return { ...cur, [key]: state }
    })
  }, [])

  const openSubAgentSession = useCallback((parentTab: AgentChatAgentTab, target: AgentSubAgentSessionTarget) => {
    if (target.parentSessionId !== parentTab.sessionId) return
    openTab({
      kind: 'subagent', id: createTabId('subagent'), projectId: parentTab.projectId, workspace: parentTab.workspace,
      group: tabGroup(parentTab) === 'primary' ? 'secondary' : 'primary',
      parentTabId: parentTab.id, parentSessionId: target.parentSessionId, sessionKey: target.sessionKey, title: target.name,
    })
  }, [openTab])

  const activeProjectId = workbench.activeProjectId
  const activeProject = projects.find((p) => p.id === activeProjectId) ?? null

  const selectProject = useCallback((projectID: string) => {
    setWorkbench((cur) => cur.activeProjectId === projectID
      ? cur
      : { activeProjectId: projectID, projects: cur.projects[projectID] ? cur.projects : { ...cur.projects, [projectID]: emptyProjectTabState() } })
  }, [])

  const openSessionTab = useCallback((project: AgentChatProject, session: AgentChatSession, group: AgentChatGroupId = 'primary') => {
    openTab({ kind: 'agent', id: createTabId('agent'), projectId: project.id, workspace: project.path, group, sessionId: session.id })
  }, [openTab])

  const openDraftSession = useCallback((project: AgentChatProject, group: AgentChatGroupId = 'primary') => {
    const tabId = createTabId('agent')
    openTab({ kind: 'agent', id: tabId, projectId: project.id, workspace: project.path, group, sessionId: `s-${tabId}`, draft: true })
  }, [openTab])

  useEffect(() => {
    if (projectsLoading || pendingAgentChatSessionNavigation()) return
    const project = projectsRef.current.find((c) => c.id === activeProjectId)
    if (!project || project.status !== 'available' || workbenchRef.current.projects[project.id]?.tabs.length) return
    console.info('[agent-chat] Opening default conversation draft', { projectId: project.id })
    openDraftSession(project)
  }, [activeProjectId, openDraftSession, projectsLoading])

  const openConfiguredSession = useCallback(async (project: AgentChatProject, customAgentId: string, group: AgentChatGroupId = 'primary') => {
    try {
      const session = await createAgentChatSession(project.id, '', customAgentId)
      await refreshProjects()
      openSessionTab(project, session, group)
    } catch (error) {
      console.error('[AgentChatView] creating configured conversation failed', { projectID: project.id, customAgentID: customAgentId, error })
      toast.error(t('chat.sessionRail.createFailed'), { description: error instanceof Error ? error.message : String(error) })
    }
  }, [openSessionTab, refreshProjects, t])

  const openBranchedSession = useCallback((project: AgentChatProject, session: AgentChatSession, group: AgentChatGroupId = 'primary') => {
    setProjects((cur) => cur.map((c) => c.id !== project.id ? c : {
      ...c,
      total: c.sessions.some((s) => s.id === session.id) ? c.total : c.total + 1,
      sessions: [session, ...c.sessions.filter((s) => s.id !== session.id)],
    }))
    openSessionTab(project, session, group)
    void refreshProjects()
  }, [openSessionTab, refreshProjects])

  const commitDraftSession = useCallback((projectID: string, tabId: string, message: string) => {
    patchProjectTabs(projectID, (tab) => (tab.id === tabId && tab.kind === 'agent' && tab.draft ? { ...tab, draft: undefined, pendingTitle: draftSessionTitle(message) } : tab))
    void refreshProjects()
  }, [patchProjectTabs, refreshProjects])

  const renameSession = useCallback(async (projectID: string, session: AgentChatSession, title: string) => {
    try { await renameAgentChatSession(projectID, session.id, title); await refreshProjects() }
    catch (error) { console.error('[AgentChatView] renaming session failed', { sessionId: session.id, error }); throw error }
  }, [refreshProjects])

  const deleteSession = useCallback(async (projectID: string, session: AgentChatSession) => {
    try {
      await deleteAgentChatSession(projectID, session.id)
      await closeTabs(projectID, workbench.projects[projectID]?.tabs.filter((tab) => tab.kind === 'agent' && tab.sessionId === session.id).map((tab) => tab.id) || [])
      await refreshProjects()
    } catch (error) {
      console.error('[AgentChatView] deleting session failed', { sessionId: session.id, error })
      throw error
    }
  }, [closeTabs, refreshProjects, workbench.projects])

  const openProjectPage = useCallback((project: AgentChatProject, group: AgentChatGroupId, pageId: AgentChatPageId) => {
    if (agentChatPageIdsForProjectType(project.type).includes(pageId)) {
      openTab({ kind: 'page', id: createTabId('page'), projectId: project.id, workspace: project.path, group, pageId })
    }
  }, [openTab])

  const openProjectFiles = useCallback((project: AgentChatProject, group: AgentChatGroupId, selectedPath?: string) => {
    openTab({ kind: 'files', id: createTabId('files'), projectId: project.id, workspace: project.path, group, selectedPath })
  }, [openTab])

  const setFilesSelectedPath = useCallback((projectID: string, tabId: string, path: string | null) => {
    patchProjectTabs(projectID, (tab) => (tab.id === tabId && tab.kind === 'files' ? { ...tab, selectedPath: path || undefined } : tab))
  }, [patchProjectTabs])

  const openProjectFile = useCallback((projectID: string, path: string, preferredGroup: AgentChatGroupId) => {
    const project = projects.find((c) => c.id === projectID)
    if (!project) return
    const existing = workbenchRef.current.projects[projectID]?.tabs.find((tab) => tab.kind === 'files')
    openProjectFiles(project, existing ? tabGroup(existing) : preferredGroup, path)
  }, [openProjectFiles, projects])

  const openToolNavigationTarget = useCallback((projectID: string, group: AgentChatGroupId, target: ToolNavigationTarget) => {
    const project = projects.find((c) => c.id === projectID)
    if (!project) return
    if (target.kind === 'workspace_file') { openProjectFile(projectID, target.path, group); return }
    if (target.kind !== 'lore_item') return
    setToolNavByProject((cur) => ({ ...cur, [projectID]: { target, nonce: ++toolNavNonceRef.current } }))
    openProjectPage(project, group, 'lore')
  }, [openProjectFile, openProjectPage, projects])

  const handleWorkspaceChanged = useCallback(async (changedProjectId: string, changedWorkspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => {
    if (changedProjectId && metadata.origin !== 'files-tab') {
      setFilesEditorRefreshSignals((cur) => incrementProjectRefreshSignals(cur, [changedProjectId]))
      if (metadata.impact === 'structure') setFilesTreeRefreshSignals((cur) => incrementProjectRefreshSignals(cur, [changedProjectId]))
    }
    if (changedProjectId && metadata.origin !== 'project-page') {
      setProjectPageRefreshSignals((cur) => incrementProjectRefreshSignals(cur, [changedProjectId]))
    }
    await onWorkspaceChanged?.(changedProjectId, changedWorkspace, paths, metadata)
  }, [onWorkspaceChanged])

  useProjectFileEvents(activeProjectId, async (event) => {
    if (!activeProject || event.project_id !== activeProject.id) return
    await handleWorkspaceChanged(activeProject.id, event.workspace || activeProject.path, workspaceChangePaths(event), { impact: workspaceChangeImpact(event), origin: 'external' })
  })

  const oppositeOfConversationGroup = (state: AgentChatProjectTabState): AgentChatGroupId =>
    AGENT_CHAT_GROUP_IDS.find((g) => state.tabs.find((tab) => tab.id === state.activeTabIds[g])?.kind === 'agent') === 'primary' ? 'secondary' : 'primary'

  const openDocumentReviewFeedback = useCallback((projectID: string, selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => {
    const resource = comment.target
    const project = selection.source === 'document' && resource?.id ? projects.find((c) => c.id === projectID && c.type === 'book') : undefined
    if (!project || !resource?.id) return
    const pageId: AgentChatPageId = resource.kind === 'lore_item' ? 'lore' : 'reader'
    const state = workbenchRef.current.projects[project.id] ?? emptyProjectTabState()
    const existing = state.tabs.find((tab) => tab.kind === 'page' && tab.pageId === pageId)
    openProjectPage(project, existing ? tabGroup(existing) : oppositeOfConversationGroup(state), pageId)
    setDocumentReviewNavigation({
      projectId: project.id,
      target: resource.kind === 'lore_item' ? { kind: 'lore_item', id: resource.id, field: 'content' } : { kind: 'workspace_file', id: resource.id },
      commentID: comment.id,
      nonce: ++navNonceRef.current,
    })
  }, [openProjectPage, projects])

  const openChangeReview = useCallback((projectID: string, workspace: string, reviewThreadID: string, groupID: string) => {
    const state = workbench.projects[projectID] ?? emptyProjectTabState()
    openTab({
      kind: 'review', id: createTabId('review'), projectId: projectID, workspace,
      group: oppositeOfConversationGroup(state), threadID: reviewThreadID, groupID: groupID || undefined,
    })
  }, [openTab, workbench.projects])

  const handleRunningChange = useCallback((projectID: string, sessionId: string, running: boolean | null) => {
    const key = agentChatSessionBindingKey(projectID, sessionId)
    const cur = liveRunningBindingsRef.current
    const wasRunning = cur.has(key)
    if (running === null) { if (wasRunning) void refreshProjects(); return }
    const next = new Set(cur)
    if (running) next.add(key); else next.delete(key)
    if (next.size !== cur.size || [...next].some((item) => !cur.has(item))) {
      liveRunningBindingsRef.current = next
      setLiveRunningBindings(next)
    }
    if (!running && wasRunning) void refreshProjects()
  }, [refreshProjects])

  const sessionTitles = useMemo(() => new Map(
    projects.flatMap((p) => p.sessions.map((s) => [agentChatSessionBindingKey(p.id, s.id), s.title] as const)),
  ), [projects])

  const tabTitle = useCallback((tab: AgentChatTab) => {
    if (tab.customTitle) return tab.customTitle
    switch (tab.kind) {
      case 'agent': return sessionTitles.get(agentChatSessionBindingKey(tab.projectId, tab.sessionId)) || tab.pendingTitle || t('chat.untitledSession')
      case 'subagent': return tab.title
      case 'terminal': return terminalTabLabel(tab, t)
      case 'files': return t('files.title')
      case 'page': return t(`agentChat.page.${tab.pageId}`)
      case 'review': return t('agentChat.review.tab')
    }
  }, [sessionTitles, t])

  const { activitiesByProject, isSessionRunning, openHistorySession, openOrActivateSession, openSidebarActivity } = useAgentChatActivityNavigator({
    projects, workbench, liveRunningBindings, terminalStatuses, tabTitle, refreshProjects, activateTab, openSessionTab,
  })
  const { syncSignals, pendingActions, consumePendingAction } = useAgentChatSessionNavigation({
    refreshProjects, openOrActivateSession, onOpenFile: (project, path) => openProjectFiles(project, 'secondary', path),
  })

  const chooseProjectDirectory = useCallback(async (relinkTarget?: AgentChatProject) => {
    if (projectDirectoryBusyRef.current) return
    projectDirectoryBusyRef.current = true; setProjectDirectoryBusy(true)
    try {
      const selection = await selectAgentChatProjectDirectory(relinkTarget?.path)
      if (selection.canceled || !selection.path) return
      if (relinkTarget) {
        if (!(await flushProjectDrafts(relinkTarget.id))) return
        await relinkAgentChatProject(relinkTarget.id, selection.path)
        await refreshProjects()
      } else {
        const added = await addAgentChatProject(selection.path)
        await refreshProjects()
        selectProject(added.id)
      }
    } catch (error) {
      console.error('[AgentChatView] project directory selection failed', { action: relinkTarget ? 'relink' : 'add', projectID: relinkTarget?.id, error })
      toast.error(t(relinkTarget ? 'agentChat.project.relinkFailed' : 'agentChat.project.addFailed'), { description: error instanceof Error ? error.message : String(error) })
    } finally { projectDirectoryBusyRef.current = false; setProjectDirectoryBusy(false) }
  }, [flushProjectDrafts, refreshProjects, selectProject, t])

  const handleBookCreated = useCallback(async (workspace: string, projectID: string) => {
    const next = await refreshProjects()
    const created = next?.find((p) => p.id === projectID || p.path === workspace)
    if (created) selectProject(created.id)
    await Promise.resolve(onBookCreated?.(workspace))
  }, [onBookCreated, refreshProjects, selectProject])

  const treeProps: AgentChatActivitySidebarProps = {
    projects, activitiesByProject, loading: projectsLoading, error: projectsError, activeProjectId,
    onSelectProject: (project) => selectProject(project.id),
    onOpenActivity: openSidebarActivity,
    onOpenSession: openOrActivateSession,
    onRenameSession: (project, session) => setRenameModal({ kind: 'session', project, session }),
    onDeleteSession: (project, session) => setConfirmModal({ kind: 'deleteSession', project, session }),
    onCreateSession: (project, customAgentId) => { if (customAgentId === undefined) openDraftSession(project); else void openConfiguredSession(project, customAgentId) },
    onOpenHistory: (project) => setHistoryModal({ open: true, projectId: project?.id || activeProjectId }),
    onAddProject: () => setAddProjectOpen(true),
    projectDirectoryBusy,
    onRenameProject: (project) => setRenameModal({ kind: 'project', project }),
    onRelinkProject: (project) => void chooseProjectDirectory(project),
    onArchiveProject: (project) => setConfirmModal({ kind: 'archiveProject', project }),
  }

  const renderProjectGroup = (project: AgentChatProject, state: AgentChatProjectTabState, group: AgentChatGroupId, paneVisible: boolean, mobileControls: AgentChatPaneControls) => {
    const projectRunning = project.sessions.some((s) => isSessionRunning(project, s))
    const secondaryTabs = tabsInGroup(state.tabs, 'secondary')
    const openInGroup = (action: () => void, target: AgentChatGroupId) => { action(); if (target === 'secondary' && mobileControls.isMobile) mobileControls.openRight() }
    const secondaryControl = (
      <AgentChatSecondaryPaneControl
        visible={secondaryTabs.length > 0 && (mobileControls.isMobile ? mobileControls.openPaneId === 'agent-chat-secondary' : state.secondaryVisible)}
        hasTabs={secondaryTabs.length > 0}
        expanded={expandedProjectId === project.id}
        onToggleExpanded={!isPhone && !mobileControls.isMobile ? () => { setExpandedProjectId((cur) => (cur === project.id ? null : project.id)); focusGroup(project.id, 'secondary') } : undefined}
        newChatDisabled={project.status !== 'available'}
        terminalCommands={terminalCommands}
        pageIds={agentChatPageIdsForProjectType(project.type)}
        onShow={() => (mobileControls.isMobile ? mobileControls.openRight() : showSecondaryPane(project.id))}
        onHide={() => (mobileControls.isMobile ? mobileControls.closePane() : hideSecondaryPane(project.id))}
        onNewAgentTab={(target) => openInGroup(() => openDraftSession(project, target), target)}
        onNewTerminalTab={(target, profileID, profileName) => openInGroup(() => openTerminal(project, target, profileID, profileName), target)}
        onOpenFiles={(target) => openInGroup(() => openProjectFiles(project, target), target)}
        onOpenPage={(target, pageID) => openInGroup(() => openProjectPage(project, target, pageID), target)}
      />
    )
    return (
      <AgentChatProjectGroup
        project={project} state={state} group={group} paneVisible={paneVisible} mobileControls={mobileControls}
        mountedTabKeys={mountedTabKeys} terminalCommands={terminalCommands} secondaryControl={secondaryControl} tabTitle={tabTitle}
        renderTab={(tab, active) => {
          const conv = tab.kind === 'agent' ? project.sessions.find((s) => s.id === tab.sessionId) : undefined
          const syncRevision = tab.kind === 'agent'
            ? `${conv?.updated_at ?? ''}:${conv?.message_count ?? 0}:${conv?.running ? 'running' : 'idle'}:${syncSignals.get(agentChatSessionBindingKey(tab.projectId, tab.sessionId)) ?? 0}`
            : ''
          const subTab = tab.kind === 'agent' ? state.tabs.find((c): c is AgentChatSubAgentTab => c.kind === 'subagent' && c.parentTabId === tab.id) : undefined
          const activeSubAgent = subTab && state.activeTabIds[tabGroup(subTab)] === subTab.id
            ? { parentSessionId: subTab.parentSessionId, sessionKey: subTab.sessionKey, name: subTab.title }
            : null
          return (
            <AgentChatTabContent
              tab={tab} projectType={project.type} active={active} running={projectRunning} conversationSyncRevision={syncRevision}
              pendingAction={tab.kind === 'agent' ? pendingActions.get(agentChatSessionBindingKey(project.id, tab.sessionId)) : undefined}
              onPendingActionConsumed={() => { if (tab.kind === 'agent') consumePendingAction(agentChatSessionBindingKey(project.id, tab.sessionId)) }}
              conversationState={tab.kind === 'subagent' ? conversationStates[mountedAgentChatTabKey(project.id, tab.parentTabId)] : undefined}
              activeSubAgentSession={activeSubAgent}
              composerSettings={composerSettings} tellers={tellers} imagePresets={imagePresets}
              autoSaveEnabled={autoSaveEnabled} autoSaveDelayMs={autoSaveDelayMs}
              filesEditorRefreshSignal={filesEditorRefreshSignals.get(project.id) ?? 0}
              filesTreeRefreshSignal={filesTreeRefreshSignals.get(project.id) ?? 0}
              projectPageRefreshSignal={projectPageRefreshSignals.get(project.id) ?? 0}
              renderPage={renderPage} renderReview={renderReview}
              navigationIntent={documentReviewNavigation?.projectId === tab.projectId ? documentReviewNavigation : null}
              toolNavigationIntent={toolNavByProject[tab.projectId] || null}
              onDocumentReviewFeedbackOpen={openDocumentReviewFeedback}
              onOpenPage={(projectID, groupID, pageID) => { const target = projects.find((c) => c.id === projectID); if (target) openProjectPage(target, groupID, pageID) }}
              onFlushHandlerChange={registerTabFlushHandler} onFilesSelectedPathChange={setFilesSelectedPath}
              onOpenProjectFile={openProjectFile} onOpenToolTarget={openToolNavigationTarget} onOpenChangeReview={openChangeReview}
              onWorkspaceChanged={handleWorkspaceChanged} onRunningChange={handleRunningChange} onConversationStateChange={handleConversationStateChange}
              onOpenSubAgentSession={(parentTab, target) => {
                openSubAgentSession(parentTab, target)
                if (mobileControls.isMobile) { if (tabGroup(parentTab) === 'primary') mobileControls.openRight(); else mobileControls.closePane() }
              }}
              onDraftCommitted={(message) => commitDraftSession(project.id, tab.id, message)}
              onCreateSession={(_title, customAgentId) => customAgentId === undefined ? openDraftSession(project, group) : openConfiguredSession(project, customAgentId, group)}
              onBranchSession={(session) => openBranchedSession(project, session, group)}
              onTerminalSessionEstablished={(tabID, session) => bindTerminalSession(project.id, tabID, session)}
              onTerminalTitleChange={(tabID, title) => updateTerminalTitle(project.id, tabID, title)}
              onTerminalStatusChange={handleTerminalStatusChange}
            />
          )
        }}
        onFocus={(target) => focusGroup(project.id, target)}
        onActivate={(target, tabID) => activateTab(project.id, target, tabID)}
        onClose={(tabIDs) => { void closeTabs(project.id, tabIDs) }}
        onRename={(tabID, title) => renameTab(project.id, tabID, title)}
        onTogglePin={(tabID) => togglePinTab(project.id, tabID)}
        onMoveTab={(sourceID, target, beforeID) => relocateTab(project.id, sourceID, target, beforeID)}
        onNewAgentTab={(target) => openDraftSession(project, target)}
        onNewTerminalTab={(target, profileID, profileName) => openTerminal(project, target, profileID, profileName)}
        onOpenFiles={(target) => openProjectFiles(project, target)}
        onOpenPage={(target, pageID) => openProjectPage(project, target, pageID)}
      />
    )
  }

  const activeProjectState = activeProject ? workbench.projects[activeProject.id] ?? emptyProjectTabState() : null
  const secondaryVisible = Boolean(activeProjectState?.secondaryVisible && tabsInGroup(activeProjectState.tabs, 'secondary').length > 0)
  const secondaryExpanded = secondaryVisible && !isPhone && activeProjectState?.focusedGroup === 'secondary' && expandedProjectId === activeProjectId
  useEffect(() => {
    if (expandedProjectId !== activeProjectId || !secondaryVisible || isPhone || activeProjectState?.focusedGroup === 'primary') setExpandedProjectId(null)
  }, [activeProjectId, expandedProjectId, secondaryVisible, isPhone, activeProjectState?.focusedGroup])

  const secondaryProjectLayers = projects.map((project) => {
    const state = workbench.projects[project.id] ?? emptyProjectTabState()
    const visible = project.id === activeProjectId && (isPhone || state.secondaryVisible)
    return (
      <section key={project.id} hidden={!visible} aria-hidden={!visible} className="absolute inset-0 flex min-h-0 flex-col">
        {renderProjectGroup(project, state, 'secondary', visible, DESKTOP_SECONDARY_PANE_CONTROLS)}
      </section>
    )
  })

  return (
    <>
      <AgentChatTabDragContext workbench={workbench} onMoveTab={relocateTab}>
        <AgentChatWorkspaceSurface
          sidebarProps={treeProps}
          secondaryPane={{
            focused: activeProjectState?.focusedGroup === 'secondary',
            onFocus: (focused) => { if (activeProject) focusGroup(activeProject.id, focused ? 'secondary' : 'primary') },
            available: Boolean(activeProjectState && tabsInGroup(activeProjectState.tabs, 'secondary').length),
            content: <div className="relative h-full min-h-0">{secondaryProjectLayers}</div>,
            visible: secondaryVisible,
            expanded: secondaryExpanded,
            layoutKey: `nova-agent-chat-secondary-layout:v1:${activeProjectId || 'empty'}`,
            onOpen: () => { if (activeProject) showSecondaryPane(activeProject.id) },
            onClose: () => { if (activeProject) hideSecondaryPane(activeProject.id) },
          }}
        >
          {(controls) => projectsLoading ? (
            <LoadingState label={t('router.loading')} layout="conversation" className="h-full min-h-0" />
          ) : activeProject?.status === 'missing' ? (
            <EmptyState variant="page" icon={FolderX} title={t('agentChat.project.missing')} description={activeProject.path} action={{ label: t(projectDirectoryBusy ? 'agentChat.project.selectingDirectory' : 'agentChat.project.relink'), onClick: () => void chooseProjectDirectory(activeProject) }} />
          ) : activeProject ? (
            <div className="relative h-full min-h-0">
              {projects.map((project) => {
                const state = workbench.projects[project.id] ?? emptyProjectTabState()
                const visible = project.id === activeProjectId
                return (
                  <section key={project.id} hidden={!visible} aria-hidden={!visible} className="absolute inset-0 flex min-h-0 flex-col">
                    <ProjectDevelopmentTools projectId={project.id} visible={visible} refreshSignal={filesEditorRefreshSignals.get(project.id) ?? 0} beforeAction={() => flushProjectDrafts(project.id)} onOpenFile={(path) => openProjectFiles(project, 'secondary', path)} />
                    <div className="min-h-0 flex-1">{renderProjectGroup(project, state, 'primary', visible && !(secondaryExpanded && !controls.isMobile), controls)}</div>
                  </section>
                )
              })}
            </div>
          ) : (
            <EmptyState variant="page" icon={FolderPlus} title={t('agentChat.empty.noWorkspace')} action={{ label: t(projectDirectoryBusy ? 'agentChat.project.selectingDirectory' : 'agentChat.project.add'), onClick: () => setAddProjectOpen(true) }} />
          )}
        </AgentChatWorkspaceSurface>
      </AgentChatTabDragContext>

      <AgentChatAddProjectDialog
        open={addProjectOpen} novaDir={novaDir} imagePresets={imagePresets}
        defaultImagePresetId={composerSettings.values?.ide_image_preset_id || 'game-cg'}
        onOpenChange={setAddProjectOpen} onOpenDirectory={() => chooseProjectDirectory()}
        onBeforeCreateBook={onBeforeCreateBook} onBookCreated={handleBookCreated} onBooksChange={onBooksChange ?? (() => undefined)}
      />
      <AgentChatSessionHistoryDialog
        open={historyModal.open} projects={projects} currentProjectId={activeProjectId} initialProjectId={historyModal.projectId}
        onOpenChange={(open) => setHistoryModal((cur) => ({ ...cur, open }))}
        onOpenSession={openHistorySession}
        onRenameSession={(item, title) => renameSession(item.project_id, item.session, title)}
        onDeleteSession={(item) => deleteSession(item.project_id, item.session)}
      />
      <RenameDialog
        open={Boolean(renameModal)}
        initialValue={renameModal?.kind === 'project' ? (renameModal.project.name || renameModal.project.path) : (renameModal?.session.title || '')}
        title={t(renameModal?.kind === 'project' ? 'agentChat.project.renameTitle' : 'chat.renameSession')}
        description={t(renameModal?.kind === 'project' ? 'agentChat.project.renameDescription' : 'agentChat.sidebar.renameSessionDescription')}
        label={t(renameModal?.kind === 'project' ? 'agentChat.project.name' : 'chat.sessionTitle')}
        requiredMessage={t(renameModal?.kind === 'project' ? 'agentChat.project.nameRequired' : 'agentChat.sidebar.sessionTitleRequired')}
        inputId={renameModal?.kind === 'project' ? 'agent-chat-project-name' : 'agent-chat-session-title'}
        onOpenChange={(open) => { if (!open) setRenameModal(null) }}
        onRename={async (value) => {
          if (!renameModal) return
          if (renameModal.kind === 'project') { await renameAgentChatProject(renameModal.project.id, value); await refreshProjects() }
          else await renameSession(renameModal.project.id, renameModal.session, value)
        }}
      />
      <ConfirmDialog
        open={Boolean(confirmModal)}
        onOpenChange={(open) => { if (!open) setConfirmModal(null) }}
        title={t(confirmModal?.kind === 'archiveProject' ? 'agentChat.project.archiveTitle' : 'agentChat.sidebar.deleteTitle')}
        description={confirmModal?.kind === 'archiveProject'
          ? t('agentChat.project.archiveDescription', { name: confirmModal.project.name || confirmModal.project.path })
          : t('agentChat.sidebar.deleteDescription', { title: confirmModal?.kind === 'deleteSession' ? (confirmModal.session.title || t('chat.untitledSession')) : '' })}
        confirmLabel={t(confirmModal?.kind === 'archiveProject' ? 'agentChat.project.archive' : 'common.delete')}
        pendingLabel={confirmModal?.kind === 'archiveProject' ? t('agentChat.project.archiving') : undefined}
        tone="danger"
        detailContent={confirmModal?.kind === 'archiveProject' ? (
          <div className="truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-2 text-xs text-[var(--nova-text-faint)]">{confirmModal.project.path}</div>
        ) : null}
        onConfirm={async () => {
          if (!confirmModal) return false
          if (confirmModal.kind === 'deleteSession') {
            await deleteSession(confirmModal.project.id, confirmModal.session)
            setConfirmModal(null)
            return true
          }
          if (!(await flushProjectDrafts(confirmModal.project.id))) return false
          await archiveAgentChatProject(confirmModal.project.id)
          refreshSeqRef.current += 1
          applyReconciledProjects(projectsRef.current.filter((p) => p.id !== confirmModal.project.id))
          return true
        }}
      />
    </>
  )
}

/** Keeps sidebar interaction state outside the live conversation tree. */
function AgentChatWorkspaceSurface({ sidebarProps, secondaryPane, children }: {
  sidebarProps: AgentChatActivitySidebarProps
  secondaryPane: { available: boolean; focused: boolean; onFocus: (focused: boolean) => void; content: ReactNode; visible: boolean; expanded: boolean; layoutKey: string; onOpen: () => void; onClose: () => void }
  children: ReactNode | ((controls: AdaptiveSurfaceControls) => ReactNode)
}) {
  const { t } = useTranslation()
  const [sidebarVisible, setSidebarVisible] = useState(readSidebarVisible)
  const toggleSidebar = useCallback(() => setSidebarVisible((v) => !v), [])
  useEffect(() => { persistSidebarVisible(sidebarVisible) }, [sidebarVisible])
  const sidebar = useMemo(() => <AgentChatActivitySidebar {...sidebarProps} />, [sidebarProps])

  return (
    <div className="h-full min-h-0" data-agent-chat-surface data-sidebar-visible={sidebarVisible} data-secondary-expanded={secondaryPane.expanded && secondaryPane.visible}>
      <ResourceWorkspace
        title={t('workbench.activity.agentchat')}
        secondaryView={{ available: secondaryPane.available, open: secondaryPane.focused, onOpenChange: secondaryPane.onFocus, returnToContentOnSelection: false, label: t('workbench.mobile.secondary') }}
        contentViews={{ value: 'content', items: [{ value: 'content', label: t('workbench.mobile.primary') }], onValueChange: () => {} }}
        className="h-full min-h-0"
        collapseAt={720}
        desktopOverlay={<AgentChatSidebarToggle visible={sidebarVisible} onToggle={toggleSidebar} tree={sidebarProps} />}
        leftResize={{ layoutKey: 'nova-agent-chat-activity-layout', label: t('layout.resize.sidebar'), defaultSize: '260px', minSize: '200px', maxSize: '36%', mainMinSize: '320px' }}
        left={{ id: 'agent-chat-activity', side: 'left', title: t('agentChat.sidebar.projects'), content: sidebar, desktopClassName: 'h-full min-h-0 min-w-0', desktopVisible: sidebarVisible }}
        rightExpanded={secondaryPane.expanded}
        rightResize={{ layoutKey: secondaryPane.layoutKey, label: t('agentChat.tabs.resizeSplit'), defaultSize: '66%', minSize: '280px', maxSize: '75%', mainMinSize: '360px' }}
        right={{ id: 'agent-chat-secondary', side: 'right', title: t('agentChat.tabs.secondaryWorkspace'), content: secondaryPane.content, desktopClassName: 'h-full min-h-0 min-w-0', desktopVisible: secondaryPane.visible, onOpen: secondaryPane.onOpen, onClose: secondaryPane.onClose }}
      >
        {children}
      </ResourceWorkspace>
    </div>
  )
}

function RenameDialog({ open, initialValue, title, description, label, requiredMessage, inputId, onOpenChange, onRename }: {
  open: boolean; initialValue: string; title: string; description: string; label: string; requiredMessage: string; inputId: string
  onOpenChange: (open: boolean) => void; onRename: (name: string) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [name, setName] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => { if (open) { setName(initialValue); setSubmitting(false); setError('') } }, [initialValue, open])
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (!open || submitting) return
    const next = name.trim()
    if (!next) { setError(requiredMessage); return }
    setSubmitting(true); setError('')
    try { await onRename(next); onOpenChange(false) }
    catch (err) { setError(err instanceof Error ? err.message : String(err)) }
    finally { setSubmitting(false) }
  }
  return (
    <Dialog open={open} onOpenChange={(nextOpen) => { if (!submitting) onOpenChange(nextOpen) }}>
      <DialogContent className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)] sm:max-w-md">
        <form onSubmit={(e) => { void submit(e) }}>
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription className="text-[var(--nova-text-muted)]">{description}</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2 py-4">
            <Label htmlFor={inputId}>{label}</Label>
            <Input id={inputId} autoFocus value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} />
            {error ? <p role="alert" className="text-xs text-[var(--nova-danger)]">{error}</p> : null}
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={submitting} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
            <Button type="submit" disabled={submitting}>{t('common.save')}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

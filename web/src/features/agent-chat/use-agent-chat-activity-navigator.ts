import { useCallback, useEffect, useMemo } from 'react'
import { getAgentChatActivity, type AgentChatHistoryItem, type AgentChatProject, type AgentChatSession } from './api'
import { agentChatSessionBindingKey, projectSidebarActivities, type AgentChatSidebarActivity } from './sidebar-activity'
import { emptyProjectTabState, tabGroup, type AgentChatWorkbenchState } from './tab-state'
import type { AgentChatTerminalStatus } from './terminal/TerminalTabView'
import type { AgentChatGroupId, AgentChatTab } from './types'

const DETACHED_ACTIVITY_REFRESH_INTERVAL_MS = 2_000

/** Projects open tabs, live status, and detached running sessions onto the AgentChat sidebar. */
export function useAgentChatActivityNavigator({
  projects, workbench, liveRunningBindings, terminalStatuses, tabTitle, refreshProjects, activateTab, openSessionTab,
}: {
  projects: AgentChatProject[]
  workbench: AgentChatWorkbenchState
  liveRunningBindings: ReadonlySet<string>
  terminalStatuses: ReadonlyMap<string, AgentChatTerminalStatus>
  tabTitle: (tab: AgentChatTab) => string
  refreshProjects: () => Promise<AgentChatProject[] | null>
  activateTab: (workspace: string, group: AgentChatGroupId, tabId: string) => void
  openSessionTab: (project: AgentChatProject, session: AgentChatSession) => void
}) {
  const isSessionRunning = useCallback(
    (project: AgentChatProject, session: AgentChatSession) => session.running || liveRunningBindings.has(agentChatSessionBindingKey(project.id, session.id)),
    [liveRunningBindings],
  )

  const openBindings = useMemo(() => {
    const bindings = new Set<string>()
    for (const [projectID, state] of Object.entries(workbench.projects)) {
      for (const tab of state.tabs) if (tab.kind === 'agent') bindings.add(agentChatSessionBindingKey(projectID, tab.sessionId))
    }
    return bindings
  }, [workbench.projects])

  const detachedRunning = useMemo(() => {
    const bindings = new Set<string>()
    for (const project of projects) {
      for (const session of project.sessions) {
        const key = agentChatSessionBindingKey(project.id, session.id)
        if (isSessionRunning(project, session) && !openBindings.has(key)) bindings.add(key)
      }
    }
    for (const key of liveRunningBindings) if (!openBindings.has(key)) bindings.add(key)
    return bindings
  }, [isSessionRunning, liveRunningBindings, openBindings, projects])

  useEffect(() => {
    if (detachedRunning.size === 0) return
    let stopped = false
    let pending = false
    const interval = window.setInterval(() => {
      if (pending) return
      pending = true
      void getAgentChatActivity()
        .then((bindings) => {
          if (stopped) return
          const current = new Set(bindings.map((b) => agentChatSessionBindingKey(b.project_id, b.session_id)).filter((k) => !openBindings.has(k)))
          if (current.size !== detachedRunning.size || [...current].some((k) => !detachedRunning.has(k))) return refreshProjects()
        })
        .catch((error) => console.warn('[useAgentChatActivityNavigator] refreshing detached activity failed', { error }))
        .finally(() => { pending = false })
    }, DETACHED_ACTIVITY_REFRESH_INTERVAL_MS)
    return () => { stopped = true; window.clearInterval(interval) }
  }, [detachedRunning, openBindings, refreshProjects])

  const activitiesByProject = useMemo(() => {
    const map = new Map<string, readonly AgentChatSidebarActivity[]>()
    for (const project of projects) {
      const state = workbench.projects[project.id] ?? emptyProjectTabState()
      const runningSessionIds = new Set(project.sessions.filter((s) => isSessionRunning(project, s)).map((s) => s.id))
      for (const tab of state.tabs) {
        if (tab.kind === 'agent' && liveRunningBindings.has(agentChatSessionBindingKey(project.id, tab.sessionId))) runningSessionIds.add(tab.sessionId)
      }
      map.set(project.id, projectSidebarActivities({ project, state, activeProjectId: workbench.activeProjectId, runningSessionIds, terminalStatuses, tabTitle }))
    }
    return map
  }, [isSessionRunning, liveRunningBindings, projects, tabTitle, terminalStatuses, workbench])

  const openOrActivateSession = useCallback((project: AgentChatProject, session: AgentChatSession) => {
    const existing = workbench.projects[project.id]?.tabs.find((t) => t.kind === 'agent' && t.sessionId === session.id)
    if (existing) activateTab(project.id, tabGroup(existing), existing.id)
    else openSessionTab(project, session)
  }, [activateTab, openSessionTab, workbench.projects])

  const openSidebarActivity = useCallback((project: AgentChatProject, activity: AgentChatSidebarActivity) => {
    if (activity.tabId && activity.group) { activateTab(project.id, activity.group, activity.tabId); return }
    if (activity.kind !== 'agent' || !activity.sessionId) return
    const session = project.sessions.find((c) => c.id === activity.sessionId)
    if (session) openSessionTab(project, session)
    else { console.warn('[useAgentChatActivityNavigator] detached activity session missing', { workspace: project.path, sessionId: activity.sessionId }); void refreshProjects() }
  }, [activateTab, openSessionTab, refreshProjects])

  const openHistorySession = useCallback((item: AgentChatHistoryItem) => {
    const project = projects.find((c) => c.id === item.project_id)
    if (project) openOrActivateSession(project, item.session)
    else { console.warn('[useAgentChatActivityNavigator] history project no longer registered', { projectId: item.project_id, sessionId: item.session.id }); void refreshProjects() }
  }, [openOrActivateSession, projects, refreshProjects])

  return { activitiesByProject, isSessionRunning, openHistorySession, openOrActivateSession, openSidebarActivity }
}

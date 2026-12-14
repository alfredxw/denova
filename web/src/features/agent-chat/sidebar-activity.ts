import type { AgentChatProject } from './api'
import { tabGroup, type AgentChatProjectTabState } from './tab-state'
import type { AgentChatGroupId, AgentChatTab } from './types'

export const agentChatSessionBindingKey = (projectID: string, sessionId: string) => `${projectID}\u0000${sessionId}`

export type AgentChatActivityStatus = 'idle' | 'running' | 'connecting' | 'ready' | 'exited' | 'error'

export interface AgentChatSidebarActivity {
  id: string
  projectId: string
  workspace: string
  kind: 'agent' | 'terminal'
  title: string
  status: AgentChatActivityStatus
  tabId?: string
  sessionId?: string
  group?: AgentChatGroupId
  paneVisible: boolean
  focused: boolean
}

/** Derive stable sidebar order from open tabs plus detached running sessions. */
export function projectSidebarActivities({ project, state, activeProjectId, runningSessionIds, terminalStatuses, tabTitle }: {
  project: AgentChatProject
  state: AgentChatProjectTabState
  activeProjectId: string
  runningSessionIds: ReadonlySet<string>
  terminalStatuses: ReadonlyMap<string, Exclude<AgentChatActivityStatus, 'idle' | 'running'>>
  tabTitle: (tab: AgentChatTab) => string
}): AgentChatSidebarActivity[] {
  const foreground = project.id === activeProjectId
  const openSessionIds = new Set<string>()
  const activities: AgentChatSidebarActivity[] = []

  for (const tab of state.tabs) {
    if (tab.kind !== 'agent' && tab.kind !== 'terminal') continue
    const group = tabGroup(tab)
    const paneVisible = foreground && (group === 'primary' || state.secondaryVisible) && state.activeTabIds[group] === tab.id
    const common = { projectId: project.id, workspace: project.path, title: tabTitle(tab), tabId: tab.id, group, paneVisible, focused: paneVisible && state.focusedGroup === group }
    if (tab.kind === 'agent') {
      openSessionIds.add(tab.sessionId)
      activities.push({ ...common, id: `agent:${tab.sessionId}`, kind: 'agent', sessionId: tab.sessionId, status: runningSessionIds.has(tab.sessionId) ? 'running' : 'idle' })
    } else {
      activities.push({ ...common, id: `terminal:${tab.id}`, kind: 'terminal', status: terminalStatuses.get(tab.id) ?? (tab.terminalSessionId ? 'ready' : 'connecting') })
    }
  }

  for (const session of project.sessions) {
    if (!runningSessionIds.has(session.id) || openSessionIds.has(session.id)) continue
    activities.push({ id: `agent:${session.id}`, projectId: project.id, workspace: project.path, kind: 'agent', title: session.title, status: 'running', sessionId: session.id, paneVisible: false, focused: false })
  }
  return activities
}

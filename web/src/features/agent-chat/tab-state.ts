import { nextActiveAfterClose, orderPinnedTabs } from '@/components/workbench/WorkbenchTabStrip'
import type { AgentChatProject } from './api'
import { AGENT_CHAT_GROUP_IDS, AGENT_CHAT_PAGE_IDS, agentChatPageIdsForProjectType, type AgentChatGroupId, type AgentChatPageId, type AgentChatTab } from './types'

const WORKBENCH_KEY = 'nova.agentchat.workbenches.v1'
const SIDEBAR_KEY = 'nova.agentchat.sidebarVisible.v1'
export const MAX_AGENT_CHAT_TABS = 12

export type ActiveTabIds = Record<AgentChatGroupId, string | null>
export type AgentChatActivityStatus = 'idle' | 'running' | 'connecting' | 'ready' | 'exited' | 'error'
export interface AgentChatProjectTabState { tabs: AgentChatTab[]; activeTabIds: ActiveTabIds; focusedGroup: AgentChatGroupId; secondaryVisible: boolean }
export interface AgentChatWorkbenchState { activeProjectId: string; projects: Record<string, AgentChatProjectTabState> }
export interface AgentChatSidebarActivity {
  id: string; projectId: string; workspace: string; kind: 'agent' | 'terminal'; title: string
  status: AgentChatActivityStatus; tabId?: string; sessionId?: string; group?: AgentChatGroupId; paneVisible: boolean; focused: boolean
}

export const sessionKey = (projectID: string, sessionId: string) => `${projectID}\u0000${sessionId}`
export const tabKey = (projectID: string, tabID: string) => `${projectID}\u0000${tabID}`
export const emptyProjectTabState = (): AgentChatProjectTabState => ({ tabs: [], activeTabIds: { primary: null, secondary: null }, focusedGroup: 'primary', secondaryVisible: false })
export const tabsInGroup = (tabs: AgentChatTab[], group: AgentChatGroupId) => tabs.filter((t) => t.group === group)
export const orderTabs = (tabs: AgentChatTab[]) => orderPinnedTabs(tabs, (t) => AGENT_CHAT_GROUP_IDS.indexOf(t.group))

const isPageId = (v: unknown): v is AgentChatPageId => typeof v === 'string' && (AGENT_CHAT_PAGE_IDS as readonly string[]).includes(v)
const isGroupId = (v: unknown): v is AgentChatGroupId => typeof v === 'string' && (AGENT_CHAT_GROUP_IDS as readonly string[]).includes(v)
const trimStr = (v: unknown) => (typeof v === 'string' ? v.trim() : '')

function storage(key: string, value?: string | null): string | null {
  if (typeof window === 'undefined') return null
  try {
    if (value === undefined) return window.localStorage.getItem(key)
    if (value === null) window.localStorage.removeItem(key)
    else window.localStorage.setItem(key, value)
  } catch (error) { console.warn('[tab-state] localStorage access failed', { key, error }) }
  return null
}

function finalizeProjectState(tabs: AgentChatTab[], active: Partial<Record<AgentChatGroupId, unknown>>, focusedGroup: unknown, secondaryVisible: boolean): AgentChatProjectTabState {
  const valid = (g: AgentChatGroupId) => (typeof active[g] === 'string' && tabs.some((t) => t.id === active[g] && t.group === g) ? (active[g] as string) : null)
  return {
    tabs, activeTabIds: { primary: valid('primary'), secondary: valid('secondary') },
    focusedGroup: isGroupId(focusedGroup) ? focusedGroup : 'primary',
    secondaryVisible: secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0,
  }
}

function parseTab(raw: unknown): AgentChatTab | null {
  if (!raw || typeof raw !== 'object') return null
  const v = raw as Record<string, unknown>
  const id = typeof v.id === 'string' ? v.id : ''
  const projectId = trimStr(v.projectId); const workspace = trimStr(v.workspace)
  if (!id || !projectId || !workspace || !isGroupId(v.group)) return null
  const base = { id, projectId, workspace, group: v.group, customTitle: typeof v.customTitle === 'string' && v.customTitle ? v.customTitle : undefined, pinned: v.pinned === true ? true : undefined }
  switch (v.kind) {
    case 'agent': return typeof v.sessionId === 'string' && v.sessionId ? { kind: 'agent', ...base, sessionId: v.sessionId } : null
    case 'terminal': {
      const profileId = trimStr(v.profileId)
      return profileId && profileId.length <= 128 && /^[a-z0-9][a-z0-9._-]*$/.test(profileId)
        ? { kind: 'terminal', ...base, profileId, profileName: trimStr(v.profileName) || undefined, title: typeof v.title === 'string' ? v.title : '', terminalSessionId: typeof v.terminalSessionId === 'string' ? v.terminalSessionId : undefined }
        : null
    }
    case 'page': return isPageId(v.pageId) ? { kind: 'page', ...base, pageId: v.pageId } : null
    case 'files': return { kind: 'files', ...base, selectedPath: trimStr(v.selectedPath) || undefined }
    case 'review': return typeof v.threadID === 'string' && v.threadID ? { kind: 'review', ...base, threadID: v.threadID, groupID: typeof v.groupID === 'string' ? v.groupID : undefined } : null
    default: return null
  }
}

export function readStoredWorkbenchState(): AgentChatWorkbenchState {
  const raw = storage(WORKBENCH_KEY)
  if (!raw) return { activeProjectId: '', projects: {} }
  try {
    const value = JSON.parse(raw) as Record<string, unknown>
    if (!value || typeof value !== 'object') throw new Error('not a record')
    const projects: Record<string, AgentChatProjectTabState> = {}
    for (const [rawId, rawState] of Object.entries((value.projects && typeof value.projects === 'object' ? value.projects : {}) as Record<string, unknown>)) {
      const projectId = rawId.trim()
      if (!projectId || !rawState || typeof rawState !== 'object') continue
      const s = rawState as Record<string, unknown>
      const tabs = orderTabs(dedupeTabs((Array.isArray(s.tabs) ? s.tabs : []).map(parseTab).filter((t): t is AgentChatTab => t !== null && t.projectId === projectId)).slice(0, MAX_AGENT_CHAT_TABS))
      const active = (s.activeTabIds && typeof s.activeTabIds === 'object' ? s.activeTabIds : {}) as Record<string, unknown>
      projects[projectId] = finalizeProjectState(tabs, active, s.focusedGroup, s.secondaryVisible === true)
    }
    return { activeProjectId: typeof value.activeProjectId === 'string' && projects[value.activeProjectId] ? value.activeProjectId : '', projects }
  } catch (error) {
    console.warn('[tab-state] parsing local workbench state failed', { error })
    return { activeProjectId: '', projects: {} }
  }
}

export function reconcileWorkbenchProjects(state: AgentChatWorkbenchState, projects: readonly AgentChatProject[]): AgentChatWorkbenchState {
  const reconciled: Record<string, AgentChatProjectTabState> = {}
  for (const project of projects) {
    const source = state.projects[project.id]
    if (!source) continue
    const visible = new Set(project.sessions.map((s) => s.id))
    const complete = project.total <= project.sessions.length
    const allowedPages = agentChatPageIdsForProjectType(project.type)
    const eligible = source.tabs.filter((t) => (t.kind === 'page' ? allowedPages.includes(t.pageId) : t.kind === 'review' ? project.type === 'book' : t.kind !== 'agent' || t.draft || t.pendingTitle !== undefined || !complete || visible.has(t.sessionId)))
    const parents = new Set(eligible.flatMap((t) => (t.kind === 'agent' ? [t.id] : [])))
    const tabs = eligible.filter((t) => t.kind !== 'subagent' || parents.has(t.parentTabId))
      .map((t) => ({ ...t, ...(t.kind === 'agent' && visible.has(t.sessionId) ? { pendingTitle: undefined } : {}), projectId: project.id, workspace: project.path }))
    reconciled[project.id] = finalizeProjectState(tabs, source.activeTabIds, source.focusedGroup, source.secondaryVisible)
  }
  return { activeProjectId: projects.find((p) => p.id === state.activeProjectId)?.id ?? '', projects: reconciled }
}

export function persistWorkbenchState(state: AgentChatWorkbenchState) {
  const projects = Object.fromEntries(Object.entries(state.projects).map(([id, p]) => [
    id, finalizeProjectState(p.tabs.filter((t) => t.kind !== 'subagent' && (t.kind !== 'agent' || !t.draft)), p.activeTabIds, p.focusedGroup, p.secondaryVisible),
  ]))
  storage(WORKBENCH_KEY, JSON.stringify({ ...state, projects }))
}

export const draftSessionTitle = (message: string) => {
  const chars = Array.from(message.replace(/^\/plan\s*/, '').trim())
  return chars.length > 60 ? `${chars.slice(0, 60).join('')}...` : chars.join('')
}
export const readSidebarVisible = () => storage(SIDEBAR_KEY) !== 'false'
export const persistSidebarVisible = (visible: boolean) => { storage(SIDEBAR_KEY, String(visible)) }

const tabDedupeKey = (t: AgentChatTab): string | null =>
  t.kind === 'page' ? `page:${t.pageId}` : t.kind === 'agent' ? (t.draft ? `draft:${t.group}` : `session:${t.sessionId}`)
    : t.kind === 'review' ? `review:${t.threadID}` : t.kind === 'subagent' ? `subagent:${t.parentTabId}` : t.kind === 'files' ? 'files' : null

function dedupeTabs(tabs: AgentChatTab[]): AgentChatTab[] {
  const ids = new Set<string>(); const keys = new Set<string>()
  return tabs.filter((t) => { const k = tabDedupeKey(t); if (ids.has(t.id) || (k && keys.has(k))) return false; ids.add(t.id); if (k) keys.add(k); return true })
}

export function appendTab(tabs: AgentChatTab[], next: AgentChatTab): { tabs: AgentChatTab[]; activeId: string } {
  const key = tabDedupeKey(next)
  const existing = key ? tabs.find((t) => tabDedupeKey(t) === key) : undefined
  if (existing) {
    const updated = existing.kind === 'files' && next.kind === 'files' && next.selectedPath
      ? tabs.map((t) => (t.id === existing.id ? { ...t, selectedPath: next.selectedPath } : t))
      : existing.kind === 'subagent' && next.kind === 'subagent'
        ? orderTabs(tabs.map((t) => (t.id === existing.id ? { ...next, id: existing.id } : t))) : tabs
    return { tabs: updated, activeId: existing.id }
  }
  const out = dedupeTabs([...tabs, next])
  while (out.filter((t) => t.kind !== 'subagent').length > MAX_AGENT_CHAT_TABS) {
    const idx = out.findIndex((t, pos) => t.kind !== 'subagent' && !t.pinned && pos < out.length - 1)
    if (idx === -1) break
    out.splice(idx, 1)
  }
  return { tabs: orderTabs(out), activeId: next.id }
}

export function moveTab(tabs: AgentChatTab[], sourceId: string, group: AgentChatGroupId, beforeId: string | null): AgentChatTab[] {
  const source = tabs.find((t) => t.id === sourceId)
  if (!source || sourceId === beforeId) return tabs
  const moved: AgentChatTab = { ...source, group }
  const rest = tabs.filter((t) => t.id !== sourceId)
  const idx = beforeId ? rest.findIndex((t) => t.id === beforeId) : -1
  return orderTabs(idx === -1 ? [...rest, moved] : [...rest.slice(0, idx), moved, ...rest.slice(idx)])
}

export const setTabPinned = (tabs: AgentChatTab[], tabId: string, pinned: boolean) => orderTabs(tabs.map((t) => (t.kind !== 'subagent' && t.id === tabId ? { ...t, pinned: pinned || undefined } : t)))
export const setTabTitle = (tabs: AgentChatTab[], tabId: string, title: string) => tabs.map((t) => (t.kind !== 'subagent' && t.id === tabId ? { ...t, customTitle: title.trim() || undefined } : t))
export const setTerminalTabTitle = (tabs: AgentChatTab[], tabId: string, title: string) => tabs.map((t) => (t.id === tabId && t.kind === 'terminal' && t.title !== title ? { ...t, title } : t))
export const otherTabIds = (tabs: AgentChatTab[], tabId: string) => { const a = tabs.find((t) => t.id === tabId); return a ? tabsInGroup(tabs, a.group).filter((t) => t.id !== tabId && !t.pinned).map((t) => t.id) : [] }
export const tabIdsAfter = (tabs: AgentChatTab[], tabId: string) => { const a = tabs.find((t) => t.id === tabId); const g = a ? tabsInGroup(tabs, a.group) : []; const i = g.findIndex((t) => t.id === tabId); return i === -1 ? [] : g.slice(i + 1).filter((t) => !t.pinned).map((t) => t.id) }
export const nextActiveTabId = (tabs: AgentChatTab[], closedId: string, activeId: string | null) => nextActiveAfterClose(tabs, closedId, activeId, (t) => t.id)

let tabSeq = 0
export const createTabId = (kind: AgentChatTab['kind']) => `${kind}-${Date.now().toString(36)}-${(++tabSeq).toString(36)}`

/** Derive stable sidebar order from open tabs plus detached running sessions. */
export function projectSidebarActivities({ project, state, activeProjectId, runningSessionIds, terminalStatuses, tabTitle }: {
  project: AgentChatProject; state: AgentChatProjectTabState; activeProjectId: string
  runningSessionIds: ReadonlySet<string>; terminalStatuses: ReadonlyMap<string, Exclude<AgentChatActivityStatus, 'idle' | 'running'>>
  tabTitle: (tab: AgentChatTab) => string
}): AgentChatSidebarActivity[] {
  const foreground = project.id === activeProjectId
  const openSessions = new Set<string>()
  const activities: AgentChatSidebarActivity[] = []
  for (const tab of state.tabs) {
    if (tab.kind !== 'agent' && tab.kind !== 'terminal') continue
    const paneVisible = foreground && (tab.group === 'primary' || state.secondaryVisible) && state.activeTabIds[tab.group] === tab.id
    const common = { projectId: project.id, workspace: project.path, title: tabTitle(tab), tabId: tab.id, group: tab.group, paneVisible, focused: paneVisible && state.focusedGroup === tab.group }
    if (tab.kind === 'agent') { openSessions.add(tab.sessionId); activities.push({ ...common, id: `agent:${tab.sessionId}`, kind: 'agent', sessionId: tab.sessionId, status: runningSessionIds.has(tab.sessionId) ? 'running' : 'idle' }) }
    else activities.push({ ...common, id: `terminal:${tab.id}`, kind: 'terminal', status: terminalStatuses.get(tab.id) ?? (tab.terminalSessionId ? 'ready' : 'connecting') })
  }
  for (const s of project.sessions) {
    if (runningSessionIds.has(s.id) && !openSessions.has(s.id)) {
      activities.push({ id: `agent:${s.id}`, projectId: project.id, workspace: project.path, kind: 'agent', title: s.title, status: 'running', sessionId: s.id, paneVisible: false, focused: false })
    }
  }
  return activities
}

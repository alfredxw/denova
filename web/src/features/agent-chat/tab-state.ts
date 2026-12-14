import { nextActiveAfterClose, orderPinnedTabs } from '@/components/workbench/WorkbenchTabStrip'
import { AGENT_CHAT_GROUP_IDS, AGENT_CHAT_PAGE_IDS, agentChatPageIdsForProjectType, type AgentChatGroupId, type AgentChatPageId, type AgentChatTab } from './types'
import type { AgentChatProject } from './api'

const WORKBENCH_STORAGE_KEY = 'nova.agentchat.workbenches.v1'
const SIDEBAR_VISIBLE_STORAGE_KEY = 'nova.agentchat.sidebarVisible.v1'
export const MAX_AGENT_CHAT_TABS = 12

export type ActiveTabIds = Record<AgentChatGroupId, string | null>
export const NO_ACTIVE_TABS: ActiveTabIds = { primary: null, secondary: null }

export interface AgentChatProjectTabState {
  tabs: AgentChatTab[]
  activeTabIds: ActiveTabIds
  focusedGroup: AgentChatGroupId
  secondaryVisible: boolean
}

export interface AgentChatWorkbenchState {
  activeProjectId: string
  projects: Record<string, AgentChatProjectTabState>
}

export const emptyProjectTabState = (): AgentChatProjectTabState => ({
  tabs: [],
  activeTabIds: { ...NO_ACTIVE_TABS },
  focusedGroup: 'primary',
  secondaryVisible: false,
})

function readStorage(key: string): string | null {
  if (typeof window === 'undefined') return null
  try { return window.localStorage.getItem(key) } catch (error) {
    console.warn('[features/agent-chat/tab-state.ts] reading local tab state failed', { key, error })
    return null
  }
}

function writeStorage(key: string, value: string | null) {
  if (typeof window === 'undefined') return
  try {
    if (value === null) window.localStorage.removeItem(key)
    else window.localStorage.setItem(key, value)
  } catch (error) {
    console.warn('[features/agent-chat/tab-state.ts] writing local tab state failed', { key, error })
  }
}

const isPageId = (value: unknown): value is AgentChatPageId => typeof value === 'string' && (AGENT_CHAT_PAGE_IDS as readonly string[]).includes(value)
const isGroupId = (value: unknown): value is AgentChatGroupId => typeof value === 'string' && (AGENT_CHAT_GROUP_IDS as readonly string[]).includes(value)

function parseTab(raw: unknown): AgentChatTab | null {
  if (!raw || typeof raw !== 'object') return null
  const v = raw as Record<string, unknown>
  const id = typeof v.id === 'string' ? v.id : ''
  const projectId = typeof v.projectId === 'string' ? v.projectId.trim() : ''
  const workspace = typeof v.workspace === 'string' ? v.workspace.trim() : ''
  if (!id || !projectId || !workspace || !isGroupId(v.group)) return null
  const common = {
    id, projectId, workspace, group: v.group,
    customTitle: typeof v.customTitle === 'string' && v.customTitle ? v.customTitle : undefined,
    pinned: v.pinned === true ? true : undefined,
  }
  switch (v.kind) {
    case 'agent':
      return typeof v.sessionId === 'string' && v.sessionId ? { kind: 'agent', ...common, sessionId: v.sessionId } : null
    case 'terminal': {
      const profileId = typeof v.profileId === 'string' ? v.profileId.trim() : ''
      if (!profileId || profileId.length > 128 || !/^[a-z0-9][a-z0-9._-]*$/.test(profileId)) return null
      return {
        kind: 'terminal', ...common, profileId,
        profileName: typeof v.profileName === 'string' ? v.profileName.trim() || undefined : undefined,
        title: typeof v.title === 'string' ? v.title : '',
        terminalSessionId: typeof v.terminalSessionId === 'string' ? v.terminalSessionId : undefined,
      }
    }
    case 'page':
      return isPageId(v.pageId) ? { kind: 'page', ...common, pageId: v.pageId } : null
    case 'files':
      return { kind: 'files', ...common, selectedPath: typeof v.selectedPath === 'string' ? v.selectedPath.trim() || undefined : undefined }
    case 'review':
      return typeof v.threadID === 'string' && v.threadID
        ? { kind: 'review', ...common, threadID: v.threadID, groupID: typeof v.groupID === 'string' ? v.groupID : undefined }
        : null
    default:
      return null
  }
}

export function readStoredWorkbenchState(): AgentChatWorkbenchState {
  const raw = readStorage(WORKBENCH_STORAGE_KEY)
  if (!raw) return { activeProjectId: '', projects: {} }
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object') throw new Error('not a record')
    const value = parsed as Record<string, unknown>
    const storedProjects = value.projects && typeof value.projects === 'object' ? (value.projects as Record<string, unknown>) : {}
    const projects: Record<string, AgentChatProjectTabState> = {}
    for (const [rawId, rawState] of Object.entries(storedProjects)) {
      const projectId = rawId.trim()
      if (!projectId || !rawState || typeof rawState !== 'object') continue
      const state = rawState as Record<string, unknown>
      const tabs = orderTabs(dedupeTabs((Array.isArray(state.tabs) ? state.tabs : []).map(parseTab).filter((tab): tab is AgentChatTab => tab !== null && tab.projectId === projectId)).slice(0, MAX_AGENT_CHAT_TABS))
      const active = state.activeTabIds && typeof state.activeTabIds === 'object' ? (state.activeTabIds as Record<string, unknown>) : {}
      const validActive = (group: AgentChatGroupId) => {
        const id = typeof active[group] === 'string' ? active[group] : ''
        return tabs.some((tab) => tab.id === id && tab.group === group) ? id : null
      }
      projects[projectId] = {
        tabs,
        activeTabIds: { primary: validActive('primary'), secondary: validActive('secondary') },
        focusedGroup: isGroupId(state.focusedGroup) ? state.focusedGroup : 'primary',
        secondaryVisible: state.secondaryVisible === true && tabsInGroup(tabs, 'secondary').length > 0,
      }
    }
    const activeProjectId = typeof value.activeProjectId === 'string' && projects[value.activeProjectId] ? value.activeProjectId : ''
    return { activeProjectId, projects }
  } catch (error) {
    console.warn('[features/agent-chat/tab-state.ts] parsing local workbench state failed', { error })
    return { activeProjectId: '', projects: {} }
  }
}

export function reconcileWorkbenchProjects(state: AgentChatWorkbenchState, projects: readonly AgentChatProject[]): AgentChatWorkbenchState {
  const reconciled: Record<string, AgentChatProjectTabState> = {}
  for (const project of projects) {
    const source = state.projects[project.id]
    if (!source) continue
    const visibleSessions = new Set(project.sessions.map((session) => session.id))
    const sessionListComplete = project.total <= project.sessions.length
    const allowedPages = agentChatPageIdsForProjectType(project.type)
    const eligible = source.tabs.filter((tab) => {
      if (tab.kind === 'page') return allowedPages.includes(tab.pageId)
      if (tab.kind === 'review' && project.type !== 'book') return false
      return tab.kind !== 'agent' || tab.draft || tab.pendingTitle !== undefined || !sessionListComplete || visibleSessions.has(tab.sessionId)
    })
    const parentIds = new Set(eligible.flatMap((tab) => (tab.kind === 'agent' ? [tab.id] : [])))
    const tabs = eligible
      .filter((tab) => tab.kind !== 'subagent' || parentIds.has(tab.parentTabId))
      .map((tab) => ({
        ...tab,
        ...(tab.kind === 'agent' && visibleSessions.has(tab.sessionId) ? { pendingTitle: undefined } : {}),
        projectId: project.id,
        workspace: project.path,
      }))
    reconciled[project.id] = {
      ...source,
      tabs,
      activeTabIds: {
        primary: tabs.some((tab) => tab.id === source.activeTabIds.primary) ? source.activeTabIds.primary : null,
        secondary: tabs.some((tab) => tab.id === source.activeTabIds.secondary) ? source.activeTabIds.secondary : null,
      },
      secondaryVisible: source.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0,
    }
  }
  return {
    activeProjectId: projects.find((project) => project.id === state.activeProjectId)?.id ?? '',
    projects: reconciled,
  }
}

export function persistWorkbenchState(state: AgentChatWorkbenchState) {
  const projects = Object.fromEntries(
    Object.entries(state.projects).map(([projectId, project]) => {
      const tabs = project.tabs.filter((tab) => tab.kind !== 'subagent' && (tab.kind !== 'agent' || !tab.draft))
      const activeTabIds = Object.fromEntries(
        AGENT_CHAT_GROUP_IDS.map((group) => [group, tabs.some((tab) => tab.id === project.activeTabIds[group]) ? project.activeTabIds[group] : null]),
      ) as ActiveTabIds
      return [projectId, { ...project, tabs, activeTabIds, secondaryVisible: project.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0 }]
    }),
  )
  writeStorage(WORKBENCH_STORAGE_KEY, JSON.stringify({ ...state, projects }))
}

export function draftSessionTitle(message: string) {
  const chars = Array.from(message.replace(/^\/plan\s*/, '').trim())
  return chars.length > 60 ? `${chars.slice(0, 60).join('')}...` : chars.join('')
}

export function incrementProjectRefreshSignals(current: ReadonlyMap<string, number>, projectIDs: readonly string[]): ReadonlyMap<string, number> {
  const next = new Map(current)
  projectIDs.forEach((id) => next.set(id, (next.get(id) ?? 0) + 1))
  return next
}

export const readSidebarVisible = () => readStorage(SIDEBAR_VISIBLE_STORAGE_KEY) !== 'false'
export const persistSidebarVisible = (visible: boolean) => writeStorage(SIDEBAR_VISIBLE_STORAGE_KEY, visible ? 'true' : 'false')

function tabDedupeKey(tab: AgentChatTab): string | null {
  switch (tab.kind) {
    case 'page': return `page:${tab.pageId}`
    case 'agent': return tab.draft ? `draft:${tab.group}` : `session:${tab.sessionId}`
    case 'review': return `review:${tab.threadID}`
    case 'subagent': return `subagent:${tab.parentTabId}`
    case 'files': return 'files'
    case 'terminal': return null
  }
}

export function dedupeTabs(tabs: AgentChatTab[]): AgentChatTab[] {
  const seenIds = new Set<string>()
  const seenKeys = new Set<string>()
  return tabs.filter((tab) => {
    if (seenIds.has(tab.id)) return false
    const key = tabDedupeKey(tab)
    if (key && seenKeys.has(key)) return false
    seenIds.add(tab.id)
    if (key) seenKeys.add(key)
    return true
  })
}

export const tabGroup = (tab: AgentChatTab): AgentChatGroupId => tab.group
export const tabsInGroup = (tabs: AgentChatTab[], group: AgentChatGroupId): AgentChatTab[] => tabs.filter((tab) => tab.group === group)
export const orderTabs = (tabs: AgentChatTab[]) => orderPinnedTabs(tabs, (tab) => AGENT_CHAT_GROUP_IDS.indexOf(tab.group))

function trimTabs(tabs: AgentChatTab[]): AgentChatTab[] {
  const out = [...tabs]
  while (out.filter((tab) => tab.kind !== 'subagent').length > MAX_AGENT_CHAT_TABS) {
    const index = out.findIndex((tab, pos) => tab.kind !== 'subagent' && !tab.pinned && pos < out.length - 1)
    if (index === -1) break
    out.splice(index, 1)
  }
  return out
}

export function appendTab(tabs: AgentChatTab[], next: AgentChatTab): { tabs: AgentChatTab[]; activeId: string } {
  const nextKey = tabDedupeKey(next)
  const existing = nextKey ? tabs.find((tab) => tabDedupeKey(tab) === nextKey) : undefined
  if (existing) {
    const updated = existing.kind === 'files' && next.kind === 'files' && next.selectedPath
      ? tabs.map((tab) => (tab.id === existing.id ? { ...tab, selectedPath: next.selectedPath } : tab))
      : existing.kind === 'subagent' && next.kind === 'subagent'
        ? orderTabs(tabs.map((tab) => (tab.id === existing.id ? { ...next, id: existing.id } : tab)))
        : tabs
    return { tabs: updated, activeId: existing.id }
  }
  return { tabs: orderTabs(trimTabs(dedupeTabs([...tabs, next]))), activeId: next.id }
}

export function moveTab(tabs: AgentChatTab[], sourceId: string, group: AgentChatGroupId, beforeId: string | null): AgentChatTab[] {
  const source = tabs.find((tab) => tab.id === sourceId)
  if (!source || sourceId === beforeId) return tabs
  const moved: AgentChatTab = { ...source, group }
  const rest = tabs.filter((tab) => tab.id !== sourceId)
  const index = beforeId ? rest.findIndex((tab) => tab.id === beforeId) : -1
  return orderTabs(index === -1 ? [...rest, moved] : [...rest.slice(0, index), moved, ...rest.slice(index)])
}

export const setTabPinned = (tabs: AgentChatTab[], tabId: string, pinned: boolean): AgentChatTab[] =>
  orderTabs(tabs.map((tab) => (tab.kind !== 'subagent' && tab.id === tabId ? { ...tab, pinned: pinned || undefined } : tab)))

export const setTabTitle = (tabs: AgentChatTab[], tabId: string, title: string): AgentChatTab[] =>
  tabs.map((tab) => (tab.kind !== 'subagent' && tab.id === tabId ? { ...tab, customTitle: title.trim() || undefined } : tab))

export const setTerminalTabTitle = (tabs: AgentChatTab[], tabId: string, title: string): AgentChatTab[] =>
  tabs.map((tab) => (tab.id === tabId && tab.kind === 'terminal' && tab.title !== title ? { ...tab, title } : tab))

export function otherTabIds(tabs: AgentChatTab[], tabId: string): string[] {
  const anchor = tabs.find((tab) => tab.id === tabId)
  return anchor ? tabsInGroup(tabs, anchor.group).filter((tab) => tab.id !== tabId && !tab.pinned).map((tab) => tab.id) : []
}

export function tabIdsAfter(tabs: AgentChatTab[], tabId: string): string[] {
  const anchor = tabs.find((tab) => tab.id === tabId)
  if (!anchor) return []
  const group = tabsInGroup(tabs, anchor.group)
  const index = group.findIndex((tab) => tab.id === tabId)
  return index === -1 ? [] : group.slice(index + 1).filter((tab) => !tab.pinned).map((tab) => tab.id)
}

export const nextActiveTabId = (tabs: AgentChatTab[], closedId: string, activeId: string | null): string | null =>
  nextActiveAfterClose(tabs, closedId, activeId, (tab) => tab.id)

let tabSequence = 0
export const createTabId = (kind: AgentChatTab['kind']): string => `${kind}-${Date.now().toString(36)}-${(++tabSequence).toString(36)}`

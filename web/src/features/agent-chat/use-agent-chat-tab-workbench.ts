import { useCallback, type Dispatch, type SetStateAction } from 'react'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import {
  appendTab,
  emptyProjectTabState,
  moveTab,
  nextActiveTabId,
  setTabPinned,
  setTabTitle,
  tabGroup,
  tabsInGroup,
  type AgentChatProjectTabState,
  type AgentChatWorkbenchState,
} from './tab-state'
import { AGENT_CHAT_GROUP_IDS, type AgentChatGroupId, type AgentChatTab } from './types'

interface AgentChatTabWorkbenchOptions {
  workbenchRef: { current: AgentChatWorkbenchState }
  setWorkbench: Dispatch<SetStateAction<AgentChatWorkbenchState>>
  setMountedTabKeys: Dispatch<SetStateAction<ReadonlySet<string>>>
  flushTabDrafts: (keys?: ReadonlySet<string>) => Promise<boolean>
  tabFlushHandlersRef: { current: Map<string, EditorFlushHandler> }
  markTerminalTabsClosing: (tabs: AgentChatTab[]) => void
}

export const mountedAgentChatTabKey = (projectID: string, tabID: string) => `${projectID}\u0000${tabID}`

/** Owns generic tab mutations independently from the project/content rendered inside a tab. */
export function useAgentChatTabWorkbench({
  workbenchRef, setWorkbench, setMountedTabKeys, flushTabDrafts, tabFlushHandlersRef, markTerminalTabsClosing,
}: AgentChatTabWorkbenchOptions) {
  const updateProject = useCallback((
    projectID: string,
    updater: (state: AgentChatProjectTabState) => AgentChatProjectTabState | null,
    options?: { activate?: boolean; create?: boolean },
  ) => {
    setWorkbench((current) => {
      const existing = current.projects[projectID]
      if (!existing && !options?.create) return current
      const state = existing ?? emptyProjectTabState()
      const next = updater(state)
      if (!next || (next === state && (!options?.activate || current.activeProjectId === projectID))) return current
      return {
        activeProjectId: options?.activate ? projectID : current.activeProjectId,
        projects: { ...current.projects, [projectID]: next },
      }
    })
  }, [setWorkbench])

  const openTab = useCallback((tab: AgentChatTab) => {
    const mountedID = appendTab((workbenchRef.current.projects[tab.projectId] ?? emptyProjectTabState()).tabs, tab).activeId
    updateProject(tab.projectId, (state) => {
      const appended = appendTab(state.tabs, tab)
      const opened = appended.tabs.find((item) => item.id === appended.activeId)
      const group = opened ? tabGroup(opened) : tabGroup(tab)
      const previous = state.tabs.find((item) => item.id === appended.activeId)
      const prevGroup = previous ? tabGroup(previous) : group
      const activeTabIds = { ...state.activeTabIds, [group]: appended.activeId }
      if (prevGroup !== group && activeTabIds[prevGroup] === appended.activeId) {
        activeTabIds[prevGroup] = nextActiveTabId(tabsInGroup(state.tabs, prevGroup), appended.activeId, appended.activeId)
      }
      return { ...state, tabs: appended.tabs, activeTabIds, focusedGroup: group, secondaryVisible: group === 'secondary' || state.secondaryVisible }
    }, { activate: true, create: true })
    setMountedTabKeys((current) => new Set(current).add(mountedAgentChatTabKey(tab.projectId, mountedID)))
  }, [setMountedTabKeys, updateProject, workbenchRef])

  const closeTabs = useCallback(async (projectID: string, tabIDs: string[]): Promise<boolean> => {
    if (tabIDs.length === 0) return true
    const closing = new Set(tabIDs)
    for (const tab of workbenchRef.current.projects[projectID]?.tabs ?? []) {
      if (tab.kind === 'subagent' && closing.has(tab.parentTabId)) closing.add(tab.id)
    }
    const closingKeys = new Set([...closing].map((id) => mountedAgentChatTabKey(projectID, id)))
    if (!(await flushTabDrafts(closingKeys))) return false
    const doomed = workbenchRef.current.projects[projectID]?.tabs.filter((tab) => closing.has(tab.id)) ?? []
    if (doomed.length === 0) return true
    markTerminalTabsClosing(doomed)

    updateProject(projectID, (state) => {
      const activeTabIds = { ...state.activeTabIds }
      for (const group of AGENT_CHAT_GROUP_IDS) {
        const activeID = activeTabIds[group]
        if (!activeID || !closing.has(activeID)) continue
        activeTabIds[group] = nextActiveTabId(tabsInGroup(state.tabs, group).filter((tab) => tab.id === activeID || !closing.has(tab.id)), activeID, activeID)
      }
      const tabs = state.tabs.filter((tab) => !closing.has(tab.id))
      const secondaryVisible = state.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0
      return { ...state, tabs, activeTabIds, focusedGroup: secondaryVisible ? state.focusedGroup : 'primary', secondaryVisible }
    })
    closingKeys.forEach((key) => tabFlushHandlersRef.current.delete(key))
    setMountedTabKeys((current) => new Set([...current].filter((key) => !closingKeys.has(key))))
    return true
  }, [flushTabDrafts, markTerminalTabsClosing, setMountedTabKeys, tabFlushHandlersRef, updateProject, workbenchRef])

  const activateTab = useCallback((projectID: string, group: AgentChatGroupId, tabID: string) => {
    updateProject(projectID, (state) => ({
      ...state,
      activeTabIds: { ...state.activeTabIds, [group]: tabID },
      focusedGroup: group,
      secondaryVisible: group === 'secondary' || state.secondaryVisible,
    }), { activate: true, create: true })
    setMountedTabKeys((current) => new Set(current).add(mountedAgentChatTabKey(projectID, tabID)))
  }, [setMountedTabKeys, updateProject])

  const focusGroup = useCallback((projectID: string, group: AgentChatGroupId) => {
    updateProject(projectID, (state) => (state.focusedGroup === group ? state : { ...state, focusedGroup: group }), { activate: true, create: true })
  }, [updateProject])

  const showSecondaryPane = useCallback((projectID: string) => {
    updateProject(projectID, (state) => (state.secondaryVisible || tabsInGroup(state.tabs, 'secondary').length === 0 ? null : { ...state, secondaryVisible: true }))
  }, [updateProject])

  const hideSecondaryPane = useCallback((projectID: string) => {
    updateProject(projectID, (state) => (!state.secondaryVisible ? null : { ...state, secondaryVisible: false, focusedGroup: 'primary' }))
  }, [updateProject])

  const renameTab = useCallback((projectID: string, tabID: string, title: string) => {
    updateProject(projectID, (state) => ({ ...state, tabs: setTabTitle(state.tabs, tabID, title) }))
  }, [updateProject])

  const togglePinTab = useCallback((projectID: string, tabID: string) => {
    updateProject(projectID, (state) => ({ ...state, tabs: setTabPinned(state.tabs, tabID, !state.tabs.find((tab) => tab.id === tabID)?.pinned) }))
  }, [updateProject])

  const relocateTab = useCallback((projectID: string, sourceID: string, group: AgentChatGroupId, beforeID: string | null) => {
    updateProject(projectID, (state) => {
      const source = state.tabs.find((tab) => tab.id === sourceID)
      if (!source) return null
      const from = tabGroup(source)
      const tabs = moveTab(state.tabs, sourceID, group, beforeID)
      return {
        ...state,
        tabs,
        focusedGroup: group,
        secondaryVisible: group === 'secondary' || (state.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0),
        activeTabIds: from === group ? state.activeTabIds : {
          ...state.activeTabIds,
          [from]: state.activeTabIds[from] === sourceID ? nextActiveTabId(tabsInGroup(state.tabs, from), sourceID, sourceID) : state.activeTabIds[from],
          [group]: sourceID,
        },
      }
    })
  }, [updateProject])

  return { activateTab, closeTabs, focusGroup, hideSecondaryPane, openTab, relocateTab, renameTab, showSecondaryPane, togglePinTab }
}

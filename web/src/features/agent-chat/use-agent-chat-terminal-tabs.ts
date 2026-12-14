import { useCallback, useEffect, useState, type Dispatch, type SetStateAction } from 'react'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import type { AgentChatProject } from './api'
import { createTabId, setTerminalTabTitle, type AgentChatWorkbenchState } from './tab-state'
import { getTerminalRuntimeStatus } from './terminal/api'
import type { AgentChatTerminalStatus } from './terminal/TerminalTabView'
import type { AgentChatGroupId, AgentChatTab, TerminalCommandProfile, TerminalProfileId } from './types'

/** Owns terminal-tab presentation state and the settings-backed command catalog. */
export function useAgentChatTerminalTabs({ setWorkbench, openTab }: {
  setWorkbench: Dispatch<SetStateAction<AgentChatWorkbenchState>>
  openTab: (tab: AgentChatTab) => void
}) {
  const [statuses, setStatuses] = useState<ReadonlyMap<string, AgentChatTerminalStatus>>(() => new Map())
  const [commands, setCommands] = useState<TerminalCommandProfile[]>([])

  const refreshCommands = useCallback(async () => {
    try { setCommands((await getTerminalRuntimeStatus()).commands ?? []) }
    catch (error) { console.warn('[useAgentChatTerminalTabs] loading terminal commands failed', { error }) }
  }, [])

  useEffect(() => {
    void refreshCommands()
    return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, () => { void refreshCommands() })
  }, [refreshCommands])

  const openTerminal = useCallback((project: AgentChatProject, group: AgentChatGroupId, profileId: TerminalProfileId, profileName?: string) => {
    openTab({
      kind: 'terminal', id: createTabId('terminal'), projectId: project.id, workspace: project.path,
      group, profileId, profileName, title: profileId === 'shell' ? '' : profileName || profileId,
    })
  }, [openTab])

  const updateTitle = useCallback((projectID: string, tabID: string, title: string) => {
    setWorkbench((cur) => {
      const state = cur.projects[projectID]
      if (!state) return cur
      const tabs = setTerminalTabTitle(state.tabs, tabID, title)
      return tabs.every((t, i) => t === state.tabs[i]) ? cur : { ...cur, projects: { ...cur.projects, [projectID]: { ...state, tabs } } }
    })
  }, [setWorkbench])

  const handleStatusChange = useCallback((tabID: string, status: AgentChatTerminalStatus | null) => {
    setStatuses((cur) => {
      if ((status === null && !cur.has(tabID)) || (status !== null && cur.get(tabID) === status)) return cur
      const next = new Map(cur)
      if (status === null) next.delete(tabID); else next.set(tabID, status)
      return next
    })
  }, [])

  return { commands, statuses, openTerminal, updateTitle, handleStatusChange }
}

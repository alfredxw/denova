import { useCallback, useEffect, useRef, type Dispatch, type SetStateAction } from 'react'
import type { AgentChatTab } from '../types'
import { readStoredWorkbenchState, type AgentChatWorkbenchState } from '../tab-state'
import { closeTerminalSession, getTerminalRuntimeStatus, type TerminalSessionInfo } from './api'

function terminalTabSessions(workbench: AgentChatWorkbenchState): Map<string, string | undefined> {
  const sessions = new Map<string, string | undefined>()
  for (const state of Object.values(workbench.projects)) {
    for (const tab of state.tabs) if (tab.kind === 'terminal') sessions.set(tab.id, tab.terminalSessionId)
  }
  return sessions
}

/** Keeps backend PTY processes aligned with persisted workbench tabs. */
export function useTerminalSessionLifecycle(
  workbench: AgentChatWorkbenchState,
  projectsLoading: boolean,
  setWorkbench: Dispatch<SetStateAction<AgentChatWorkbenchState>>,
) {
  const workbenchRef = useRef(workbench); workbenchRef.current = workbench
  const viewMountedRef = useRef(false)
  const closedTabIdsRef = useRef(new Set<string>())
  const previousSessionsRef = useRef(new Map<string, string | undefined>())
  const releasingIdsRef = useRef(new Set<string>())
  const reconciledRef = useRef(false)

  const releaseSession = useCallback((sessionId: string, context: Record<string, unknown>) => {
    if (releasingIdsRef.current.has(sessionId)) return
    releasingIdsRef.current.add(sessionId)
    void closeTerminalSession(sessionId)
      .catch((error) => console.warn('[useTerminalSessionLifecycle] releasing session failed', { ...context, sessionId, error }))
      .finally(() => { releasingIdsRef.current.delete(sessionId) })
  }, [])

  useEffect(() => { viewMountedRef.current = true; return () => { viewMountedRef.current = false } }, [])

  useEffect(() => {
    const current = terminalTabSessions(workbench)
    for (const [tabId, sessionId] of previousSessionsRef.current) {
      if (current.has(tabId)) continue
      closedTabIdsRef.current.add(tabId)
      if (sessionId) releaseSession(sessionId, { tabId, reason: 'owner_removed' })
    }
    previousSessionsRef.current = current
  }, [releaseSession, workbench])

  useEffect(() => {
    if (projectsLoading || reconciledRef.current) return
    reconciledRef.current = true
    void getTerminalRuntimeStatus()
      .then((runtime) => {
        const tabs = terminalTabSessions(readStoredWorkbenchState())
        const owned = new Set([...tabs.values()].filter((id): id is string => Boolean(id)))
        const orphaned = runtime.sessions.filter((s) => s.attached === 0 && !owned.has(s.id) && !tabs.has(s.owner_tab_id))
        if (orphaned.length > 0) console.info('[useTerminalSessionLifecycle] releasing orphaned sessions', { count: orphaned.length, sessionIds: orphaned.map((s) => s.id) })
        for (const s of orphaned) releaseSession(s.id, { ownerTabId: s.owner_tab_id, reason: 'startup_reconciliation' })
      })
      .catch((error) => console.warn('[useTerminalSessionLifecycle] reconciliation failed', { error }))
  }, [projectsLoading, releaseSession])

  const markTerminalTabsClosing = useCallback((tabs: readonly AgentChatTab[]) => {
    for (const tab of tabs) {
      if (tab.kind !== 'terminal') continue
      closedTabIdsRef.current.add(tab.id)
      if (tab.terminalSessionId) releaseSession(tab.terminalSessionId, { tabId: tab.id, reason: 'tab_closed' })
    }
  }, [releaseSession])

  const bindTerminalSession = useCallback((projectID: string, tabId: string, session: TerminalSessionInfo): boolean => {
    const owned = !closedTabIdsRef.current.has(tabId) && workbenchRef.current.projects[projectID]?.tabs.some((t) => t.kind === 'terminal' && t.id === tabId)
    if (!owned) return false
    if (!viewMountedRef.current) return true
    setWorkbench((cur) => {
      const state = cur.projects[projectID]
      if (!state) return cur
      return {
        ...cur,
        projects: {
          ...cur.projects,
          [projectID]: {
            ...state,
            tabs: state.tabs.map((t) => (t.id === tabId && t.kind === 'terminal' ? { ...t, terminalSessionId: session.id, title: t.title || session.title } : t)),
          },
        },
      }
    })
    return true
  }, [setWorkbench])

  return { bindTerminalSession, markTerminalTabsClosing }
}

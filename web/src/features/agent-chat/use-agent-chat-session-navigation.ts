import { useCallback, useEffect, useRef, useState } from 'react'
import type { AgentChatProject, AgentChatSession } from './api'
import type { AgentChatPendingAction } from './AgentChatConversationTab'
import { AGENT_CHAT_SESSION_NAVIGATION_EVENT, completeAgentChatSessionNavigation, pendingAgentChatSessionNavigation, type AgentChatSessionNavigationTarget } from './session-navigation'
import { agentChatSessionBindingKey } from './sidebar-activity'

/** Consumes cross-page conversation navigation and exposes a per-session sync signal. */
export function useAgentChatSessionNavigation({ refreshProjects, openOrActivateSession, onOpenFile }: {
  refreshProjects: () => Promise<AgentChatProject[] | null>
  openOrActivateSession: (project: AgentChatProject, session: AgentChatSession) => void
  onOpenFile?: (project: AgentChatProject, path: string) => void
}) {
  const [syncSignals, setSyncSignals] = useState<ReadonlyMap<string, number>>(() => new Map())
  const [pendingActions, setPendingActions] = useState<ReadonlyMap<string, AgentChatPendingAction>>(() => new Map())
  const openSessionRef = useRef(openOrActivateSession); openSessionRef.current = openOrActivateSession
  const openFileRef = useRef(onOpenFile); openFileRef.current = onOpenFile

  const consumePendingAction = useCallback((key: string) => {
    setPendingActions((cur) => { const next = new Map(cur); next.delete(key); return next })
  }, [])

  useEffect(() => {
    let cancelled = false
    const openTarget = async (target: AgentChatSessionNavigationTarget | null) => {
      if (!target?.projectId || !target.sessionId) return
      const snapshot = await refreshProjects()
      if (cancelled || !snapshot || pendingAgentChatSessionNavigation() !== target) return
      const project = snapshot.find((c) => c.id === target.projectId)
      const session = project?.sessions.find((c) => c.id === target.sessionId)
      if (!project || !session) { console.warn('[useAgentChatSessionNavigation] requested conversation missing', target); return }
      openSessionRef.current(project, session)
      const key = agentChatSessionBindingKey(project.id, session.id)
      const message = target.initialInstruction?.trim()
      if (message) setPendingActions((cur) => new Map(cur).set(key, { id: session.id, message, displayMessage: message }))
      if (target.sourcePath) openFileRef.current?.(project, target.sourcePath)
      setSyncSignals((cur) => new Map(cur).set(key, (cur.get(key) ?? 0) + 1))
      completeAgentChatSessionNavigation(target)
    }
    const receive = () => { void openTarget(pendingAgentChatSessionNavigation()) }
    window.addEventListener(AGENT_CHAT_SESSION_NAVIGATION_EVENT, receive)
    receive()
    return () => { cancelled = true; window.removeEventListener(AGENT_CHAT_SESSION_NAVIGATION_EVENT, receive) }
  }, [refreshProjects])

  return { syncSignals, pendingActions, consumePendingAction }
}

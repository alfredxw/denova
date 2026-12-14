import { useCallback, useRef, useState } from 'react'
import { reconcileTimelineItems, type AgentUIMessage } from '@/lib/agent-ui'
import type { SessionSummary } from '@/lib/api'
import type { AgentChatClient } from './agent-chat-client'
import { filterInternalPlanUIMessages } from './agent-chat-state'

/** Owns session history loading, request ordering guarantees, and earlier-page pagination. */
export function useWritingAgentHistory({ setMessages, client, transportStreaming = false }: {
  setMessages: (messages: AgentUIMessage[] | ((messages: AgentUIMessage[]) => AgentUIMessage[])) => void
  client: AgentChatClient
  transportStreaming?: boolean
}) {
  const transportStreamingRef = useRef(transportStreaming); transportStreamingRef.current = transportStreaming
  const fixedSessionId = client.fixedSessionId || ''
  const [sessions, setSessions] = useState<SessionSummary[]>([])
  const [activeSessionId, setActiveSessionId] = useState(fixedSessionId)
  const [hasEarlierMessages, setHasEarlierMessages] = useState(false)
  const [isLoadingEarlierHistory, setIsLoadingEarlierHistory] = useState(false)
  const gens = useRef({ history: 0, sessions: 0, earlier: 0, earlierLoading: false })
  const pageRef = useRef<{ sessionId?: string; nextBefore: string; hasMore: boolean }>({ nextBefore: '0', hasMore: false })

  const loadSessions = useCallback(async () => {
    const gen = ++gens.current.sessions
    try {
      const list = await client.getSessions()
      if (gen !== gens.current.sessions) return list
      setSessions(list)
      setActiveSessionId(fixedSessionId || list.find((item) => item.active)?.id || list[0]?.id || '')
      return list
    } catch (error) {
      console.error('Failed to load the conversation list', error)
      return []
    }
  }, [client, fixedSessionId])

  const loadHistoryPage = useCallback(async (sessionId: string | undefined, mode: 'when-idle' | 'authoritative') => {
    if (mode === 'when-idle' && transportStreamingRef.current) return
    const gen = ++gens.current.history
    gens.current.earlier += 1
    gens.current.earlierLoading = false
    setIsLoadingEarlierHistory(false)
    const targetSessionId = fixedSessionId || sessionId
    const page = await client.getMessagesPage(targetSessionId || undefined)
    if (mode === 'when-idle' && transportStreamingRef.current) return
    if (gen !== gens.current.history) {
      if (mode === 'when-idle') return
      throw new Error('Writing history reload was superseded before it could become authoritative')
    }
    pageRef.current = { sessionId: targetSessionId || undefined, nextBefore: page.nextBefore, hasMore: page.hasMore }
    setHasEarlierMessages(page.hasMore)
    setMessages(filterInternalPlanUIMessages(page.messages))
  }, [client, fixedSessionId, setMessages])

  const loadHistoryAuthoritative = useCallback((sessionId?: string) => loadHistoryPage(sessionId, 'authoritative'), [loadHistoryPage])
  const loadHistory = useCallback(async (sessionId?: string) => {
    try { await loadHistoryPage(sessionId, 'when-idle') } catch (error) { console.error('Failed to load conversation history', error) }
  }, [loadHistoryPage])

  const loadEarlierHistory = useCallback(async () => {
    const cur = pageRef.current
    if (!cur.hasMore || gens.current.earlierLoading) return
    const historyGen = gens.current.history
    const reqID = ++gens.current.earlier
    gens.current.earlierLoading = true
    setIsLoadingEarlierHistory(true)
    try {
      const page = await client.getMessagesPage(cur.sessionId, { before: cur.nextBefore })
      if (historyGen !== gens.current.history || reqID !== gens.current.earlier) return
      pageRef.current = { ...cur, nextBefore: page.nextBefore, hasMore: page.hasMore }
      setHasEarlierMessages(page.hasMore)
      const earlier = filterInternalPlanUIMessages(page.messages)
      setMessages((messages) => reconcileTimelineItems([...earlier, ...messages]))
    } catch (error) {
      if (historyGen === gens.current.history && reqID === gens.current.earlier) console.error('Failed to load earlier conversation history', error)
    } finally {
      if (reqID === gens.current.earlier) { gens.current.earlierLoading = false; setIsLoadingEarlierHistory(false) }
    }
  }, [client, setMessages])

  return { activeSessionId, hasEarlierMessages, isLoadingEarlierHistory, loadEarlierHistory, loadHistory, loadHistoryAuthoritative, loadSessions, sessions, setActiveSessionId }
}

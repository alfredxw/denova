import { useMemo, useRef } from 'react'
import type { AgentAskInteraction, InteractiveImage, InteractiveImageError, InteractiveImageStatus } from '@/lib/api'
import { selectAgentTokenUsageRecords, type AgentTokenUsageRecord } from '@/lib/agent-message-view'
import { reconcileTimelineItems, type AgentMessageMetadata, type AgentUIMessage } from '@/lib/agent-ui'
import { agentMessageDisplayText, agentMessageHasDataPart, createAgentDataMessage, createAgentReasoningMessage, createAgentTextMessage, createAgentToolMessage } from '@/lib/agent-ui-message'
import type { Snapshot, TokenUsageEvent, TurnDisplayEvent, TurnEvent } from '../../types'
import { sanitizeStoredNarrative } from '../../story-helpers'
import type { TurnNavigationItem } from '../TurnNavigator'

const normalizeContent = (v: string) => v.replace(/\r\n/g, '\n').trim()
function parseJSON(raw?: string): Record<string, unknown> | null {
  if (!raw) return null
  try { const p = JSON.parse(raw); return p && typeof p === 'object' ? p as Record<string, unknown> : null } catch { return null }
}
const readImage = (raw?: string) => { const r = parseJSON(raw); return r?.schema === 'interactive_image.v1' && typeof r.image_path === 'string' && r.image_path ? r as unknown as InteractiveImage : undefined }
const readImageErr = (raw?: string): InteractiveImageError | undefined => {
  const r = parseJSON(raw)
  if (r?.schema !== 'interactive_image_error.v1') return undefined
  const message = typeof r.message === 'string' && r.message.trim()
    ? r.message
    : typeof r.error === 'string' && r.error.trim()
      ? r.error
      : undefined
  return { ...(r as unknown as InteractiveImageError), ...(message ? { message } : {}) }
}

interface TurnProjectionCacheEntry {
  optimistic: InteractiveImage[] | undefined
  isGeneratingImage: boolean
  ephemeralImageError: InteractiveImageError | undefined
  userKey: string | undefined
  assistantKey: string | undefined
  messages: AgentUIMessage[]
}

const turnProjectionCache = new WeakMap<TurnEvent, TurnProjectionCacheEntry>()
const turnNavItemCache = new WeakMap<TurnEvent, TurnNavigationItem>()
const pendingEventMessageCache = new WeakMap<TurnDisplayEvent, AgentUIMessage>()

const displayMeta = (e: TurnDisplayEvent): AgentMessageMetadata => ({
  created_at: e.created_at, run_id: e.run_id, agent_cycle: e.agent_cycle, display_segment_id: e.id,
  agent_kind: e.agent_kind, agent_name: e.agent_name, root_agent_name: e.root_agent_name, run_path: e.run_path,
  subagent: e.subagent, subagent_session_id: e.subagent_session_id, subagent_type: e.subagent_type,
  parent_call_id: e.parent_call_id, tool_presentation: e.tool_presentation,
})

function projectTurn(
  turn: TurnEvent,
  optimistic: InteractiveImage[] | undefined,
  isGeneratingImage: boolean,
  ephemeralImageError: InteractiveImageError | undefined,
  renderKeyFor: (id: string, role: 'user' | 'assistant') => string | undefined,
) {
  const userKey = renderKeyFor(turn.id, 'user')
  const assistantKey = renderKeyFor(turn.id, 'assistant')
  const cached = turnProjectionCache.get(turn)
  if (
    cached && cached.optimistic === optimistic && cached.isGeneratingImage === isGeneratingImage
    && cached.ephemeralImageError === ephemeralImageError && cached.userKey === userKey && cached.assistantKey === assistantKey
  ) {
    return cached.messages
  }

  const messages: AgentUIMessage[] = turn.user_context_only ? [] : [createAgentTextMessage({
    id: userKey || `${turn.id}-user`, role: 'user', text: turn.user,
    metadata: { display_role: 'user', created_at: turn.ts, turn_id: turn.id, navigation_turn_id: turn.id, ...(turn.attachments?.length ? { attachments: turn.attachments } : {}) },
  })]
  const events = (turn.display_events || []).filter((e) => e.status !== 'discarded')
  const toolResults = new Map(events.filter((e) => e.role === 'tool_result' && e.id).map((e) => [e.id, e]))
  if (!events.some((e) => e.role === 'thinking') && turn.thinking?.trim()) {
    messages.push(createAgentReasoningMessage({ id: `${turn.id}-thinking`, text: turn.thinking, metadata: { display_role: 'thinking', navigation_turn_id: turn.id, execution_details_deferred: Boolean(turn.execution_cursor) } }))
  }

  const deferredImages: TurnDisplayEvent[] = [], before: AgentUIMessage[] = [], after: AgentUIMessage[] = []
  let anchored = false
  events.forEach((e, i) => {
    if (e.role === 'narrative') { anchored = true; return }
    const dst = anchored ? after : before
    const metadata = { ...displayMeta(e), navigation_turn_id: turn.id, execution_details_deferred: Boolean(turn.execution_cursor) }
    if (e.role === 'todo_updated') dst.push(createAgentDataMessage({ id: e.id || `${turn.id}-todo-${i}`, type: 'agent-todo', data: JSON.parse(e.content || '{}'), metadata }))
    else if (e.role === 'context_compaction') dst.push(createAgentDataMessage({ id: e.id || `${turn.id}-compaction-${i}`, type: 'agent-context-compaction', data: { ...e, status: e.status || 'success' }, metadata }))
    else if (e.role === 'thinking') dst.push(createAgentReasoningMessage({ id: e.id || `${turn.id}-thinking-${i}`, text: e.content || '', metadata: { ...metadata, display_role: 'thinking' } }))
    else if (e.role === 'assistant') dst.push(createAgentTextMessage({ id: e.id || `${turn.id}-subagent-${i}`, role: 'assistant', text: e.content || '', metadata: { ...metadata, display_role: 'assistant' } }))
    else if (e.role === 'tool_call') {
      const res = toolResults.get(e.id), status = res?.status || e.status || 'success', output = res?.result ?? res?.content ?? e.result
      if (e.tool_presentation?.result === 'interactive_media') { deferredImages.push({ ...e, status, result: output }); return }
      dst.push(createAgentToolMessage({
        id: e.id || `${turn.id}-tool-${i}`, name: e.name || e.content || 'unknown_tool',
        state: status === 'error' ? 'output-error' : status === 'success' ? 'output-available' : 'input-available',
        input: e.args || '', output: status === 'error' ? undefined : output || undefined, errorText: status === 'error' ? output || '' : undefined,
        metadata: { ...metadata, display_role: 'tool_call' },
      }))
    }
  })

  const assistantId = assistantKey || `${turn.id}-assistant`
  const images: InteractiveImage[] = []
  for (const img of [...deferredImages.map((e) => readImage(e.result)).filter((i): i is InteractiveImage => Boolean(i)), ...(optimistic || [])]) {
    if (img.image_path && !images.some((cur) => cur.image_path === img.image_path)) images.push(img)
  }
  const persistedImageError = [...deferredImages].reverse().map((e) => readImageErr(e.result)).find(Boolean)
  const imageError = isGeneratingImage ? undefined : (ephemeralImageError || persistedImageError)
  // Ignore orphaned persisted "running" statuses left by legacy journals; live
  // in-flight progress is driven solely by the current session's generatingTurnId.
  const imageStatus: InteractiveImageStatus | undefined = isGeneratingImage
    ? 'running'
    : images.length
      ? 'success'
      : imageError
        ? 'error'
        : undefined
  const meta: AgentMessageMetadata = {
    display_role: 'assistant', created_at: turn.ts, turn_id: turn.id, navigation_turn_id: turn.id,
    run_id: turn.run_id, agent_kind: turn.agent_kind, turn_versions: turn.versions, turn_version_index: turn.version_idx, display_phase: 'final',
  }
  messages.push(...before, createAgentTextMessage({ id: assistantId, role: 'assistant', text: sanitizeStoredNarrative(turn.narrative), metadata: meta }))
  if (images.length || imageError || imageStatus) {
    messages.push({
      id: `${assistantId}:interactive-image`, kind: 'interactive_image', status: imageStatus,
      metadata: { ...meta, tool_presentation: { call: 'interactive_media', result: 'interactive_media' } },
      data: { id: assistantId, role: 'assistant', interactive_image: images[images.length - 1], interactive_images: images.length ? images : undefined, interactive_image_error: imageError, interactive_image_status: imageStatus },
    })
  }
  messages.push(...after)
  turnProjectionCache.set(turn, { optimistic, isGeneratingImage, ephemeralImageError, userKey, assistantKey, messages })
  return messages
}

function projectTurnNavItem(turn: TurnEvent): TurnNavigationItem {
  const cached = turnNavItemCache.get(turn)
  if (cached) return cached
  const item: TurnNavigationItem = { anchorId: turn.id, user: turn.user, narrative: sanitizeStoredNarrative(turn.narrative), contextOnly: turn.user_context_only }
  turnNavItemCache.set(turn, item)
  return item
}

function projectPendingEvent(e: TurnDisplayEvent, index: number): AgentUIMessage {
  const cached = pendingEventMessageCache.get(e)
  if (cached) return cached
  const msg = createAgentDataMessage({
    id: e.id || `pending-${e.role}-${index}`,
    type: e.role === 'todo_updated' ? 'agent-todo' : 'agent-context-compaction',
    data: e.role === 'todo_updated' ? (parseJSON(e.content) ?? {}) : { ...e, status: e.status || 'success' },
    metadata: displayMeta(e),
  })
  pendingEventMessageCache.set(e, msg)
  return msg
}

/** Projects persisted turns and ephemeral display events into the shared UI message protocol. */
export function useStoryStageMessages({
  pendingAsk, snapshot, rewindTurnId, liveMessages, streaming, stageKey, liveTurnNavigationAnchorId, optimisticInteractiveImages, generatingInteractiveImageTurnId, interactiveImageErrors, belongsToStage, renderKeyFor,
}: {
  pendingAsk?: AgentAskInteraction; snapshot: Snapshot | null; rewindTurnId?: string; liveMessages: AgentUIMessage[]
  streaming: boolean; stageKey: string; liveTurnNavigationAnchorId: string
  optimisticInteractiveImages: Record<string, InteractiveImage[]>
  generatingInteractiveImageTurnId?: string | null
  interactiveImageErrors?: Record<string, InteractiveImageError>
  belongsToStage: (stageKey: string) => boolean; renderKeyFor: (turnId: string, role: 'user' | 'assistant') => string | undefined
}) {
  const storyPathTurns = useMemo(() => {
    const turns = snapshot?.turns || [], idx = rewindTurnId ? turns.findIndex((t) => t.id === rewindTurnId) : -1
    return idx >= 0 ? turns.slice(0, idx) : turns
  }, [rewindTurnId, snapshot?.turns])

  const latestLiveTurn = useMemo(() => {
    if (!liveMessages.length) return null
    const userMsg = liveMessages.find((m) => m.kind === 'user')
    const user = userMsg ? agentMessageDisplayText(userMsg) : ''
    const narrative = liveMessages.filter((m) => m.kind === 'assistant' && !m.metadata?.subagent).map(agentMessageDisplayText).join('')
    return user || narrative ? { user, narrative } : null
  }, [liveMessages])

  const hasPersistedLiveTurn = useMemo(() => {
    const last = snapshot?.turns?.[snapshot.turns.length - 1]
    return Boolean(last && latestLiveTurn && belongsToStage(stageKey) && normalizeContent(last.user) === normalizeContent(latestLiveTurn.user) && normalizeContent(last.narrative) === normalizeContent(latestLiveTurn.narrative))
  }, [belongsToStage, latestLiveTurn, snapshot?.turns, stageKey])

  // Project persisted turns independently from streaming liveMessages so historical message references stay stable.
  const persistedTurnMessages = useMemo(
    () => storyPathTurns.flatMap((turn) => projectTurn(
      turn,
      optimisticInteractiveImages[turn.id],
      Boolean(generatingInteractiveImageTurnId && generatingInteractiveImageTurnId === turn.id),
      interactiveImageErrors?.[turn.id],
      renderKeyFor,
    )),
    [generatingInteractiveImageTurnId, interactiveImageErrors, optimisticInteractiveImages, renderKeyFor, storyPathTurns],
  )

  const persistedNavItems = useMemo<TurnNavigationItem[]>(
    () => storyPathTurns.map(projectTurnNavItem),
    [storyPathTurns],
  )

  const persistedTokenUsage = useMemo<AgentUIMessage[]>(
    () => (snapshot?.token_usage_events || []).map((e: TokenUsageEvent, i) => {
      const id = e.run_id || e.id || `token-usage-${i + 1}`
      return { id, kind: 'token_usage', metadata: { run_id: e.run_id || undefined, agent_kind: e.agent_kind || undefined, created_at: e.created_at }, data: { ...e, id, role: 'token_usage' } }
    }),
    [snapshot?.token_usage_events],
  )

  const agentMessages = useMemo(() => {
    const pendingEvents = snapshot?.pending_display_events || []
    const liveWithoutUsage = hasPersistedLiveTurn ? [] : liveMessages.filter((m) => !agentMessageHasDataPart(m, 'agent-token-usage'))
    if (!pendingEvents.length && !liveWithoutUsage.length && !pendingAsk) return persistedTurnMessages
    const liveIds = pendingEvents.length ? new Set(liveMessages.map((m) => m.id)) : null
    return reconcileTimelineItems([
      ...persistedTurnMessages,
      ...pendingEvents.filter((e) => !e.id || !liveIds?.has(e.id)).map(projectPendingEvent),
      ...liveWithoutUsage,
      ...(pendingAsk ? [createAgentDataMessage({ id: `ask:${pendingAsk.id}`, type: 'agent-ask', data: { ...pendingAsk } })] : []),
    ])
  }, [hasPersistedLiveTurn, liveMessages, pendingAsk, persistedTurnMessages, snapshot?.pending_display_events])

  const turnNavigationItems = useMemo<TurnNavigationItem[]>(() => {
    if (hasPersistedLiveTurn || !latestLiveTurn) return persistedNavItems
    return [...persistedNavItems, { anchorId: liveTurnNavigationAnchorId, user: latestLiveTurn.user, narrative: latestLiveTurn.narrative, pending: streaming || !latestLiveTurn.narrative.trim() }]
  }, [hasPersistedLiveTurn, latestLiveTurn, liveTurnNavigationAnchorId, persistedNavItems, streaming])

  const prevLiveTokenUsageRef = useRef<AgentUIMessage[]>([])
  const liveTokenUsage = useMemo(() => {
    const next = liveMessages.filter((m) => m.kind === 'token_usage')
    const prev = prevLiveTokenUsageRef.current
    if (prev.length === next.length && prev.every((item, idx) => item === next[idx])) return prev
    prevLiveTokenUsageRef.current = next
    return next
  }, [liveMessages])
  const prevTokenUsageRef = useRef<AgentTokenUsageRecord[]>([])
  const tokenUsageMessages = useMemo(() => {
    let next: AgentTokenUsageRecord[]
    if (!liveTokenUsage.length) {
      next = selectAgentTokenUsageRecords(persistedTokenUsage)
    } else {
      const merged = [...persistedTokenUsage]
      const runKey = (m: AgentUIMessage) => (typeof m.data?.run_id === 'string' && m.data.run_id) || m.metadata?.run_id || ''
      for (const item of liveTokenUsage) {
        const id = runKey(item), idx = id ? merged.findIndex((existing) => runKey(existing) === id) : -1
        if (idx >= 0) merged[idx] = item; else merged.push(item)
      }
      next = selectAgentTokenUsageRecords(merged)
    }
    const prev = prevTokenUsageRef.current
    if (prev.length === next.length && prev.every((item, idx) => item === next[idx])) return prev
    prevTokenUsageRef.current = next
    return next
  }, [liveTokenUsage, persistedTokenUsage])

  const turnsById = useMemo(() => new Map<string, TurnEvent>((snapshot?.turns || []).map((t) => [t.id, t])), [snapshot?.turns])
  return { agentMessages, tokenUsageMessages, turnNavigationItems, turnsById }
}

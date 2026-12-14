import { useMemo } from 'react'
import type { AgentAskInteraction, InteractiveImage, InteractiveImageError } from '@/lib/api'
import { selectAgentTokenUsageRecords } from '@/lib/agent-message-view'
import { reconcileTimelineItems, type AgentMessageMetadata, type AgentUIMessage } from '@/lib/agent-ui'
import { agentMessageDisplayText, agentMessageHasDataPart, createAgentDataMessage, createAgentReasoningMessage, createAgentTextMessage, createAgentToolMessage } from '@/lib/agent-ui-message'
import type { Snapshot, TokenUsageEvent, TurnDisplayEvent, TurnEvent } from '../../types'
import { sanitizeStoredNarrative } from '../../stream-parser'
import type { TurnNavigationItem } from '../TurnNavigator'
import { normalizeMessageContent } from './utils'

interface UseStoryStageMessagesOptions {
  pendingAsk?: AgentAskInteraction
  snapshot: Snapshot | null
  rewindTurnId?: string
  liveMessages: AgentUIMessage[]
  streaming: boolean
  stageKey: string
  liveTurnNavigationAnchorId: string
  optimisticInteractiveImages: Record<string, InteractiveImage[]>
  belongsToStage: (stageKey: string) => boolean
  renderKeyFor: (turnId: string, role: 'user' | 'assistant') => string | undefined
}

function parseJSONRecord(raw?: string): Record<string, unknown> | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? parsed as Record<string, unknown> : null
  } catch {
    return null
  }
}

function readInteractiveImage(result?: string): InteractiveImage | undefined {
  const rec = parseJSONRecord(result)
  return rec?.schema === 'interactive_image.v1' && typeof rec.image_path === 'string' && rec.image_path ? rec as unknown as InteractiveImage : undefined
}

function readInteractiveImageError(result?: string): InteractiveImageError | undefined {
  const rec = parseJSONRecord(result)
  return rec?.schema === 'interactive_image_error.v1' ? rec as unknown as InteractiveImageError : undefined
}

/** Projects persisted turns and ephemeral display events into the shared UI message protocol. */
export function useStoryStageMessages({
  pendingAsk, snapshot, rewindTurnId, liveMessages, streaming, stageKey, liveTurnNavigationAnchorId, optimisticInteractiveImages, belongsToStage, renderKeyFor,
}: UseStoryStageMessagesOptions) {
  const storyPathTurns = useMemo(() => {
    const turns = snapshot?.turns || []
    const idx = rewindTurnId ? turns.findIndex((t) => t.id === rewindTurnId) : -1
    return idx >= 0 ? turns.slice(0, idx) : turns
  }, [rewindTurnId, snapshot?.turns])

  const latestLiveTurn = useMemo(() => {
    if (!liveMessages.length) return null
    const userMsg = liveMessages.find((m) => m.kind === 'user')
    const narrative = liveMessages.filter((m) => m.kind === 'assistant' && !m.metadata?.subagent).map(agentMessageDisplayText).join('')
    const user = userMsg ? agentMessageDisplayText(userMsg) : ''
    return user || narrative ? { user, narrative } : null
  }, [liveMessages])

  const hasPersistedLiveTurn = useMemo(() => {
    const lastTurn = snapshot?.turns?.[snapshot.turns.length - 1]
    if (!lastTurn || !latestLiveTurn || !belongsToStage(stageKey)) return false
    return normalizeMessageContent(lastTurn.user) === normalizeMessageContent(latestLiveTurn.user)
      && normalizeMessageContent(lastTurn.narrative) === normalizeMessageContent(latestLiveTurn.narrative)
  }, [belongsToStage, latestLiveTurn, snapshot?.turns, stageKey])

  const historyMessages = useMemo(
    () => storyPathTurns.flatMap((turn) => projectPersistedTurn(turn, optimisticInteractiveImages[turn.id], renderKeyFor)),
    [optimisticInteractiveImages, renderKeyFor, storyPathTurns],
  )

  const agentMessages = useMemo(() => reconcileTimelineItems([
    ...historyMessages,
    ...(snapshot?.pending_display_events || []).filter((e) => !liveMessages.some((m) => m.id === e.id)).map((e, i) => createAgentDataMessage({
      id: e.id || `pending-${e.role}-${i}`,
      type: e.role === 'todo_updated' ? 'agent-todo' : 'agent-context-compaction',
      data: e.role === 'todo_updated' ? JSON.parse(e.content || '{}') : { ...e, status: e.status || 'success' },
      metadata: displayEventMetadata(e),
    })),
    ...(hasPersistedLiveTurn ? [] : liveMessages.filter((m) => !agentMessageHasDataPart(m, 'agent-token-usage'))),
    ...(pendingAsk ? [createAgentDataMessage({ id: `ask:${pendingAsk.id}`, type: 'agent-ask', data: { ...pendingAsk } })] : []),
  ]), [hasPersistedLiveTurn, historyMessages, liveMessages, pendingAsk, snapshot?.pending_display_events])

  const turnNavigationItems = useMemo<TurnNavigationItem[]>(() => {
    const items: TurnNavigationItem[] = storyPathTurns.map((turn) => ({
      anchorId: turn.id, user: turn.user, narrative: sanitizeStoredNarrative(turn.narrative), contextOnly: turn.user_context_only,
    }))
    if (!hasPersistedLiveTurn && latestLiveTurn) {
      items.push({ anchorId: liveTurnNavigationAnchorId, user: latestLiveTurn.user, narrative: latestLiveTurn.narrative, pending: streaming || !latestLiveTurn.narrative.trim() })
    }
    return items
  }, [hasPersistedLiveTurn, latestLiveTurn, liveTurnNavigationAnchorId, storyPathTurns, streaming])

  const tokenUsageMessages = useMemo(() => {
    const persisted = (snapshot?.token_usage_events || []).map((e, i) => tokenUsageItem(e, e.id || `token-usage-${i + 1}`))
    const live = liveMessages.filter((m) => m.kind === 'token_usage')
    const merged = [...persisted]
    const runKey = (m: AgentUIMessage) => (typeof m.data?.run_id === 'string' && m.data.run_id) || m.metadata?.run_id || ''
    for (const next of live) {
      const id = runKey(next)
      const idx = id ? merged.findIndex((item) => runKey(item) === id) : -1
      if (idx >= 0) merged[idx] = next
      else merged.push(next)
    }
    return selectAgentTokenUsageRecords(merged)
  }, [liveMessages, snapshot?.token_usage_events])

  const turnsById = useMemo(() => new Map<string, TurnEvent>((snapshot?.turns || []).map((turn) => [turn.id, turn])), [snapshot?.turns])

  return { agentMessages, tokenUsageMessages, turnNavigationItems, turnsById }
}

function projectPersistedTurn(
  turn: TurnEvent,
  optimisticImages: InteractiveImage[] | undefined,
  renderKeyFor: (turnId: string, role: 'user' | 'assistant') => string | undefined,
) {
  const messages: AgentUIMessage[] = turn.user_context_only ? [] : [createAgentTextMessage({
    id: renderKeyFor(turn.id, 'user') || `${turn.id}-user`,
    role: 'user',
    text: turn.user,
    metadata: { display_role: 'user', created_at: turn.ts, turn_id: turn.id, navigation_turn_id: turn.id, ...(turn.attachments?.length ? { attachments: turn.attachments } : {}) },
  })]

  const displayEvents = (turn.display_events || []).filter((e) => e.status !== 'discarded')
  const toolResults = new Map(displayEvents.filter((e) => e.role === 'tool_result' && e.id).map((e) => [e.id, e]))
  if (!displayEvents.some((e) => e.role === 'thinking') && turn.thinking?.trim()) {
    messages.push(createAgentReasoningMessage({
      id: `${turn.id}-thinking`, text: turn.thinking,
      metadata: { display_role: 'thinking', navigation_turn_id: turn.id, execution_details_deferred: Boolean(turn.execution_cursor) },
    }))
  }

  const deferredImages: TurnDisplayEvent[] = []
  const beforeNarrative: AgentUIMessage[] = []
  const afterNarrative: AgentUIMessage[] = []
  let narrativeAnchored = false

  for (const [index, event] of displayEvents.entries()) {
    if (event.role === 'narrative') { narrativeAnchored = true; continue }
    const target = narrativeAnchored ? afterNarrative : beforeNarrative
    const metadata = { ...displayEventMetadata(event), navigation_turn_id: turn.id, execution_details_deferred: Boolean(turn.execution_cursor) }
    switch (event.role) {
      case 'todo_updated':
        target.push(createAgentDataMessage({ id: event.id || `${turn.id}-todo-${index}`, type: 'agent-todo', data: JSON.parse(event.content || '{}'), metadata }))
        break
      case 'context_compaction':
        target.push(createAgentDataMessage({ id: event.id || `${turn.id}-compaction-${index}`, type: 'agent-context-compaction', data: { ...event, status: event.status || 'success' }, metadata }))
        break
      case 'thinking':
        target.push(createAgentReasoningMessage({ id: event.id || `${turn.id}-thinking-${index}`, text: event.content || '', metadata: { ...metadata, display_role: 'thinking' } }))
        break
      case 'tool_call': {
        const result = toolResults.get(event.id)
        const status = result?.status || event.status || 'success'
        const output = result?.result ?? result?.content ?? event.result
        if (event.tool_presentation?.result === 'interactive_media') { deferredImages.push({ ...event, status, result: output }); break }
        target.push(createAgentToolMessage({
          id: event.id || `${turn.id}-tool-${index}`,
          name: event.name || event.content || 'unknown_tool',
          state: status === 'error' ? 'output-error' : status === 'success' ? 'output-available' : 'input-available',
          input: event.args || '',
          output: status === 'error' ? undefined : output || undefined,
          errorText: status === 'error' ? output || '' : undefined,
          metadata: { ...metadata, display_role: 'tool_call' },
        }))
        break
      }
      case 'assistant':
        target.push(createAgentTextMessage({ id: event.id || `${turn.id}-subagent-${index}`, role: 'assistant', text: event.content || '', metadata: { ...metadata, display_role: 'assistant' } }))
        break
    }
  }

  const assistantId = renderKeyFor(turn.id, 'assistant') || `${turn.id}-assistant`
  const images: InteractiveImage[] = []
  for (const img of [...deferredImages.map((e) => readInteractiveImage(e.result)).filter((i): i is InteractiveImage => Boolean(i)), ...(optimisticImages || [])]) {
    if (img.image_path && !images.some((cur) => cur.image_path === img.image_path)) images.push(img)
  }
  const imageError = [...deferredImages].reverse().map((e) => readInteractiveImageError(e.result)).find(Boolean)
  const imageStatus = images.length ? 'success' : [...deferredImages].reverse().map((e) => e.status).find((s): s is 'running' | 'success' | 'error' => s === 'running' || s === 'success' || s === 'error')
  const assistantMeta: AgentMessageMetadata = {
    display_role: 'assistant', created_at: turn.ts, turn_id: turn.id, navigation_turn_id: turn.id,
    run_id: turn.run_id, agent_kind: turn.agent_kind, turn_versions: turn.versions, turn_version_index: turn.version_idx, display_phase: 'final',
  }
  const narrativeMsg = createAgentTextMessage({ id: assistantId, role: 'assistant', text: sanitizeStoredNarrative(turn.narrative), metadata: assistantMeta })

  messages.push(...beforeNarrative, narrativeMsg)
  if (images.length || imageError || imageStatus) {
    messages.push({
      id: `${assistantId}:interactive-image`,
      kind: 'interactive_image',
      status: imageStatus,
      metadata: { ...assistantMeta, tool_presentation: { call: 'interactive_media', result: 'interactive_media' } },
      data: {
        id: assistantId, role: 'assistant',
        interactive_image: images[images.length - 1],
        interactive_images: images.length ? images : undefined,
        interactive_image_error: imageError,
        interactive_image_status: imageStatus,
      },
    })
  }
  messages.push(...afterNarrative)
  return messages
}

function displayEventMetadata(event: TurnDisplayEvent): AgentMessageMetadata {
  return {
    created_at: event.created_at, run_id: event.run_id, agent_cycle: event.agent_cycle, display_segment_id: event.id,
    agent_kind: event.agent_kind, agent_name: event.agent_name, root_agent_name: event.root_agent_name, run_path: event.run_path,
    subagent: event.subagent, subagent_session_id: event.subagent_session_id, subagent_type: event.subagent_type,
    parent_call_id: event.parent_call_id, tool_presentation: event.tool_presentation,
  }
}

function tokenUsageItem(event: TokenUsageEvent, fallbackId: string): AgentUIMessage {
  const id = event.run_id || fallbackId
  return {
    id, kind: 'token_usage',
    metadata: { run_id: event.run_id || undefined, agent_kind: event.agent_kind || undefined, created_at: event.created_at },
    data: { ...event, id, role: 'token_usage' },
  }
}

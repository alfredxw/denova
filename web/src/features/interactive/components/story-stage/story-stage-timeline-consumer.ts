import { useRef } from 'react'
import type { TFunction } from 'i18next'
import type { AgentAskInteraction } from '@/lib/api'
import { isSSEStreamStaleError, withErrorLogID } from '@/lib/api-client'
import { localizeAgentRuntimeError, localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import { applyTimelineBatch, TimelineStreamProjection } from '@/lib/agent-stream-projection'
import type { AgentTimelineItem, TimelineStreamEvent } from '@/lib/agent-ui'
import type { ChatAttachmentDescriptor } from '@/lib/chat-attachments'
import { STREAMING_RENDER_INTERVAL_MS } from '@/lib/streaming/raf-update-batcher'
import { createInteractiveNarrativeFilter } from '../../story-helpers'
import type { StoryStageRunState, StoryStageRuntimeState } from '../../stores/interactive-store'
import type { InteractiveTurnPersistedEvent, Snapshot } from '../../types'

type LiveMessageUpdater = (updater: AgentTimelineItem[] | ((current: AgentTimelineItem[]) => AgentTimelineItem[])) => void
type RuntimeUpdater = StoryStageRuntimeState | ((current: StoryStageRuntimeState) => StoryStageRuntimeState)
type TaskStatus = 'running' | 'done' | 'aborted' | 'error' | 'suspended'
type RenderKeys = { user: string; assistant: string }

export interface StoryStageStreamOutcome {
  finishedNormally: boolean; receivedPersistedTurn: boolean; persistenceRequired: boolean; persistedSnapshot?: Snapshot
  terminalReason?: string; terminalStatus?: TaskStatus; terminalEventReceived: boolean; streamFailed: boolean
  streamEventCursor: string; streamHandoffTaskId?: string; displayRehydrate?: { taskId: string; cursor: number; settled: boolean }
}

export const isAbortError = (error: unknown) => error instanceof DOMException && error.name === 'AbortError'
const createRenderKeys = (): RenderKeys => {
  const id = `${Date.now()}-${Math.random().toString(16).slice(2)}`
  return { user: `interactive-live-user-${id}`, assistant: `interactive-live-assistant-${id}` }
}
const readStr = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
const isUserAbort = (reason?: string) => reason?.trim() === 'user_requested'
const readStatus = (v: unknown): TaskStatus | undefined =>
  v === 'running' || v === 'done' || v === 'aborted' || v === 'error' || v === 'suspended' ? v : undefined
const errorItem = (content: string): AgentTimelineItem => ({
  id: `error-${Date.now()}-${Math.random().toString(16).slice(2)}`, kind: 'error', text: content, data: { role: 'error', content },
})

/** Tracks stable React keys across the live-stream to persisted-turn handoff. */
export function useLiveTurnIdentity(setMessages: LiveMessageUpdater) {
  const stageKeyRef = useRef('')
  const currentRef = useRef<RenderKeys | null>(null)
  const turnKeysRef = useRef<Record<string, RenderKeys>>({})
  const setRef = useRef(setMessages)
  setRef.current = setMessages

  return useRef({
    prepareTurn: (message: string, navigationAnchorId: string, mode: 'replace' | 'append', attachments: ChatAttachmentDescriptor[] = []) => {
      const keys = createRenderKeys()
      currentRef.current = keys
      const item: AgentTimelineItem = {
        id: keys.user, kind: 'user', text: message,
        metadata: { display_role: 'user', created_at: new Date().toISOString(), navigation_turn_id: navigationAnchorId, ...(attachments.length ? { attachments } : {}) },
      }
      setRef.current((cur) => (mode === 'replace' ? [item] : [...cur, item]))
    },
    ensureAssistantRenderKey: () => (currentRef.current ??= createRenderKeys()).assistant,
    currentAssistantRenderKey: () => currentRef.current?.assistant || '',
    bindPersistedTurn: (turnId: string) => { if (turnId && currentRef.current) turnKeysRef.current[turnId] = currentRef.current },
    renderKeyFor: (turnId: string, role: 'user' | 'assistant'): string | undefined => turnKeysRef.current[turnId]?.[role],
    isCurrentTurnPersisted: (turnId: string) => Boolean(currentRef.current && turnKeysRef.current[turnId] === currentRef.current),
    beginStage: (stageKey: string) => { stageKeyRef.current = stageKey },
    belongsToStage: (stageKey: string) => stageKeyRef.current === stageKey,
    resetTurn: () => { currentRef.current = null; setRef.current([]) },
    endRun: () => { currentRef.current = null },
  }).current
}

export type LiveTurnIdentity = ReturnType<typeof useLiveTurnIdentity>

/** Projects the unified Timeline SSE stream into Game StoryStage display state. */
export function createStoryStageStreamConsumer({
  commitStreamFrame, liveTurn, liveTurnNavigationAnchorId, onRuntimeRecoveryRequired, onTurnPersisted, setActivity, setMessages, setStageRuntime, t, updateStageRun,
}: {
  commitStreamFrame?: (messagesUpdater: ((cur: AgentTimelineItem[]) => AgentTimelineItem[]) | null, streamEventCursor?: string) => void
  liveTurn: LiveTurnIdentity; liveTurnNavigationAnchorId: string
  onRuntimeRecoveryRequired: () => Promise<{ handoffTaskId?: string } | void>
  onTurnPersisted: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  setActivity: (content: string) => void; setMessages: LiveMessageUpdater; setStageRuntime: (runtime: RuntimeUpdater) => void
  t: TFunction; updateStageRun: (updater: Partial<StoryStageRunState> | ((c: StoryStageRunState) => StoryStageRunState)) => void
}) {
  const initialOutcome = (streamEventCursor = ''): StoryStageStreamOutcome => ({
    finishedNormally: false, receivedPersistedTurn: false, persistenceRequired: false,
    terminalEventReceived: false, streamFailed: false, streamEventCursor,
  })

  function settleInactiveProjection(prev: StoryStageStreamOutcome): StoryStageStreamOutcome {
    const next = { ...prev, terminalEventReceived: true }
    if (next.terminalStatus === 'suspended' || next.streamFailed) return next
    if (next.persistenceRequired) { setMessages([errorItem(t('storyStage.activity.persistenceMissing'))]); return { ...next, finishedNormally: false, streamFailed: true } }
    if (next.terminalStatus === 'error') { setMessages([errorItem(localizeAgentRuntimeReason(next.terminalReason, t('storyStage.activity.unknownError'), t))]); return { ...next, streamFailed: true } }
    if (next.terminalStatus === 'aborted') {
      if (!isUserAbort(next.terminalReason)) setMessages((cur) => [...cur, errorItem(next.terminalReason || t('storyStage.activity.aborted'))])
      return { ...next, finishedNormally: false }
    }
    return { ...next, finishedNormally: true }
  }

  async function consume(stream: ReadableStream<TimelineStreamEvent>, prev: StoryStageStreamOutcome): Promise<StoryStageStreamOutcome> {
    const projection = new TimelineStreamProjection()
    let filter = createInteractiveNarrativeFilter(), rootRawID = '', rootCreatedAt = ''
    let { finishedNormally, persistenceRequired, persistedSnapshot, receivedPersistedTurn, streamEventCursor, streamFailed, terminalReason, terminalStatus } = prev
    let terminalEventReceived = false, streamHandoffTaskId: string | undefined, displayRehydrate: StoryStageStreamOutcome['displayRehydrate']
    let abortedReason: string | undefined, connected = false, checkpointReplay = false
    let lastActivity: string | null = null
    let lastCommittedCursor = streamEventCursor
    let drainScheduled = false, drainFrameId: number | null = null, drainTimerId: ReturnType<typeof setTimeout> | null = null, lastDrainAt = 0

    const setActivityIfChanged = (next: string) => {
      if (lastActivity === next) return
      lastActivity = next
      setActivity(next)
    }

    const cancelScheduledDrain = () => {
      drainScheduled = false
      if (drainFrameId !== null) { cancelAnimationFrame(drainFrameId); drainFrameId = null }
      if (drainTimerId !== null) { clearTimeout(drainTimerId); drainTimerId = null }
    }

    // Drain accumulated deltas and replay cursor once per visual frame in a single store update.
    const flushProjection = () => {
      cancelScheduledDrain()
      const batch = projection.takeBatch()
      const hasBatch = batch.retractIDs.length > 0 || batch.updates.size > 0 || batch.patches.size > 0
      const cursorChanged = streamEventCursor !== lastCommittedCursor
      if (!hasBatch && !cursorChanged) return
      lastCommittedCursor = streamEventCursor
      lastDrainAt = typeof performance !== 'undefined' ? performance.now() : Date.now()
      if (commitStreamFrame) {
        commitStreamFrame(hasBatch ? (cur) => applyTimelineBatch(cur, batch) : null, cursorChanged ? streamEventCursor : undefined)
      } else {
        if (hasBatch) setMessages((cur) => applyTimelineBatch(cur, batch))
        if (cursorChanged) {
          updateStageRun((cur) => (cur.runtime.streamEventCursor === streamEventCursor ? cur : { ...cur, runtime: { ...cur.runtime, streamEventCursor } }))
        }
      }
    }

    const scheduleDrain = () => {
      if (drainScheduled) return
      drainScheduled = true
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now()
      const wait = STREAMING_RENDER_INTERVAL_MS - (now - lastDrainAt)
      const fireFrame = () => {
        if (typeof requestAnimationFrame === 'function') {
          drainFrameId = requestAnimationFrame(() => { drainFrameId = null; flushProjection() })
        } else {
          flushProjection()
        }
      }
      if (wait <= 0) fireFrame()
      else drainTimerId = setTimeout(() => { drainTimerId = null; fireFrame() }, wait)
    }

    const enqueue = (immediate = false) => {
      if (immediate) flushProjection()
      else scheduleDrain()
    }

    const flushNarrative = (closeItem: boolean) => {
      if (!rootRawID) return
      const key = liveTurn.currentAssistantRenderKey()
      const { text, reset } = filter.flush()
      if (key) {
        if (reset) projection.consume({ event: 'item.retract', data: { ids: [key] } })
        if (text) projection.consume({ event: 'item.delta', data: { id: key, kind: 'assistant', text_delta: text, metadata: { created_at: rootCreatedAt || new Date().toISOString(), navigation_turn_id: liveTurnNavigationAnchorId, display_phase: 'final' } } })
        if (closeItem) projection.consume({ event: 'item.complete', data: { id: key, kind: 'assistant' } })
      }
      if (closeItem) { rootRawID = ''; rootCreatedAt = ''; filter = createInteractiveNarrativeFilter() }
    }
    const flushAndFinish = () => { flushNarrative(true); projection.finish(); enqueue(true) }

    const resetLive = (data: Record<string, unknown>, resetPersist: boolean) => {
      cancelScheduledDrain(); projection.takeBatch(); liveTurn.resetTurn(); filter = createInteractiveNarrativeFilter(); rootRawID = ''; rootCreatedAt = ''
      finishedNormally = false; persistedSnapshot = undefined; receivedPersistedTurn = false; streamFailed = false; terminalEventReceived = false
      if (resetPersist) persistenceRequired = false
      else if (typeof data.persistence_required === 'boolean') persistenceRequired = data.persistence_required
      terminalStatus = readStatus(data.status); terminalReason = readStr(data.terminal_reason) || undefined
      setActivityIfChanged(t('storyStage.activity.recovering'))
    }

    const reader = stream.getReader()
    const handleRecovery = async () => {
      setActivityIfChanged(t('storyStage.activity.recovering'))
      const rec = await onRuntimeRecoveryRequired()
      if (rec?.handoffTaskId) { streamHandoffTaskId = rec.handoffTaskId; await reader.cancel(); return true }
      setActivityIfChanged(t('storyStage.activity.thinking')); return false
    }

    try {
      streamEvents: while (true) {
        let chunk: ReadableStreamReadResult<TimelineStreamEvent>
        try { chunk = await reader.read() } catch (error) {
          if (isAbortError(error)) throw error
          if (isSSEStreamStaleError(error) || error instanceof TypeError) { console.warn('[interactive-stage] Interactive display stream interrupted; reconnecting', error); break }
          throw error
        }
        if (chunk.done) break
        const frame = chunk.value
        if (!connected) { connected = true; setStageRuntime((c) => (c.connection === 'connected' ? c : { ...c, connection: 'connected' })) }
        if (frame.seq && frame.seq > 0) { streamEventCursor = String(frame.seq); scheduleDrain() }

        switch (frame.event) {
          case 'checkpoint.start':
            resetLive(frame.data || {}, true); streamHandoffTaskId = undefined; abortedReason = undefined; checkpointReplay = true; projection.consume(frame); break
          case 'checkpoint.commit':
            checkpointReplay = false; projection.consume(frame); enqueue(true); break
          case 'item.delta': {
            const d = frame.data
            if (d.kind === 'assistant' && !d.metadata?.subagent) {
              const key = liveTurn.ensureAssistantRenderKey()
              rootRawID = d.id; rootCreatedAt ||= d.metadata?.created_at || new Date().toISOString()
              const { text, reset } = filter.push(d.text_delta || '')
              if (reset) projection.consume({ event: 'item.retract', data: { ids: [key] } })
              if (text) {
                projection.consume({ ...frame, data: { ...d, id: key, text_delta: text, metadata: { ...d.metadata, created_at: rootCreatedAt, display_segment_id: undefined, navigation_turn_id: liveTurnNavigationAnchorId, display_phase: 'final' } } })
                enqueue()
              }
              setActivityIfChanged(''); break
            }
            if (d.kind === 'reasoning') setActivityIfChanged(t('storyStage.activity.thinking'))
            else if (d.kind === 'assistant') setActivityIfChanged('')
            projection.consume(frame); enqueue(); break
          }
          case 'item.complete':
            if (frame.data.kind === 'assistant' && rootRawID && frame.data.id === rootRawID) { flushNarrative(true); enqueue(true); break }
            projection.consume(frame); enqueue(); break
          case 'item.upsert': {
            const item = frame.data
            if (item.kind === 'ask') {
              const ask = (item.data || {}) as Record<string, unknown>, askID = readStr(ask.id)
              if (item.streaming === true || ask.status === 'pending') { setStageRuntime((c) => ({ ...c, pendingAsk: ask as unknown as AgentAskInteraction })); break }
              if (askID) setStageRuntime((c) => (c.pendingAsk?.id === askID ? { ...c, pendingAsk: undefined } : c))
            } else if (item.kind === 'tool') {
              setActivityIfChanged(item.streaming || item.status === 'running' ? t('storyStage.activity.processingTool', { name: item.tool_name || t('storyStage.activity.toolCall') }) : '')
            }
            projection.consume(frame); enqueue(); break
          }
          case 'item.patch': {
            const key = liveTurn.currentAssistantRenderKey()
            projection.consume(rootRawID && frame.data.id === rootRawID && key ? { ...frame, data: { ...frame.data, id: key } } : frame); enqueue(); break
          }
          case 'item.retract': {
            const key = liveTurn.currentAssistantRenderKey(), rawIDs = frame.data.ids || []
            const mapped = rawIDs.flatMap((id) => (rootRawID && id === rootRawID && key ? [id, key] : [id]))
            if ((rootRawID && rawIDs.includes(rootRawID)) || (frame.data.retry && frame.data.retry.output_state !== 'complete')) {
              filter = createInteractiveNarrativeFilter(); rootRawID = ''; rootCreatedAt = ''
              if (key && !mapped.includes(key) && frame.data.retry?.output_state !== 'complete') mapped.push(key)
            }
            projection.consume({ ...frame, data: { ...frame.data, ids: mapped } }); enqueue(true)
            if (frame.data.retry) {
              const r = frame.data.retry
              setActivityIfChanged(t(r.output_state === 'complete' ? 'chat.activity.modelRepair' : 'chat.activity.modelRetry', { attempt: (r.attempt ?? 0) + 1, total: r.max_attempts ?? 0, seconds: Math.ceil((r.delay_ms ?? 0) / 1000) }))
            }
            break
          }
          case 'turn.event': {
            const { event: ev, data = {} } = frame.data
            if (ev === 'cycle_started') {
              flushAndFinish(); receivedPersistedTurn = false; persistenceRequired = true
              const cmdID = readStr(data.command_id), opID = readStr(data.operation_id), cycle = typeof data.cycle === 'number' ? data.cycle : 0, delivery = readStr(data.delivery), msg = readStr(data.message)
              updateStageRun((c) => ({ ...c, runtime: { ...c.runtime, phase: 'running', recoveryPaused: false, recoveryAbortAvailable: false, operationId: opID || c.runtime.operationId, cycle: cycle || c.runtime.cycle, queue: c.runtime.queue.filter((i) => i.command_id !== cmdID), connection: 'connected' } }))
              if (msg && (delivery !== 'start_turn' || checkpointReplay)) { liveTurn.prepareTurn(msg, liveTurnNavigationAnchorId, delivery === 'start_turn' ? 'replace' : 'append'); updateStageRun({ retryMessage: msg, rewindTurnId: undefined }); setActivityIfChanged(t('storyStage.activity.thinking')) }
            } else if (ev === 'interactive_turn_persisted') {
              flushNarrative(true); enqueue(true)
              const persisted = data as unknown as InteractiveTurnPersistedEvent
              receivedPersistedTurn = true; persistenceRequired = false
              if (persisted.turn?.id) liveTurn.bindPersistedTurn(persisted.turn.id)
              const applied = onTurnPersisted(persisted, { replayed: checkpointReplay || persisted.replayed === true })
              persistedSnapshot = applied || persistedSnapshot
              if (applied) { projection.finish(); enqueue(true); setMessages((cur) => cur.filter((i) => i.kind === 'token_usage')) }
              setActivityIfChanged('')
            } else if (ev === 'rehydrate_required') {
              resetLive(data, false); displayRehydrate = { taskId: readStr(data.task_id), cursor: typeof data.cursor === 'number' ? data.cursor : 0, settled: data.settled === true }; await reader.cancel(); break streamEvents
            } else if (ev === 'recovery_required' || (ev === 'error' && data.code === 'agent_runtime.recovery_required')) {
              if (await handleRecovery()) break streamEvents
            } else if (ev === 'suspended') {
              flushAndFinish(); terminalStatus = 'suspended'; terminalEventReceived = true
              setStageRuntime((c) => ({ ...c, phase: 'suspended', recoveryPaused: true })); setActivityIfChanged(t('chat.runtime.suspended'))
            } else if (ev === 'aborted') {
              abortedReason = readStr(data.reason) || readStr(data.message) || 'user_requested'
              if (!isUserAbort(abortedReason)) setMessages((cur) => [...cur, errorItem(abortedReason || t('storyStage.activity.aborted'))])
            } else if (ev === 'error') {
              flushAndFinish(); setActivityIfChanged(''); streamFailed = true; terminalStatus = 'error'; terminalEventReceived = true
              const msg = withErrorLogID(localizeAgentRuntimeError(data, t('storyStage.activity.unknownError'), t), data)
              terminalReason = msg; setMessages((cur) => [...cur, errorItem(msg)])
            }
            break
          }
          case 'turn.done': {
            flushNarrative(true); projection.consume(frame); enqueue(true)
            const reason = frame.data?.reason || 'stop'
            if (abortedReason !== undefined) { terminalStatus = 'aborted'; terminalReason = abortedReason; finishedNormally = false }
            else if (reason === 'suspended' || terminalStatus === 'suspended') terminalStatus = 'suspended'
            else if (reason !== 'stop') { terminalStatus = 'aborted'; terminalReason = reason; finishedNormally = false; if (!isUserAbort(reason)) setMessages((cur) => [...cur, errorItem(reason)]) }
            else if (persistenceRequired && !streamFailed) { terminalStatus = 'done'; streamFailed = true; setMessages([errorItem(t('storyStage.activity.persistenceMissing'))]) }
            else if (!streamFailed) { terminalStatus = 'done'; finishedNormally = true }
            setActivityIfChanged(''); terminalEventReceived = true; break
          }
        }
      }
    } finally {
      flushProjection()
      try { reader.releaseLock() } catch { /* already released */ }
    }
    return { finishedNormally, persistenceRequired, persistedSnapshot, receivedPersistedTurn, streamEventCursor, streamFailed, terminalReason, terminalStatus, terminalEventReceived, streamHandoffTaskId, displayRehydrate }
  }

  return { consume, initialOutcome, settleInactiveProjection }
}

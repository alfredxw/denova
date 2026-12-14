import { useCallback, useRef } from 'react'
import type { TFunction } from 'i18next'
import type { AgentAskInteraction } from '@/lib/api'
import { isSSEStreamStaleError, withErrorLogID } from '@/lib/api-client'
import { localizeAgentRuntimeError, localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import { applyTimelineBatch, TimelineStreamProjection } from '@/lib/agent-stream-projection'
import type { AgentTimelineItem, TimelineStreamEvent } from '@/lib/agent-ui'
import type { ChatAttachmentDescriptor } from '@/lib/chat-attachments'
import { createRafUpdateBatcher, STREAMING_RENDER_INTERVAL_MS } from '@/lib/streaming/raf-update-batcher'
import { createInteractiveNarrativeFilter } from '../../stream-parser'
import type { StoryStageRunState } from '../../stores/interactive-store'
import type { InteractiveTurnPersistedEvent, Snapshot } from '../../types'
import type { StoryStageRuntimeUpdater } from '../../use-interactive-agent-commands'
import { createLiveTurnRenderKeys, isAbortError, type LiveTurnRenderKeys } from './utils'

type LiveMessageUpdater = (updater: AgentTimelineItem[] | ((current: AgentTimelineItem[]) => AgentTimelineItem[])) => void
type TaskCheckpointStatus = 'running' | 'done' | 'aborted' | 'error' | 'suspended'

export interface StoryStageStreamOutcome {
  finishedNormally: boolean
  receivedPersistedTurn: boolean
  persistenceRequired: boolean
  persistedSnapshot?: Snapshot
  terminalReason?: string
  terminalStatus?: TaskCheckpointStatus
  terminalEventReceived: boolean
  streamFailed: boolean
  streamEventCursor: string
  streamHandoffTaskId?: string
  displayRehydrate?: { taskId: string; cursor: number; settled: boolean }
}

/** Tracks stable React keys across the live-stream to persisted-turn handoff. */
export function useLiveTurnIdentity(setMessages: LiveMessageUpdater) {
  const stageKeyRef = useRef('')
  const currentKeysRef = useRef<LiveTurnRenderKeys | null>(null)
  const turnKeysRef = useRef<Record<string, LiveTurnRenderKeys>>({})

  const prepareTurn = useCallback((
    message: string,
    navigationAnchorId: string,
    mode: 'replace' | 'append',
    attachments: ChatAttachmentDescriptor[] = [],
  ) => {
    const keys = createLiveTurnRenderKeys()
    currentKeysRef.current = keys
    const userItem: AgentTimelineItem = {
      id: keys.user,
      kind: 'user',
      text: message,
      metadata: {
        display_role: 'user',
        created_at: new Date().toISOString(),
        navigation_turn_id: navigationAnchorId,
        ...(attachments.length ? { attachments } : {}),
      },
    }
    setMessages((current) => mode === 'replace' ? [userItem] : [...current, userItem])
  }, [setMessages])

  const ensureAssistantRenderKey = useCallback(() => {
    currentKeysRef.current ??= createLiveTurnRenderKeys()
    return currentKeysRef.current.assistant
  }, [])

  const currentAssistantRenderKey = useCallback(() => currentKeysRef.current?.assistant || '', [])
  const bindPersistedTurn = useCallback((turnId: string) => {
    if (turnId && currentKeysRef.current) turnKeysRef.current[turnId] = currentKeysRef.current
  }, [])
  const renderKeyFor = useCallback((turnId: string, role: 'user' | 'assistant'): string | undefined => turnKeysRef.current[turnId]?.[role], [])
  const isCurrentTurnPersisted = useCallback((turnId: string) => (
    Boolean(currentKeysRef.current && turnKeysRef.current[turnId] === currentKeysRef.current)
  ), [])
  const beginStage = useCallback((stageKey: string) => { stageKeyRef.current = stageKey }, [])
  const belongsToStage = useCallback((stageKey: string) => stageKeyRef.current === stageKey, [])
  const resetTurn = useCallback(() => { currentKeysRef.current = null; setMessages([]) }, [setMessages])
  const endRun = useCallback(() => { currentKeysRef.current = null }, [])

  return {
    beginStage,
    belongsToStage,
    bindPersistedTurn,
    currentAssistantRenderKey,
    endRun,
    ensureAssistantRenderKey,
    isCurrentTurnPersisted,
    prepareTurn,
    renderKeyFor,
    resetTurn,
  }
}

export type LiveTurnIdentity = ReturnType<typeof useLiveTurnIdentity>

interface StoryStageStreamConsumerOptions {
  liveTurn: LiveTurnIdentity
  liveTurnNavigationAnchorId: string
  onRuntimeRecoveryRequired: () => Promise<{ handoffTaskId?: string } | void>
  onTurnPersisted: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  setActivity: (content: string) => void
  setMessages: LiveMessageUpdater
  setStageRuntime: (runtime: StoryStageRuntimeUpdater) => void
  t: TFunction
  updateStageRun: (updater: Partial<StoryStageRunState> | ((current: StoryStageRunState) => StoryStageRunState)) => void
}

/** Projects the unified Timeline SSE stream into Game StoryStage display state. */
export function createStoryStageStreamConsumer({
  liveTurn,
  liveTurnNavigationAnchorId,
  onRuntimeRecoveryRequired,
  onTurnPersisted,
  setActivity,
  setMessages,
  setStageRuntime,
  t,
  updateStageRun,
}: StoryStageStreamConsumerOptions) {
  function initialOutcome(streamEventCursor = ''): StoryStageStreamOutcome {
    return {
      finishedNormally: false,
      receivedPersistedTurn: false,
      persistenceRequired: false,
      terminalEventReceived: false,
      streamFailed: false,
      streamEventCursor,
    }
  }

  function settleInactiveProjection(previous: StoryStageStreamOutcome): StoryStageStreamOutcome {
    const next = { ...previous, terminalEventReceived: true }
    if (next.terminalStatus === 'suspended') return next
    if (next.persistenceRequired) {
      setMessages([errorItem(t('storyStage.activity.persistenceMissing'))])
      next.finishedNormally = false
      next.streamFailed = true
      return next
    }
    if (next.streamFailed) return next
    switch (next.terminalStatus) {
      case 'error':
        setMessages([errorItem(localizeAgentRuntimeReason(next.terminalReason, t('storyStage.activity.unknownError'), t))])
        next.streamFailed = true
        return next
      case 'aborted':
        if (!isUserRequestedAbort(next.terminalReason)) {
          setMessages((current) => [...current, errorItem(next.terminalReason || t('storyStage.activity.aborted'))])
        }
        next.finishedNormally = false
        return next
      case 'running':
      case 'done':
      case undefined:
        next.finishedNormally = true
        return next
    }
  }

  async function consume(
    stream: ReadableStream<TimelineStreamEvent>,
    previous: StoryStageStreamOutcome,
  ): Promise<StoryStageStreamOutcome> {
    const projection = new TimelineStreamProjection()
    const batcher = createRafUpdateBatcher<AgentTimelineItem[]>(setMessages, {
      minIntervalMs: STREAMING_RENDER_INTERVAL_MS,
    })
    let narrativeFilter = createInteractiveNarrativeFilter()
    let rootAssistantRawID = ''
    let rootAssistantCreatedAt = ''
    let {
      finishedNormally,
      persistenceRequired,
      persistedSnapshot,
      receivedPersistedTurn,
      streamEventCursor,
      streamFailed,
      terminalReason,
      terminalStatus,
    } = previous
    let terminalEventReceived = false
    let streamHandoffTaskId: string | undefined
    let displayRehydrate: StoryStageStreamOutcome['displayRehydrate']
    let abortedReason: string | undefined
    let connectionEstablished = false
    let checkpointReplay = false

    const enqueueProjectionBatch = (immediate = false) => {
      const batch = projection.takeBatch()
      if (!batch.retractIDs.length && !batch.updates.size && !batch.patches.size) return
      if (immediate) {
        batcher.flush()
        setMessages((current) => applyTimelineBatch(current, batch))
      } else {
        batcher.enqueue((current) => applyTimelineBatch(current, batch))
      }
    }

    const flushRootNarrative = (closeItem: boolean) => {
      if (!rootAssistantRawID) return
      const renderKey = liveTurn.currentAssistantRenderKey()
      const { text, reset } = narrativeFilter.flush()
      if (renderKey) {
        if (reset) projection.consume({ event: 'item.retract', data: { ids: [renderKey] } })
        if (text) {
          projection.consume({
            event: 'item.delta',
            data: {
              id: renderKey,
              kind: 'assistant',
              text_delta: text,
              metadata: {
                created_at: rootAssistantCreatedAt || new Date().toISOString(),
                navigation_turn_id: liveTurnNavigationAnchorId,
                display_phase: 'final',
              },
            },
          })
        }
        if (closeItem) {
          projection.consume({ event: 'item.complete', data: { id: renderKey, kind: 'assistant' } })
        }
      }
      if (closeItem) {
        rootAssistantRawID = ''
        rootAssistantCreatedAt = ''
        narrativeFilter = createInteractiveNarrativeFilter()
      }
    }

    const reader = stream.getReader()
    try {
      streamEvents: while (true) {
        let chunk: ReadableStreamReadResult<TimelineStreamEvent>
        try {
          chunk = await reader.read()
        } catch (error) {
          if (isAbortError(error)) throw error
          if (isSSEStreamStaleError(error) || error instanceof TypeError) {
            console.warn('[interactive-stage] Interactive display stream interrupted; reconnecting', error)
            break
          }
          throw error
        }
        if (chunk.done) break
        const frame = chunk.value
        if (!connectionEstablished) {
          connectionEstablished = true
          setStageRuntime((current) => ({ ...current, connection: 'connected' }))
        }
        if (frame.seq && frame.seq > 0) {
          streamEventCursor = String(frame.seq)
          updateStageRun((current) => ({
            ...current,
            runtime: { ...current.runtime, streamEventCursor },
          }))
        }

        switch (frame.event) {
          case 'checkpoint.start': {
            const data = frame.data || {}
            batcher.discard()
            liveTurn.resetTurn()
            narrativeFilter = createInteractiveNarrativeFilter()
            rootAssistantRawID = ''
            rootAssistantCreatedAt = ''
            finishedNormally = false
            persistenceRequired = false
            persistedSnapshot = undefined
            receivedPersistedTurn = false
            streamFailed = false
            terminalStatus = readCheckpointStatus(data.status)
            terminalReason = readString(data.terminal_reason) || undefined
            terminalEventReceived = false
            streamHandoffTaskId = undefined
            abortedReason = undefined
            checkpointReplay = true
            projection.consume(frame)
            setActivity(t('storyStage.activity.recovering'))
            break
          }

          case 'checkpoint.commit': {
            checkpointReplay = false
            projection.consume(frame)
            enqueueProjectionBatch(true)
            break
          }

          case 'item.delta': {
            const delta = frame.data
            if (delta.kind === 'assistant' && !delta.metadata?.subagent) {
              const renderKey = liveTurn.ensureAssistantRenderKey()
              rootAssistantRawID = delta.id
              if (!rootAssistantCreatedAt) {
                rootAssistantCreatedAt = delta.metadata?.created_at || new Date().toISOString()
              }
              const { text, reset } = narrativeFilter.push(delta.text_delta || '')
              if (reset) projection.consume({ event: 'item.retract', data: { ids: [renderKey] } })
              if (text) {
                projection.consume({
                  ...frame,
                  data: {
                    ...delta,
                    id: renderKey,
                    text_delta: text,
                    metadata: {
                      ...delta.metadata,
                      created_at: rootAssistantCreatedAt,
                      display_segment_id: undefined,
                      navigation_turn_id: liveTurnNavigationAnchorId,
                      display_phase: 'final',
                    },
                  },
                })
                enqueueProjectionBatch()
              }
              setActivity('')
              break
            }
            if (delta.kind === 'reasoning') setActivity(t('storyStage.activity.thinking'))
            else if (delta.kind === 'assistant') setActivity('')
            projection.consume(frame)
            enqueueProjectionBatch()
            break
          }

          case 'item.complete': {
            if (frame.data.kind === 'assistant' && rootAssistantRawID && frame.data.id === rootAssistantRawID) {
              flushRootNarrative(true)
              enqueueProjectionBatch(true)
              break
            }
            projection.consume(frame)
            enqueueProjectionBatch()
            break
          }

          case 'item.upsert': {
            const item = frame.data
            if (item.kind === 'ask') {
              const askData = (item.data || {}) as Record<string, unknown>
              const askID = readString(askData.id)
              if (item.streaming === true || askData.status === 'pending') {
                setStageRuntime((current) => ({ ...current, pendingAsk: askData as unknown as AgentAskInteraction }))
                break
              }
              if (askID) {
                setStageRuntime((current) => current.pendingAsk?.id === askID ? { ...current, pendingAsk: undefined } : current)
              }
            } else if (item.kind === 'tool') {
              if (item.streaming || item.status === 'running') {
                setActivity(t('storyStage.activity.processingTool', {
                  name: item.tool_name || t('storyStage.activity.toolCall'),
                }))
              } else {
                setActivity('')
              }
            }
            projection.consume(frame)
            enqueueProjectionBatch()
            break
          }

          case 'item.patch': {
            const renderKey = liveTurn.currentAssistantRenderKey()
            const rewritten = rootAssistantRawID && frame.data.id === rootAssistantRawID && renderKey
              ? { ...frame, data: { ...frame.data, id: renderKey } }
              : frame
            projection.consume(rewritten)
            enqueueProjectionBatch()
            break
          }

          case 'item.retract': {
            const renderKey = liveTurn.currentAssistantRenderKey()
            const rawIDs = frame.data.ids || []
            const retractedRoot = Boolean(rootAssistantRawID && rawIDs.includes(rootAssistantRawID))
            const mappedIDs = rawIDs.flatMap((id) => (
              rootAssistantRawID && id === rootAssistantRawID && renderKey ? [id, renderKey] : [id]
            ))
            if (retractedRoot || (frame.data.retry && frame.data.retry.output_state !== 'complete')) {
              narrativeFilter = createInteractiveNarrativeFilter()
              rootAssistantRawID = ''
              rootAssistantCreatedAt = ''
              if (renderKey && !mappedIDs.includes(renderKey) && frame.data.retry?.output_state !== 'complete') {
                mappedIDs.push(renderKey)
              }
            }
            projection.consume({ ...frame, data: { ...frame.data, ids: mappedIDs } })
            enqueueProjectionBatch(true)
            if (frame.data.retry) {
              const retry = frame.data.retry
              setActivity(t(retry.output_state === 'complete' ? 'chat.activity.modelRepair' : 'chat.activity.modelRetry', {
                attempt: (retry.attempt ?? 0) + 1,
                total: retry.max_attempts ?? 0,
                seconds: Math.ceil((retry.delay_ms ?? 0) / 1000),
              }))
            }
            break
          }

          case 'turn.event': {
            const { event: turnEvent, data = {} } = frame.data
            switch (turnEvent) {
              case 'cycle_started': {
                flushRootNarrative(true)
                projection.finish()
                enqueueProjectionBatch(true)
                receivedPersistedTurn = false
                persistenceRequired = true
                const commandID = readString(data.command_id)
                const operationID = readString(data.operation_id)
                const cycle = typeof data.cycle === 'number' ? data.cycle : 0
                const delivery = readString(data.delivery)
                const message = readString(data.message)
                updateStageRun((current) => ({
                  ...current,
                  runtime: {
                    ...current.runtime,
                    phase: 'running',
                    recoveryPaused: false,
                    recoveryAbortAvailable: false,
                    operationId: operationID || current.runtime.operationId,
                    cycle: cycle || current.runtime.cycle,
                    queue: current.runtime.queue.filter((item) => item.command_id !== commandID),
                    connection: 'connected',
                  },
                }))
                if (delivery === 'start_turn') {
                  if (checkpointReplay && message) {
                    liveTurn.prepareTurn(message, liveTurnNavigationAnchorId, 'replace')
                    updateStageRun({ retryMessage: message, rewindTurnId: undefined })
                    setActivity(t('storyStage.activity.thinking'))
                  }
                } else if (message) {
                  liveTurn.prepareTurn(message, liveTurnNavigationAnchorId, 'append')
                  updateStageRun({ retryMessage: message, rewindTurnId: undefined })
                  setActivity(t('storyStage.activity.thinking'))
                }
                break
              }

              case 'interactive_turn_persisted': {
                flushRootNarrative(true)
                enqueueProjectionBatch(true)
                const persisted = data as unknown as InteractiveTurnPersistedEvent
                receivedPersistedTurn = true
                persistenceRequired = false
                if (persisted.turn?.id) liveTurn.bindPersistedTurn(persisted.turn.id)
                const appliedSnapshot = onTurnPersisted(persisted, { replayed: checkpointReplay || persisted.replayed === true })
                persistedSnapshot = appliedSnapshot || persistedSnapshot
                if (appliedSnapshot) {
                  projection.finish()
                  enqueueProjectionBatch(true)
                  setMessages((current) => current.filter((item) => item.kind === 'token_usage'))
                }
                setActivity('')
                break
              }

              case 'rehydrate_required': {
                batcher.discard()
                liveTurn.resetTurn()
                narrativeFilter = createInteractiveNarrativeFilter()
                rootAssistantRawID = ''
                rootAssistantCreatedAt = ''
                if (typeof data.persistence_required === 'boolean') persistenceRequired = data.persistence_required
                persistedSnapshot = undefined
                receivedPersistedTurn = false
                finishedNormally = false
                streamFailed = false
                terminalStatus = readCheckpointStatus(data.status)
                terminalReason = readString(data.terminal_reason) || undefined
                terminalEventReceived = false
                setActivity(t('storyStage.activity.recovering'))
                displayRehydrate = {
                  taskId: readString(data.task_id),
                  cursor: typeof data.cursor === 'number' ? data.cursor : 0,
                  settled: data.settled === true,
                }
                await reader.cancel()
                break streamEvents
              }

              case 'recovery_required': {
                setActivity(t('storyStage.activity.recovering'))
                const recovery = await onRuntimeRecoveryRequired()
                if (recovery?.handoffTaskId) {
                  streamHandoffTaskId = recovery.handoffTaskId
                  await reader.cancel()
                  break streamEvents
                }
                setActivity(t('storyStage.activity.thinking'))
                break
              }

              case 'suspended': {
                flushRootNarrative(true)
                projection.finish()
                enqueueProjectionBatch(true)
                terminalStatus = 'suspended'
                terminalEventReceived = true
                setStageRuntime((current) => ({ ...current, phase: 'suspended', recoveryPaused: true }))
                setActivity(t('chat.runtime.suspended'))
                break
              }

              case 'aborted': {
                abortedReason = readString(data.reason) || readString(data.message) || 'user_requested'
                if (!isUserRequestedAbort(abortedReason)) {
                  setMessages((current) => [...current, errorItem(abortedReason || t('storyStage.activity.aborted'))])
                }
                break
              }

              case 'error': {
                if (data.code === 'agent_runtime.recovery_required') {
                  setActivity(t('storyStage.activity.recovering'))
                  const recovery = await onRuntimeRecoveryRequired()
                  if (recovery?.handoffTaskId) {
                    streamHandoffTaskId = recovery.handoffTaskId
                    await reader.cancel()
                    break streamEvents
                  }
                  setActivity(t('storyStage.activity.thinking'))
                  break
                }
                flushRootNarrative(true)
                projection.finish()
                enqueueProjectionBatch(true)
                setActivity('')
                streamFailed = true
                terminalStatus = 'error'
                const message = withErrorLogID(localizeAgentRuntimeError(data, t('storyStage.activity.unknownError'), t), data)
                terminalReason = message
                terminalEventReceived = true
                setMessages((current) => [...current, errorItem(message)])
                break
              }
            }
            break
          }

          case 'turn.done': {
            flushRootNarrative(true)
            projection.consume(frame)
            enqueueProjectionBatch(true)
            const reason = frame.data?.reason || 'stop'
            if (abortedReason !== undefined) {
              terminalStatus = 'aborted'
              terminalReason = abortedReason
              finishedNormally = false
            } else if (reason === 'suspended' || terminalStatus === 'suspended') {
              terminalStatus = 'suspended'
            } else if (reason !== 'stop') {
              terminalStatus = 'aborted'
              terminalReason = reason
              finishedNormally = false
              if (!isUserRequestedAbort(reason)) {
                setMessages((current) => [...current, errorItem(reason)])
              }
            } else if (persistenceRequired && !streamFailed) {
              terminalStatus = 'done'
              streamFailed = true
              setMessages([errorItem(t('storyStage.activity.persistenceMissing'))])
            } else if (!streamFailed) {
              terminalStatus = 'done'
              finishedNormally = true
            }
            setActivity('')
            terminalEventReceived = true
            break
          }
        }
      }
    } finally {
      batcher.flush()
      try {
        reader.releaseLock()
      } catch {
        // Reader lock may already be released on error or teardown.
      }
    }

    return {
      finishedNormally,
      persistenceRequired,
      persistedSnapshot,
      receivedPersistedTurn,
      streamEventCursor,
      streamFailed,
      terminalReason,
      terminalStatus,
      terminalEventReceived,
      streamHandoffTaskId,
      displayRehydrate,
    }
  }

  return { consume, initialOutcome, settleInactiveProjection }
}

function readString(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function readCheckpointStatus(value: unknown): TaskCheckpointStatus | undefined {
  return value === 'running' || value === 'done' || value === 'aborted' || value === 'error' || value === 'suspended'
    ? value
    : undefined
}

function isUserRequestedAbort(reason?: string) {
  return reason?.trim() === 'user_requested'
}

function errorItem(content: string): AgentTimelineItem {
  return {
    id: `error-${Date.now()}-${Math.random().toString(16).slice(2)}`,
    kind: 'error',
    text: content,
    data: { role: 'error', content },
  }
}

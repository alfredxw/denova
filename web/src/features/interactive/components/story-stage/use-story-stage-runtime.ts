import { useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import { createAgentCommandID, type AgentRuntimeQueuedCommand } from '@/lib/api'
import { localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import type { AgentUIMessage, TimelineStreamEvent } from '@/lib/agent-ui'
import { createAgentDataMessage } from '@/lib/agent-ui-message'
import { agentCommandErrorCode, agentCommandRetryKey, isKnownAgentCommandOutcome, rememberAgentCommandID } from '@/lib/agent-command'
import { attachmentDescriptors, attachmentUploadsRetryIdentity, filesToAttachmentUploads, type ChatAttachmentDescriptor, type ChatAttachmentUpload } from '@/lib/chat-attachments'
import {
  abandonInteractivePendingTurn, compactInteractiveContext, getActiveInteractiveChat,
  sendInteractiveMessage, streamActiveInteractiveChat, submitInteractiveAgentCommand, type ActiveInteractiveChat,
} from '../../api'
import type { InteractiveTurnPersistedEvent, Snapshot } from '../../types'
import { useInteractiveStore, type StoryStageRunState } from '../../stores/interactive-store'
import type { StoryStageRuntimeUpdater, useInteractiveAgentCommands } from '../../use-interactive-agent-commands'
import { abortStoryRunStream, clearStoryRunAbortController, registerStoryRunAbortController, useActiveStoryRunRecovery } from '../../use-active-story-run'
import { isRetryableStoryStageObservationError, isStoryStageProjectionRefreshError, storyStageProjectionFingerprint, waitForStoryStageReconnect } from './story-stage-recovery-transport'
import { createStoryStageStreamConsumer, type LiveTurnIdentity, type StoryStageStreamOutcome } from './story-stage-timeline-consumer'
import type { StoryImagesController } from './use-story-images'
import { isAbortError, parseInlineStyleScenes } from './utils'

const IDLE_RUNTIME_FIELDS = {
  phase: 'idle', recoveryPaused: false, recoveryAbortAvailable: false,
  operationId: '', cycle: 0, activeOutput: undefined, openTools: [],
}

const dataMessage = (type: 'agent-system' | 'agent-error', role: 'system' | 'error', content: string) =>
  createAgentDataMessage({ type, data: { role, content } })

interface UseStoryStageRuntimeOptions {
  storyId: string
  branchId: string
  stageKey: string
  input: string
  editingTurnId?: string
  styleScenes: string[]
  streaming: boolean
  branchTerminal: boolean
  blocked: boolean
  stageRun: StoryStageRunState
  liveTurnNavigationAnchorId: string
  t: TFunction
  interactiveAgentCommands: ReturnType<typeof useInteractiveAgentCommands>
  liveTurn: LiveTurnIdentity
  storyImages: StoryImagesController
  readStageRuntime: () => StoryStageRunState['runtime']
  setStageRuntime: (runtime: StoryStageRuntimeUpdater) => void
  updateStageRun: (updater: Partial<StoryStageRunState> | ((current: StoryStageRunState) => StoryStageRunState)) => void
  setMessages: (updater: AgentUIMessage[] | ((current: AgentUIMessage[]) => AgentUIMessage[])) => void
  onSubmissionAccepted: () => void
  onTurnPersisted: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  onDone: (options?: { silent?: boolean }) => void | Promise<Snapshot | void>
}

/** Coordinates one durable agent operation with its resumable SSE display stream. */
export function useStoryStageRuntime({
  storyId, branchId, stageKey, input, editingTurnId, styleScenes, streaming, branchTerminal, blocked,
  stageRun, liveTurnNavigationAnchorId, t, interactiveAgentCommands, liveTurn, storyImages,
  readStageRuntime, setStageRuntime, updateStageRun, setMessages, onSubmissionAccepted, onTurnPersisted, onDone,
}: UseStoryStageRuntimeOptions) {
  const [commandSubmitting, setCommandSubmitting] = useState(false)
  const [queueActionPendingCommandID, setQueueActionPendingCommandID] = useState('')
  const commandSubmittingRef = useRef(false)
  const initialStartCommandIDsRef = useRef(new Map<string, string>())
  const commandIDsRef = useRef(new Map<string, string>())

  const setActivity = (activityContent: string) => updateStageRun({ activityContent })
  const appendError = (error: unknown) => setMessages((cur) => [...cur, dataMessage('agent-error', 'error', error instanceof Error ? error.message : t('storyStage.activity.runFailed'))])
  const setDisconnectedStreaming = () => updateStageRun((cur) => ({ ...cur, streaming: true, runtime: { ...cur.runtime, connection: 'disconnected' } }))

  const setCommandBusy = (busy: boolean) => {
    commandSubmittingRef.current = busy
    setCommandSubmitting(busy)
  }

  async function withCommandLock<T>(fallback: T, guard: boolean, fn: () => Promise<T>): Promise<T> {
    if (commandSubmittingRef.current || !guard) return fallback
    setCommandBusy(true)
    try { return await fn() } finally { setCommandBusy(false) }
  }

  const streamConsumer = createStoryStageStreamConsumer({
    liveTurn, liveTurnNavigationAnchorId, onRuntimeRecoveryRequired: recoverAttachedRuntime,
    onTurnPersisted, setActivity, setMessages, setStageRuntime, t, updateStageRun,
  })

  useActiveStoryRunRecovery({
    stageKey, storyId, branchId,
    isStreaming: () => Boolean(useInteractiveStore.getState().storyStageRuns[stageKey]?.streaming),
    onResume: resumeActiveStoryRun,
    onProject: (active) => {
      interactiveAgentCommands.project(active, 'disconnected')
      const last = active.last_operation
      if (!active.active && !active.runtime_recoverable && last?.status === 'failed') {
        setMessages((cur) => (cur.length ? cur : [dataMessage('agent-error', 'error', localizeAgentRuntimeReason(last.reason, t('storyStage.activity.runFailed'), t))]))
      }
    },
    onDetach: () => updateStageRun((cur) => ({ ...cur, streaming: false, activityContent: '', runtime: { ...cur.runtime, connection: 'disconnected' } })),
  })

  async function send(override?: {
    message?: string
    rewindTurnId?: string
    attachments?: File[]
    startOpening?: boolean
    resumeAfterSwitch?: boolean
    onSubmissionAccepted?: () => void
  }) {
    const startOpening = override?.startOpening === true
    const resumeAfterSwitch = override?.resumeAfterSwitch === true
    const requestedMessage = (override?.message ?? input).trim()
    const files = override?.attachments || []
    const rewindTurnId = override?.rewindTurnId ?? editingTurnId
    const resumeInterruptionID = !startOpening && (!streaming || resumeAfterSwitch) && !rewindTurnId ? readStageRuntime().pendingInterruptionId.trim() : ''
    const resumeEmpty = Boolean(!startOpening && resumeInterruptionID && !requestedMessage && files.length === 0)
    const message = resumeEmpty ? 'Continue.' : requestedMessage
    const displayMessage = startOpening ? '' : resumeEmpty ? t('chat.input.resume') : requestedMessage
    if ((!message && files.length === 0 && !startOpening) || !storyId || branchTerminal || (blocked && !resumeAfterSwitch) || commandSubmittingRef.current) return false

    const accept = () => { onSubmissionAccepted(); override?.onSubmissionAccepted?.() }
    let attachmentUploads: ChatAttachmentUpload[] = []
    if (files.length) {
      try { attachmentUploads = await filesToAttachmentUploads(files) }
      catch (error) { appendError(error); return false }
    }

    if (!resumeAfterSwitch && (streaming || readStageRuntime().phase === 'suspended')) {
      const runtime = readStageRuntime()
      if (runtime.abortPending || !runtime.operationId || (runtime.phase !== 'suspended' && runtime.connection !== 'connected')) return false
      return withCommandLock(false, true, async () => {
        try {
          await interactiveAgentCommands.followUp({
            message,
            styleScenes: Array.from(new Set([...styleScenes, ...parseInlineStyleScenes(message)])),
            attachments: attachmentUploads,
          })
          accept()
          if (readStageRuntime().phase === 'suspended') interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
          return true
        } catch (error) {
          await reconcileStaleCommandConflict(error)
          appendError(error)
          return false
        }
      })
    }

    if (message === '/compact' && attachmentUploads.length === 0) {
      const accepted = await compactCurrentContext()
      if (accepted) accept()
      return accepted
    }

    const mergedStyleScenes = startOpening ? [] : Array.from(new Set([...styleScenes, ...parseInlineStyleScenes(message)]))
    setCommandBusy(true)
    prepareLiveRun(displayMessage, rewindTurnId, attachmentDescriptors(files), startOpening)
    const abortController = new AbortController()
    registerStoryRunAbortController(stageKey, abortController)
    const request = {
      mode: 'story' as const, story_id: storyId, branch: branchId,
      ...(startOpening ? { start_opening: true } : { message }),
      resume_interruption_id: resumeInterruptionID || undefined,
      attachments: attachmentUploads,
      style_scenes: mergedStyleScenes,
      regenerate_from_turn_id: rewindTurnId || undefined,
    }
    const retryKey = agentCommandRetryKey('', 'start_turn', { ...request, attachments: attachmentUploadsRetryIdentity(attachmentUploads) })
    const commandID = rememberAgentCommandID(initialStartCommandIDsRef.current, retryKey, createAgentCommandID)
    try {
      const stream = await sendInteractiveMessage({ ...request, command_id: commandID, signal: abortController.signal })
      initialStartCommandIDsRef.current.delete(retryKey)
      accept()
      setCommandBusy(false)
      const outcome = await observeStream(stream, abortController)
      if (outcome.terminalEventReceived) { await completeStream(outcome); finishRun(abortController) }
      return true
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) initialStartCommandIDsRef.current.delete(retryKey)
      handleStreamError(error)
      if (agentCommandErrorCode(error) === 'agent_runtime.operation_paused') {
        try { interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected') }
        catch (e) { console.warn('[interactive-stage] Failed to project the paused game turn', e) }
      }
      finishRun(abortController)
      return false
    }
  }

  async function reconcileStaleCommandConflict(error: unknown) {
    const code = agentCommandErrorCode(error)
    if (code !== 'agent_runtime.invalid_phase' && code !== 'agent_runtime.target_operation_mismatch') return false
    try {
      const projected = await getActiveInteractiveChat(storyId, branchId)
      interactiveAgentCommands.project(projected, projected.active ? 'connected' : 'disconnected')
      if (!projected.active && !projected.runtime_recoverable) {
        abortStoryRunStream(stageKey)
        updateStageRun((cur) => ({ ...cur, streaming: false, runtime: { ...cur.runtime, ...IDLE_RUNTIME_FIELDS, connection: 'disconnected', streamEventCursor: '', abortPending: false } }))
        liveTurn.endRun()
        setActivity('')
        await onDone({ silent: true })
        return true
      }
    } catch (refreshError) {
      console.warn('[interactive-stage] Failed to reconcile stale command conflict', refreshError)
    }
    return false
  }

  const stop = () => withCommandLock(undefined, !stageRun.runtime.abortPending, async () => {
    setActivity(t('storyStage.activity.aborting'))
    try {
      const outcome = await interactiveAgentCommands.abort()
      const recoveryTaskID = outcome.receipt && 'task_id' in outcome.receipt ? String(outcome.receipt.task_id || '').trim() : ''
      if (recoveryTaskID) {
        const projected = await getActiveInteractiveChat(storyId, branchId)
        const controller = new AbortController()
        registerStoryRunAbortController(stageKey, controller)
        void resumeActiveStoryRun({ ...projected, task_id: recoveryTaskID, runtime_recoverable: false }, controller, () => controller.signal.aborted).catch(appendError)
      }
    } catch (error) {
      setActivity('')
      if (!(await reconcileStaleCommandConflict(error))) appendError(error)
    }
  })

  const submitQueuedControl = (item: AgentRuntimeQueuedCommand, action: 'steer' | 'cancel') =>
    withCommandLock(false, !stageRun.runtime.abortPending, async () => {
      setQueueActionPendingCommandID(item.command_id)
      try {
        if (action === 'steer') await interactiveAgentCommands.steerQueued(item)
        else await interactiveAgentCommands.cancelQueued(item)
        if (readStageRuntime().phase === 'suspended') interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
        return true
      } catch (error) {
        appendError(error)
        return false
      } finally {
        setQueueActionPendingCommandID('')
      }
    })

  async function compactCurrentContext() {
    if (!storyId || streaming) return false
    updateStageRun({ streaming: true, activityContent: t('chat.contextCompaction.status.running') })
    setMessages([])
    try {
      await compactInteractiveContext(storyId, branchId)
      await onDone()
      setMessages([])
      return true
    } catch (error) {
      setMessages([dataMessage('agent-error', 'error', error instanceof Error ? error.message : t('storyStage.contextCompaction.failed'))])
      return false
    } finally {
      updateStageRun({ streaming: false, activityContent: '' })
    }
  }

  async function resumeActiveStoryRun(active: ActiveInteractiveChat, abortController: AbortController, isDisposed: () => boolean) {
    const previousRuntime = readStageRuntime()
    prepareLiveRun(active.message?.trim() || '', active.regenerate_from_turn_id, active.attachments)
    try {
      if (active.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
      const recovered = await interactiveAgentCommands.recover(active)
      if (isDisposed()) return
      const taskId = recovered.task_id?.trim()
      if (!taskId) throw new Error(t('chat.runtime.operationUnavailable'))
      const sameOp = Boolean(recovered.active_operation_id && recovered.active_operation_id === previousRuntime.operationId)
      interactiveAgentCommands.project(recovered, 'connecting')
      if (sameOp) setStageRuntime((cur) => ({ ...cur, streamEventCursor: previousRuntime.streamEventCursor, abortPending: previousRuntime.abortPending }))
      const stream = await streamActiveInteractiveChat({ storyId, branchId, taskId, after: sameOp ? previousRuntime.streamEventCursor || undefined : undefined, signal: abortController.signal })
      if (isDisposed()) return
      interactiveAgentCommands.project(recovered, 'connected')
      setActivity(t('storyStage.activity.thinking'))
      const outcome = await observeStream(stream, abortController, isDisposed)
      if (outcome.terminalEventReceived) { await completeStream(outcome); finishRun(abortController) }
    } catch (error) {
      if (!isDisposed() && !isAbortError(error)) {
        if (isRetryableStoryStageObservationError(error)) {
          setDisconnectedStreaming()
          setActivity(t('storyStage.activity.recovering'))
          throw error
        }
        handleStreamError(error)
        finishRun(abortController)
      }
    }
  }

  async function recoverAttachedRuntime() {
    let failedProjection = ''
    while (true) {
      const projected = await getActiveInteractiveChat(storyId, branchId)
      const fingerprint = storyStageProjectionFingerprint(projected)
      if (!projected.runtime_recoverable || !projected.recovery_paused || fingerprint === failedProjection) {
        interactiveAgentCommands.project(projected, 'connected')
        return
      }
      const taskId = projected.task_id?.trim() || ''
      try {
        const recovered = await interactiveAgentCommands.recover(projected)
        const recoveredTaskId = recovered.task_id?.trim() || ''
        if (taskId && projected.active && recoveredTaskId && taskId !== recoveredTaskId) throw new Error(t('chat.runtime.operationChanged'))
        if (recoveredTaskId && recoveredTaskId !== taskId) {
          interactiveAgentCommands.project(recovered, 'connecting')
          return { handoffTaskId: recoveredTaskId }
        }
        interactiveAgentCommands.project(recovered, 'connected')
        return
      } catch (error) {
        if (!isStoryStageProjectionRefreshError(error)) throw error
        failedProjection = fingerprint
      }
    }
  }

  async function retryWithReconnect<T>(
    abortController: AbortController,
    isDisposed: () => boolean,
    warnMsg: string,
    step: () => Promise<{ done: true; value: T } | { done: false }>,
    onRetryError?: (error: unknown) => boolean | void,
  ): Promise<T | undefined> {
    let attempt = 0
    while (!abortController.signal.aborted && !isDisposed()) {
      try {
        const res = await step()
        if (res.done) return res.value
      } catch (error) {
        if (isAbortError(error) || abortController.signal.aborted || isDisposed()) throw error
        if (onRetryError?.(error) === true) continue
        console.warn(warnMsg, error)
        await waitForStoryStageReconnect(abortController.signal, isDisposed, attempt++)
      }
    }
    return undefined
  }

  async function observeStream(
    initialStream: ReadableStream<TimelineStreamEvent>,
    abortController: AbortController,
    isDisposed: () => boolean = () => false,
  ): Promise<StoryStageStreamOutcome> {
    let stream = initialStream
    let progress = streamConsumer.initialOutcome(readStageRuntime().streamEventCursor)
    let lastImmediateRetry = ''

    while (!abortController.signal.aborted && !isDisposed()) {
      progress = await streamConsumer.consume(stream, progress)
      if (progress.terminalEventReceived) return progress

      if (progress.displayRehydrate) {
        const rehydrate = progress.displayRehydrate
        setActivity(t('storyStage.activity.recovering'))
        await retryWithReconnect(
          abortController, isDisposed,
          '[interactive-stage] Failed to restore canonical story history; preserving runtime state for retry',
          async () => { await onDone({ silent: true }); return { done: true, value: undefined } },
          () => { setDisconnectedStreaming() },
        )
        if (abortController.signal.aborted || isDisposed()) return progress
        setMessages((cur) => [...cur, dataMessage('agent-system', 'system', t('storyStage.activity.rehydrateRequired'))])
        progress = { ...progress, displayRehydrate: undefined, streamEventCursor: String(rehydrate.cursor) }
        setStageRuntime((cur) => ({ ...cur, connection: rehydrate.settled ? 'disconnected' : 'connecting', streamEventCursor: String(rehydrate.cursor) }))
        if (rehydrate.settled) return streamConsumer.settleInactiveProjection(progress)

        const nextStream = await retryWithReconnect(
          abortController, isDisposed,
          '[interactive-stage] Failed to restore the display suffix for the same task; preserving runtime state for retry',
          async () => {
            const s = await streamActiveInteractiveChat({ storyId, branchId, taskId: rehydrate.taskId, after: String(rehydrate.cursor), signal: abortController.signal })
            setStageRuntime((cur) => ({ ...cur, connection: 'connected' }))
            setActivity(t('storyStage.activity.thinking'))
            return { done: true, value: s }
          },
          () => { setStageRuntime((cur) => ({ ...cur, connection: 'disconnected' })) },
        )
        if (nextStream) stream = nextStream
        continue
      }

      if (progress.streamHandoffTaskId) {
        const taskId = progress.streamHandoffTaskId
        progress = { ...progress, streamEventCursor: '', streamHandoffTaskId: undefined }
        setStageRuntime((cur) => ({ ...cur, connection: 'connecting', streamEventCursor: '' }))
        stream = await streamActiveInteractiveChat({ storyId, branchId, taskId, signal: abortController.signal })
        setStageRuntime((cur) => ({ ...cur, connection: 'connected' }))
        setActivity(t('storyStage.activity.thinking'))
        continue
      }

      setDisconnectedStreaming()
      setActivity(t('storyStage.activity.reconnecting'))
      let currentFingerprint = ''
      const reconnected = await retryWithReconnect<{ settled: true } | { settled: false; stream: ReadableStream<TimelineStreamEvent> }>(
        abortController, isDisposed,
        '[interactive-stage] Interactive stream reconnection failed; preserving runtime state until the next attempt',
        async () => {
          const projected = await getActiveInteractiveChat(storyId, branchId)
          currentFingerprint = storyStageProjectionFingerprint(projected)
          if (projected.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
          const active = await interactiveAgentCommands.recover(projected)
          if (!active.active || !active.task_id?.trim()) return { done: true, value: { settled: true as const } }
          interactiveAgentCommands.project(active, 'connecting')
          const nextStream = await streamActiveInteractiveChat({ storyId, branchId, taskId: active.task_id, after: progress.streamEventCursor || undefined, signal: abortController.signal })
          interactiveAgentCommands.project(active, 'connected')
          setActivity(t('storyStage.activity.thinking'))
          return { done: true, value: { settled: false as const, stream: nextStream } }
        },
        (error) => {
          if (isStoryStageProjectionRefreshError(error) && currentFingerprint && currentFingerprint !== lastImmediateRetry) {
            lastImmediateRetry = currentFingerprint
            return true
          }
          return false
        },
      )
      if (!reconnected) break
      if (reconnected.settled) return streamConsumer.settleInactiveProjection(progress)
      stream = reconnected.stream
    }
    return progress
  }

  function prepareLiveRun(message: string, rewindTurnId?: string, attachments: ChatAttachmentDescriptor[] = [], modelOnly = false) {
    setActivity(message || modelOnly ? t('storyStage.activity.thinking') : t('storyStage.activity.recovering'))
    if (message || attachments.length > 0) {
      liveTurn.prepareTurn(message, liveTurnNavigationAnchorId, 'replace', attachments)
      updateStageRun({ rewindTurnId: rewindTurnId || undefined, retryMessage: message })
    } else if (modelOnly) {
      liveTurn.resetTurn()
    }
    liveTurn.beginStage(stageKey)
    updateStageRun((cur) => ({
      ...cur,
      streaming: true,
      runtime: { ...cur.runtime, ...IDLE_RUNTIME_FIELDS, streamEventCursor: '', phase: 'running', connection: 'connected', abortPending: false },
    }))
  }

  async function completeStream({ finishedNormally, receivedPersistedTurn, persistedSnapshot }: StoryStageStreamOutcome) {
    let nextSnapshot: Snapshot | void = persistedSnapshot
    try {
      if (persistedSnapshot) {
        void Promise.resolve(onDone({ silent: true })).catch((e) => console.warn('[interactive-stage] Silent interactive snapshot refresh failed', e))
      } else {
        nextSnapshot = await onDone(receivedPersistedTurn ? { silent: true } : undefined)
      }
    } finally {
      try { interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected') }
      catch (e) { console.warn('[interactive-stage] Failed to refresh the settled game Agent projection', e) }
    }
    if (finishedNormally) await storyImages.maybeGenerateAutomatically(nextSnapshot)
  }

  const suspend = () => withCommandLock(undefined, Boolean(stageRun.runtime.operationId), async () => {
    const key = agentCommandRetryKey(stageRun.runtime.operationId, 'suspend', {})
    try {
      const commandId = rememberAgentCommandID(commandIDsRef.current, key, createAgentCommandID)
      await submitInteractiveAgentCommand({ type: 'suspend', commandId, targetOperationId: stageRun.runtime.operationId, storyId, branchId })
      commandIDsRef.current.delete(key)
      interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId))
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) commandIDsRef.current.delete(key)
      if (!(await reconcileStaleCommandConflict(error))) appendError(error)
    }
  })

  const resumeTask = async () => {
    if (commandSubmittingRef.current) return
    setCommandBusy(true)
    try {
      const active = await getActiveInteractiveChat(storyId, branchId)
      if (!active.runtime_recoverable && !active.active && active.pending_interruption_id) {
        interactiveAgentCommands.project(active, 'disconnected')
        setCommandBusy(false)
        await send({ message: '', resumeAfterSwitch: true })
        return
      }
      const recovered = await interactiveAgentCommands.recover(active, true)
      setStageRuntime((cur) => ({ ...cur, streamEventCursor: '' }))
      const controller = new AbortController()
      registerStoryRunAbortController(stageKey, controller)
      void resumeActiveStoryRun(recovered, controller, () => controller.signal.aborted).catch(appendError)
    } catch (error) {
      appendError(error)
    } finally {
      setCommandBusy(false)
    }
  }

  const abandonPendingTurn = () => withCommandLock(undefined, Boolean(storyId), async () => {
    try {
      const current = await getActiveInteractiveChat(storyId, branchId)
      const interruptionID = current.pending_interruption_id?.trim()
      if (!interruptionID || current.active || current.phase !== 'idle') throw new Error(t('chat.runtime.operationChanged'))
      await abandonInteractivePendingTurn(storyId, branchId, interruptionID)
      interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
      await onDone({ silent: true })
    } catch (error) {
      appendError(error)
    }
  })

  function handleStreamError(error: unknown) {
    setMessages((cur) => cur.map((item) => (
      item.streaming
        ? { ...item, streaming: false, ...(item.kind === 'tool' && item.status === 'running' ? { status: isAbortError(error) ? 'cancelled' : 'success' } : {}) }
        : item
    )))
    setActivity('')
    if (!isAbortError(error)) appendError(error)
  }

  function finishRun(abortController: AbortController) {
    if (!clearStoryRunAbortController(stageKey, abortController)) return
    updateStageRun((cur) => ({
      ...cur,
      streaming: false,
      runtime: {
        ...cur.runtime,
        ...(cur.runtime.phase === 'suspended' ? {} : IDLE_RUNTIME_FIELDS),
        connection: 'disconnected', streamEventCursor: '', abortPending: false,
      },
    }))
    setCommandBusy(false)
    liveTurn.endRun()
    setActivity('')
  }

  return {
    commandSubmitting,
    queueActionPendingCommandID,
    abandonPendingTurn,
    send,
    steerQueuedCommand: (item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'steer'),
    deleteQueuedCommand: (item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'cancel'),
    stop,
    suspend,
    resumeTask,
  }
}

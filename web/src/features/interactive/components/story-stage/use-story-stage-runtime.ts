import { useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import { createAgentCommandID, type AgentRuntimeQueuedCommand } from '@/lib/api'
import { localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import type { AgentUIMessage, TimelineStreamEvent } from '@/lib/agent-ui'
import { createAgentDataMessage } from '@/lib/agent-ui-message'
import { agentCommandErrorCode, agentCommandRetryKey, isKnownAgentCommandOutcome, rememberAgentCommandID } from '@/lib/agent-command'
import {
  compactInteractiveContext,
  abandonInteractivePendingTurn,
  getActiveInteractiveChat,
  sendInteractiveMessage,
  streamActiveInteractiveChat,
  submitInteractiveAgentCommand,
  type ActiveInteractiveChat,
} from '../../api'
import type { InteractiveTurnPersistedEvent, Snapshot } from '../../types'
import type { StoryStageRunState } from '../../stores/interactive-store'
import { useInteractiveStore } from '../../stores/interactive-store'
import type { StoryStageRuntimeUpdater } from '../../use-interactive-agent-commands'
import {
  abortStoryRunStream,
  clearStoryRunAbortController,
  registerStoryRunAbortController,
  useActiveStoryRunRecovery,
} from '../../use-active-story-run'
import type { useInteractiveAgentCommands } from '../../use-interactive-agent-commands'
import { isAbortError, parseInlineStyleScenes } from './utils'
import type { StoryImagesController } from './use-story-images'
import { attachmentDescriptors, attachmentUploadsRetryIdentity, filesToAttachmentUploads, type ChatAttachmentDescriptor, type ChatAttachmentUpload } from '@/lib/chat-attachments'
import { createStoryStageStreamConsumer, type LiveTurnIdentity, type StoryStageStreamOutcome } from './story-stage-timeline-consumer'
import {
  isRetryableStoryStageObservationError,
  isStoryStageProjectionRefreshError,
  storyStageProjectionFingerprint,
  waitForStoryStageReconnect,
} from './story-stage-recovery-transport'

type InteractiveAgentCommands = ReturnType<typeof useInteractiveAgentCommands>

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
  interactiveAgentCommands: InteractiveAgentCommands
  liveTurn: LiveTurnIdentity
  storyImages: StoryImagesController
  readStageRuntime: () => StoryStageRunState['runtime']
  setStageRuntime: (runtime: StoryStageRuntimeUpdater) => void
  updateStageRun: (updater: Partial<StoryStageRunState> | ((current: StoryStageRunState) => StoryStageRunState)) => void
  setStreaming: (value: boolean) => void
  setActivity: (content: string) => void
  setMessages: (updater: AgentUIMessage[] | ((current: AgentUIMessage[]) => AgentUIMessage[])) => void
  onSubmissionAccepted: () => void
  onTurnPersisted: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  onDone: (options?: { silent?: boolean }) => void | Promise<Snapshot | void>
}

// Coordinates one durable agent operation with its resumable SSE display stream.
// Root game turns are admitted while idle; active-run input becomes a durable
// Follow Up that can be steered from the projected queue. This hook also owns
// transport recovery, abort, event projection and terminal settlement.
export function useStoryStageRuntime({
  storyId,
  branchId,
  stageKey,
  input,
  editingTurnId,
  styleScenes,
  streaming,
  branchTerminal,
  blocked,
  stageRun,
  liveTurnNavigationAnchorId,
  t,
  interactiveAgentCommands,
  liveTurn,
  storyImages,
  readStageRuntime,
  setStageRuntime,
  updateStageRun,
  setStreaming,
  setActivity,
  setMessages,
  onSubmissionAccepted,
  onTurnPersisted,
  onDone,
}: UseStoryStageRuntimeOptions) {
  const [commandSubmitting, setCommandSubmitting] = useState(false)
  const [queueActionPendingCommandID, setQueueActionPendingCommandID] = useState('')
  const commandSubmittingRef = useRef(false)
  const initialStartCommandIDsRef = useRef(new Map<string, string>())
  const commandIDsRef = useRef(new Map<string, string>())
  const streamConsumer = createStoryStageStreamConsumer({
    liveTurn,
    liveTurnNavigationAnchorId,
    onRuntimeRecoveryRequired: recoverAttachedRuntime,
    onTurnPersisted,
    setActivity,
    setMessages,
    setStageRuntime,
    t,
    updateStageRun,
  })

  useActiveStoryRunRecovery({
    stageKey,
    storyId,
    branchId,
    isStreaming: () => Boolean(useInteractiveStore.getState().storyStageRuns[stageKey]?.streaming),
    onResume: resumeActiveStoryRun,
    onProject: (active) => {
      interactiveAgentCommands.project(active, 'disconnected')
      const last = active.last_operation
      if (!active.active && !active.runtime_recoverable && last?.status === 'failed') {
        // A settled failure lives in the journal even when there is no SSE
        // replay to attach. Restore it only into an empty cold display.
        setMessages(current => current.length ? current : [
          errorMessage(localizeAgentRuntimeReason(last.reason, t('storyStage.activity.runFailed'), t)),
        ])
      }
    },
    onDetach: () =>
      updateStageRun((current) => ({
        ...current,
        streaming: false,
        activityContent: '',
        runtime: { ...current.runtime, connection: 'disconnected' },
      })),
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
    const resumeFromEmptyComposer = Boolean(!startOpening && resumeInterruptionID && !requestedMessage && files.length === 0)
    const message = resumeFromEmptyComposer ? 'Continue.' : requestedMessage
    const displayMessage = startOpening ? '' : resumeFromEmptyComposer ? t('chat.input.resume') : requestedMessage
    if ((!message && files.length === 0 && !startOpening) || !storyId || branchTerminal || (blocked && !resumeAfterSwitch) || commandSubmittingRef.current) return false
    const accept = () => {
      onSubmissionAccepted()
      override?.onSubmissionAccepted?.()
    }
    let attachmentUploads: ChatAttachmentUpload[] = []
    if (files.length) {
      try {
        attachmentUploads = await filesToAttachmentUploads(files)
      } catch (error) {
        appendError(error)
        return false
      }
    }
    if (!resumeAfterSwitch && (streaming || readStageRuntime().phase === 'suspended')) {
      const runtime = readStageRuntime()
      if (runtime.abortPending || !runtime.operationId || (runtime.phase !== 'suspended' && runtime.connection !== 'connected')) return false
      return submitFollowUp(message, attachmentUploads, accept)
    }
    if (message === '/compact' && attachmentUploads.length === 0) {
      const accepted = await compactCurrentContext()
      if (accepted) accept()
      return accepted
    }
    const inlineStyleScenes = startOpening ? [] : parseInlineStyleScenes(message)
    const mergedStyleScenes = Array.from(new Set([...styleScenes, ...inlineStyleScenes]))
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    prepareLiveRun(displayMessage, rewindTurnId, attachmentDescriptors(files), startOpening)
    const abortController = new AbortController()
    registerStoryRunAbortController(stageKey, abortController)
    const request = {
      mode: 'story' as const,
      story_id: storyId,
      branch: branchId,
      ...(startOpening ? { start_opening: true } : { message }),
      resume_interruption_id: resumeInterruptionID || undefined,
      attachments: attachmentUploads,
      style_scenes: mergedStyleScenes,
      regenerate_from_turn_id: rewindTurnId || undefined,
    }
    const retryKey = agentCommandRetryKey('', 'start_turn', {
      ...request,
      attachments: attachmentUploadsRetryIdentity(attachmentUploads),
    })
    const commandID = rememberAgentCommandID(initialStartCommandIDsRef.current, retryKey, createAgentCommandID)
    try {
      const stream = await sendInteractiveMessage({
        ...request,
        command_id: commandID,
        signal: abortController.signal,
      })
      initialStartCommandIDsRef.current.delete(retryKey)
      accept()
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
      const outcome = await observeStream(stream, abortController)
      if (outcome.terminalEventReceived) {
        await completeStream(outcome)
        finishRun(abortController)
      }
      return true
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) initialStartCommandIDsRef.current.delete(retryKey)
      handleStreamError(error)
      if (agentCommandErrorCode(error) === 'agent_runtime.operation_paused') {
        // The rejected input belongs to a suspended turn: project that pause so
        // the composer offers its recovery actions instead of another send.
        try {
          interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
        } catch (refreshError) {
          console.warn('[interactive-stage] Failed to project the paused game turn', refreshError)
        }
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
        updateStageRun((current) => ({
          ...current,
          streaming: false,
          runtime: {
            ...current.runtime,
            phase: 'idle',
            recoveryPaused: false,
            recoveryAbortAvailable: false,
            operationId: '',
            cycle: 0,
            activeOutput: undefined,
            openTools: [],
            connection: 'disconnected',
            streamEventCursor: '',
            abortPending: false,
          },
        }))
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

  async function submitFollowUp(message: string, attachments: ChatAttachmentUpload[], accept: () => void) {
    const inlineStyleScenes = parseInlineStyleScenes(message)
    const mergedStyleScenes = Array.from(new Set([...styleScenes, ...inlineStyleScenes]))
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    try {
      await interactiveAgentCommands.followUp({ message, styleScenes: mergedStyleScenes, attachments })
      accept()
      if (readStageRuntime().phase === 'suspended') interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
      return true
    } catch (error) {
      await reconcileStaleCommandConflict(error)
      appendError(error)
      return false
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }

  async function stop() {
    if (commandSubmittingRef.current || stageRun.runtime.abortPending) return
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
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
      if (!(await reconcileStaleCommandConflict(error))) {
        appendError(error)
      }
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }

  async function steerQueuedCommand(item: AgentRuntimeQueuedCommand) {
    return submitQueuedControl(item, 'steer')
  }

  async function deleteQueuedCommand(item: AgentRuntimeQueuedCommand) {
    return submitQueuedControl(item, 'cancel')
  }

  async function submitQueuedControl(item: AgentRuntimeQueuedCommand, action: 'steer' | 'cancel') {
    if (commandSubmittingRef.current || stageRun.runtime.abortPending) return false
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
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
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
      setQueueActionPendingCommandID('')
    }
  }

  async function compactCurrentContext() {
    if (!storyId || streaming) return false
    setStreaming(true)
    setActivity(t('chat.contextCompaction.status.running'))
    setMessages([])
    try {
      await compactInteractiveContext(storyId, branchId)
      await onDone()
      // Completed maintenance is projected from the canonical Story journal.
      setMessages([])
      return true
    } catch (error) {
      setMessages([
        errorMessage(error instanceof Error ? error.message : t('storyStage.contextCompaction.failed')),
      ])
      return false
    } finally {
      setStreaming(false)
      setActivity('')
    }
  }

  async function resumeActiveStoryRun(active: ActiveInteractiveChat, abortController: AbortController, isDisposed: () => boolean) {
    const message = active.message?.trim() || ''
    const previousRuntime = readStageRuntime()
    prepareLiveRun(message, active.regenerate_from_turn_id, active.attachments)
    try {
      if (active.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
      const recovered = await interactiveAgentCommands.recover(active)
      if (isDisposed()) return
      const taskId = recovered.task_id?.trim()
      if (!taskId) throw new Error(t('chat.runtime.operationUnavailable'))
      const sameOperation = Boolean(recovered.active_operation_id && recovered.active_operation_id === previousRuntime.operationId)
      interactiveAgentCommands.project(recovered, 'connecting')
      if (sameOperation) {
        setStageRuntime((current) => ({
          ...current,
          streamEventCursor: previousRuntime.streamEventCursor,
          abortPending: previousRuntime.abortPending,
        }))
      }
      const stream = await streamActiveInteractiveChat({
        storyId,
        branchId,
        taskId,
        after: sameOperation ? previousRuntime.streamEventCursor || undefined : undefined,
        signal: abortController.signal,
      })
      if (isDisposed()) return
      interactiveAgentCommands.project(recovered, 'connected')
      setActivity(t('storyStage.activity.thinking'))
      const outcome = await observeStream(stream, abortController, isDisposed)
      if (outcome.terminalEventReceived) {
        await completeStream(outcome)
        finishRun(abortController)
      }
    } catch (error) {
      if (!isDisposed() && !isAbortError(error)) {
        if (isRetryableStoryStageObservationError(error)) {
          updateStageRun((current) => ({
            ...current,
            streaming: true,
            runtime: { ...current.runtime, connection: 'disconnected' },
          }))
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
      const projectionFingerprint = storyStageProjectionFingerprint(projected)
      if (!projected.runtime_recoverable || !projected.recovery_paused) {
        interactiveAgentCommands.project(projected, 'connected')
        return
      }
      // A concurrent tab can advance the same Task between GET and POST. Retry
      // immediately only when the authoritative projection changed; observing
      // the same failed identity twice means this reader should keep waiting
      // for a later control event instead of spinning or terminating the run.
      if (projectionFingerprint === failedProjection) {
        interactiveAgentCommands.project(projected, 'connected')
        return
      }
      const taskId = projected.task_id?.trim() || ''
      try {
        const recovered = await interactiveAgentCommands.recover(projected)
        const recoveredTaskId = recovered.task_id?.trim() || ''
        // `stream_attached` can describe a retained, already-finished display
        // Task. Only an actually active Task owns the live recovery observer
        // strongly enough to require a stable identity across this POST.
        const attachedTaskMustRemainStable = Boolean(taskId && projected.active)
        if (attachedTaskMustRemainStable && recoveredTaskId && taskId !== recoveredTaskId) {
          throw new Error(t('chat.runtime.operationChanged'))
        }
        if (recoveredTaskId && recoveredTaskId !== taskId) {
          interactiveAgentCommands.project(recovered, 'connecting')
          return { handoffTaskId: recoveredTaskId }
        }
        interactiveAgentCommands.project(recovered, 'connected')
        return
      } catch (error) {
        if (!isStoryStageProjectionRefreshError(error)) throw error
        failedProjection = projectionFingerprint
      }
    }
  }

  async function observeStream(
    initialStream: ReadableStream<TimelineStreamEvent>,
    abortController: AbortController,
    isDisposed: () => boolean = () => false,
  ): Promise<StoryStageStreamOutcome> {
    let stream = initialStream
    let progress = streamConsumer.initialOutcome(readStageRuntime().streamEventCursor)
    let lastImmediateReconnectRetry = ''
    while (!abortController.signal.aborted && !isDisposed()) {
      progress = await streamConsumer.consume(stream, progress)
      if (progress.terminalEventReceived) return progress
      if (progress.displayRehydrate) {
        const rehydrate = progress.displayRehydrate
        setActivity(t('storyStage.activity.recovering'))
        let historyRetryAttempt = 0
        while (!abortController.signal.aborted && !isDisposed()) {
          try {
            await onDone({ silent: true })
            break
          } catch (error) {
            if (isAbortError(error) || abortController.signal.aborted || isDisposed()) throw error
            console.warn('[interactive-stage] Failed to restore canonical story history; preserving runtime state for retry', error)
            updateStageRun((current) => ({
              ...current,
              streaming: true,
              runtime: { ...current.runtime, connection: 'disconnected' },
            }))
            await waitForStoryStageReconnect(abortController.signal, isDisposed, historyRetryAttempt)
            historyRetryAttempt += 1
          }
        }
        if (abortController.signal.aborted || isDisposed()) return progress
        setMessages((current) => [
          ...current,
          systemMessage(t('storyStage.activity.rehydrateRequired')),
        ])
        progress = {
          ...progress,
          displayRehydrate: undefined,
          streamEventCursor: String(rehydrate.cursor),
        }
        setStageRuntime((current) => ({
          ...current,
          connection: rehydrate.settled ? 'disconnected' : 'connecting',
          streamEventCursor: String(rehydrate.cursor),
        }))
        if (rehydrate.settled) {
          return streamConsumer.settleInactiveProjection(progress)
        }
        let suffixRetryAttempt = 0
        while (!abortController.signal.aborted && !isDisposed()) {
          try {
            stream = await streamActiveInteractiveChat({
              storyId,
              branchId,
              taskId: rehydrate.taskId,
              after: String(rehydrate.cursor),
              signal: abortController.signal,
            })
            setStageRuntime((current) => ({
              ...current,
              connection: 'connected',
            }))
            setActivity(t('storyStage.activity.thinking'))
            break
          } catch (error) {
            if (isAbortError(error) || abortController.signal.aborted || isDisposed()) throw error
            console.warn('[interactive-stage] Failed to restore the display suffix for the same task; preserving runtime state for retry', error)
            setStageRuntime((current) => ({
              ...current,
              connection: 'disconnected',
            }))
            await waitForStoryStageReconnect(abortController.signal, isDisposed, suffixRetryAttempt)
            suffixRetryAttempt += 1
          }
        }
        continue
      }
      if (progress.streamHandoffTaskId) {
        const taskId = progress.streamHandoffTaskId
        progress = {
          ...progress,
          streamEventCursor: '',
          streamHandoffTaskId: undefined,
        }
        setStageRuntime((current) => ({
          ...current,
          connection: 'connecting',
          streamEventCursor: '',
        }))
        stream = await streamActiveInteractiveChat({
          storyId,
          branchId,
          taskId,
          signal: abortController.signal,
        })
        setStageRuntime((current) => ({ ...current, connection: 'connected' }))
        setActivity(t('storyStage.activity.thinking'))
        continue
      }
      updateStageRun((current) => ({
        ...current,
        streaming: true,
        runtime: { ...current.runtime, connection: 'disconnected' },
      }))
      setActivity(t('storyStage.activity.reconnecting'))
      let reconnectAttempt = 0
      while (!abortController.signal.aborted && !isDisposed()) {
        let projectionFingerprint = ''
        try {
          const projected = await getActiveInteractiveChat(storyId, branchId)
          projectionFingerprint = storyStageProjectionFingerprint(projected)
          if (projected.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
          const active = await interactiveAgentCommands.recover(projected)
          if (!active.active || !active.task_id?.trim()) {
            return streamConsumer.settleInactiveProjection(progress)
          }
          interactiveAgentCommands.project(active, 'connecting')
          stream = await streamActiveInteractiveChat({
            storyId,
            branchId,
            taskId: active.task_id,
            after: progress.streamEventCursor || undefined,
            signal: abortController.signal,
          })
          interactiveAgentCommands.project(active, 'connected')
          setActivity(t('storyStage.activity.thinking'))
          break
        } catch (error) {
          if (isAbortError(error) || abortController.signal.aborted || isDisposed()) throw error
          if (isStoryStageProjectionRefreshError(error) && projectionFingerprint && projectionFingerprint !== lastImmediateReconnectRetry) {
            lastImmediateReconnectRetry = projectionFingerprint
            continue
          }
          console.warn('[interactive-stage] Interactive stream reconnection failed; preserving runtime state until the next attempt', error)
          await waitForStoryStageReconnect(abortController.signal, isDisposed, reconnectAttempt)
          reconnectAttempt += 1
        }
      }
    }
    return progress
  }

  function prepareLiveRun(message: string, rewindTurnId?: string, attachments: ChatAttachmentDescriptor[] = [], modelOnly = false) {
    setActivity(message || modelOnly ? t('storyStage.activity.thinking') : t('storyStage.activity.recovering'))
    if (message || attachments.length > 0) {
      liveTurn.prepareTurn(message, liveTurnNavigationAnchorId, 'replace', attachments)
      updateStageRun({
        rewindTurnId: rewindTurnId || undefined,
        retryMessage: message,
      })
    } else if (modelOnly) {
      // An opening has no user message to display, but a retried opening must
      // still replace the abandoned attempt instead of appending to it.
      liveTurn.resetTurn()
    }
    liveTurn.beginStage(stageKey)
    updateStageRun((current) => ({
      ...current,
      streaming: true,
      runtime: {
        ...current.runtime,
        streamEventCursor: '',
        phase: 'running',
        recoveryPaused: false,
        recoveryAbortAvailable: false,
        operationId: '',
        cycle: 0,
        openTools: [],
        connection: 'connected',
        abortPending: false,
      },
    }))
  }

  async function completeStream({ finishedNormally, receivedPersistedTurn, persistedSnapshot }: StoryStageStreamOutcome) {
    let nextSnapshot: Snapshot | void = persistedSnapshot
    try {
      if (persistedSnapshot) {
        void Promise.resolve(onDone({ silent: true })).catch((error) => console.warn('[interactive-stage] Silent interactive snapshot refresh failed', error))
      } else {
        nextSnapshot = await onDone(receivedPersistedTurn ? { silent: true } : undefined)
      }
    } finally {
      try {
        const projected = await getActiveInteractiveChat(storyId, branchId)
        interactiveAgentCommands.project(projected, 'disconnected')
      } catch (error) {
        console.warn('[interactive-stage] Failed to refresh the settled game Agent projection', error)
      }
    }
    if (finishedNormally) await storyImages.maybeGenerateAutomatically(nextSnapshot)
  }

  async function suspend() {
    if (commandSubmittingRef.current || !stageRun.runtime.operationId) return
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    const key = agentCommandRetryKey(stageRun.runtime.operationId, 'suspend', {})
    try {
      const commandId = rememberAgentCommandID(commandIDsRef.current, key, createAgentCommandID)
      await submitInteractiveAgentCommand({ type: 'suspend', commandId, targetOperationId: stageRun.runtime.operationId, storyId, branchId })
      commandIDsRef.current.delete(key)
      interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId))
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) commandIDsRef.current.delete(key)
      if (!(await reconcileStaleCommandConflict(error))) {
        appendError(error)
      }
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }

  async function resumeTask() {
    if (commandSubmittingRef.current) return
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    try {
      const active = await getActiveInteractiveChat(storyId, branchId)
      if (!active.runtime_recoverable && !active.active && active.pending_interruption_id) {
        // The old suspended CLI was detached by model selection. Resume the
        // same canonical input through a fresh operation on the new engine.
        interactiveAgentCommands.project(active, 'disconnected')
        commandSubmittingRef.current = false
        setCommandSubmitting(false)
        await send({ message: '', resumeAfterSwitch: true })
        return
      }
      const recovered = await interactiveAgentCommands.recover(active, true)
      setStageRuntime(current => ({ ...current, streamEventCursor: '' }))
      const controller = new AbortController()
      registerStoryRunAbortController(stageKey, controller)
      void resumeActiveStoryRun(recovered, controller, () => controller.signal.aborted).catch(appendError)
    } catch (error) {
      appendError(error)
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }

  async function abandonPendingTurn() {
    if (!storyId || commandSubmittingRef.current) return
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    try {
      const current = await getActiveInteractiveChat(storyId, branchId)
      const interruptionID = current.pending_interruption_id?.trim()
      if (!interruptionID || current.active || current.phase !== 'idle') {
        throw new Error(t('chat.runtime.operationChanged'))
      }
      await abandonInteractivePendingTurn(storyId, branchId, interruptionID)
      interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected')
      await onDone({ silent: true })
    } catch (error) {
      appendError(error)
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }

  function handleStreamError(error: unknown) {
    setMessages((current) => current.map((item) => {
      if (item.streaming) {
        return {
          ...item,
          streaming: false,
          ...(item.kind === 'tool' && item.status === 'running' ? { status: isAbortError(error) ? 'cancelled' : 'success' } : {}),
        }
      }
      return item
    }))
    setActivity('')
    if (isAbortError(error)) return
    setMessages((current) => [
      ...current,
      errorMessage(error instanceof Error ? error.message : t('storyStage.activity.runFailed')),
    ])
  }

  function finishRun(abortController: AbortController) {
    if (!clearStoryRunAbortController(stageKey, abortController)) return
    updateStageRun((current) => ({
      ...current,
      streaming: false,
      runtime: {
        ...current.runtime,
        ...(current.runtime.phase === 'suspended' ? {} : {
          phase: 'idle', recoveryPaused: false, recoveryAbortAvailable: false,
          operationId: '', cycle: 0, activeOutput: undefined, openTools: [],
        }),
        connection: 'disconnected',
        streamEventCursor: '',
        abortPending: false,
      },
    }))
    commandSubmittingRef.current = false
    setCommandSubmitting(false)
    liveTurn.endRun()
    setActivity('')
  }

  function appendError(error: unknown) {
    setMessages((current) => [
      ...current,
      errorMessage(error instanceof Error ? error.message : t('storyStage.activity.runFailed')),
    ])
  }

  return { commandSubmitting, deleteQueuedCommand, queueActionPendingCommandID, compactCurrentContext, abandonPendingTurn, send, steerQueuedCommand, stop, suspend, resumeTask }
}

function systemMessage(content: string) {
  return createAgentDataMessage({ type: 'agent-system', data: { role: 'system', content } })
}

function errorMessage(content: string) {
  return createAgentDataMessage({ type: 'agent-error', data: { role: 'error', content } })
}

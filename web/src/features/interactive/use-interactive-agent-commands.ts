import { useCallback, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { createAgentCommandID } from '@/lib/api'
import type { AgentCommandReceipt, AgentQueuedCommandAction, AgentRuntimeQueuedCommand, AgentRuntimeRecoveryAction, AgentRuntimeRecoveryReceipt } from '@/lib/api'
import { agentCommandErrorMessage, agentCommandRetryKey, isKnownAgentCommandOutcome, mergeProjectedAgentQueue, rememberAgentCommandID } from '@/lib/agent-command'
import { attachmentUploadsRetryIdentity, type ChatAttachmentUpload } from '@/lib/chat-attachments'
import { recoverInteractiveAgentRuntime, submitInteractiveAgentCommand, type ActiveInteractiveChat, type InteractiveAgentCommand } from './api'
import type { StoryStageRuntimeState } from './stores/interactive-store'

export type StoryStageRuntimeUpdater = StoryStageRuntimeState | ((current: StoryStageRuntimeState) => StoryStageRuntimeState)

interface InteractiveAgentCommandOptions {
  storyId: string
  branchId: string
  readRuntime: () => StoryStageRuntimeState
  onRuntimeChange: (runtime: StoryStageRuntimeUpdater) => void
}

function receiptMatchesAction(receipt: AgentRuntimeRecoveryReceipt, action: AgentRuntimeRecoveryAction) {
  const r = receipt.recovery_action
  return r.action_id === action.action_id && r.kind === action.kind && r.command_id === action.command_id && r.operation_id === action.operation_id
}

/** Owns targeted game commands and server-authorized recovery; the stage remains a display adapter. */
export function useInteractiveAgentCommands({ storyId, branchId, readRuntime, onRuntimeChange }: InteractiveAgentCommandOptions) {
  const { t } = useTranslation()
  const retryCommandIDsRef = useRef(new Map<string, string>())
  const recoveryAbortActionRef = useRef<AgentRuntimeRecoveryAction | null>(null)

  const project = useCallback((active: ActiveInteractiveChat, connection: StoryStageRuntimeState['connection'] = 'connected') => {
    recoveryAbortActionRef.current = active.recovery_actions?.find((action) => action.kind === 'abort') || null
    onRuntimeChange((current) => {
      const projected = runtimeFromActiveInteractiveChat(active, connection)
      const sameOperation = Boolean(projected.operationId && projected.operationId === current.operationId)
      return {
        ...projected,
        streamEventCursor: sameOperation ? current.streamEventCursor : '',
        abortPending: sameOperation ? current.abortPending : false,
      }
    })
  }, [onRuntimeChange])

  const requireProjectedOperation = useCallback(() => {
    const runtime = readRuntime()
    if ((runtime.phase !== 'running' && runtime.phase !== 'suspended') || !runtime.operationId) {
      throw new Error(t('chat.runtime.operationChanged'))
    }
    return runtime
  }, [readRuntime, t])

  const runTargetedCommand = useCallback(async (
    retryKey: string,
    build: (commandId: string) => InteractiveAgentCommand,
    onSuccess: (commandId: string, receipt: AgentCommandReceipt) => void,
  ) => {
    const commandId = rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID)
    try {
      const receipt = await submitInteractiveAgentCommand(build(commandId))
      retryCommandIDsRef.current.delete(retryKey)
      onSuccess(commandId, receipt)
      return { commandId, receipt }
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(retryKey)
      throw new Error(agentCommandErrorMessage(error, t))
    }
  }, [t])

  const recover = useCallback(async (active: ActiveInteractiveChat, continuePaused = false) => {
    const recoveryAbort = active.recovery_actions?.find((action) => action.kind === 'abort') || null
    recoveryAbortActionRef.current = recoveryAbort
    onRuntimeChange((current) => ({ ...current, recoveryAbortAvailable: Boolean(recoveryAbort) }))
    const actions = interactiveRecoveryActionsToSubmit(active, continuePaused)
    if (!actions.length) return active
    let taskId = active.task_id?.trim() || ''
    for (const action of actions) {
      const receipt = await recoverInteractiveAgentRuntime({ storyId, branchId, action })
      if (!receiptMatchesAction(receipt, action)) throw new Error(t('chat.runtime.operationChanged'))
      taskId = receipt.task_id?.trim() || taskId
    }
    if (!taskId) throw new Error(t('chat.runtime.operationUnavailable'))
    const executionResumed = actions.some((action) => action.kind !== 'start_turn')
    if (executionResumed) recoveryAbortActionRef.current = null
    return {
      ...active,
      active: true,
      status: 'running' as const,
      phase: 'running',
      task_id: taskId,
      // start_turn only restores the display stream; keep server-derived abort while paused.
      recovery_paused: !executionResumed && Boolean(active.recovery_paused),
      runtime_recoverable: !executionResumed && Boolean(active.recovery_paused),
      stream_attached: true,
      recovery_actions: executionResumed ? [] : recoveryAbort ? [recoveryAbort] : [],
    }
  }, [branchId, onRuntimeChange, storyId, t])

  const abort = useCallback(async () => {
    const recoveryAction = recoveryAbortActionRef.current
    if (recoveryAction) {
      try {
        const receipt = await recoverInteractiveAgentRuntime({ storyId, branchId, action: recoveryAction })
        if (!receiptMatchesAction(receipt, recoveryAction)) throw new Error(t('chat.runtime.operationChanged'))
        recoveryAbortActionRef.current = null
        onRuntimeChange((current) => ({
          ...current,
          cursor: Math.max(current.cursor, receipt.cursor),
          recoveryPaused: false,
          recoveryAbortAvailable: false,
          abortPending: true,
        }))
        return { targeted: true as const, receipt }
      } catch (error) {
        if (isKnownAgentCommandOutcome(error)) {
          recoveryAbortActionRef.current = null
          onRuntimeChange((current) => ({ ...current, recoveryAbortAvailable: false }))
        }
        throw new Error(agentCommandErrorMessage(error, t))
      }
    }
    const runtime = requireProjectedOperation()
    if (runtime.abortPending) return { targeted: true as const }
    const { receipt } = await runTargetedCommand(
      agentCommandRetryKey(runtime.operationId, 'abort', { reason: 'user_requested' }),
      (commandId) => ({ type: 'abort', commandId, targetOperationId: runtime.operationId, storyId, branchId, reason: 'user_requested' }),
      (_, receipt) => onRuntimeChange((current) => current.operationId !== runtime.operationId
        ? current
        : { ...current, cursor: Math.max(current.cursor, receipt.cursor), operationId: receipt.operation_id, abortPending: true }),
    )
    return { targeted: true as const, receipt }
  }, [branchId, onRuntimeChange, requireProjectedOperation, runTargetedCommand, storyId, t])

  const followUp = useCallback(async (input: { message: string; styleScenes: string[]; attachments?: ChatAttachmentUpload[] }) => {
    const runtime = requireProjectedOperation()
    const payload = {
      message: input.message.trim(),
      style_scenes: Array.from(new Set(input.styleScenes.map((scene) => scene.trim()).filter(Boolean))),
      attachments: input.attachments || [],
    }
    return runTargetedCommand(
      agentCommandRetryKey(runtime.operationId, 'follow_up', { ...payload, attachments: attachmentUploadsRetryIdentity(payload.attachments) }),
      (commandId) => ({
        type: 'follow_up',
        commandId,
        targetOperationId: runtime.operationId,
        storyId,
        branchId,
        input: { message: payload.message, styleScenes: payload.style_scenes, ...(payload.attachments.length ? { attachments: payload.attachments } : {}) },
      }),
      (commandId, receipt) => {
        if (runtime.phase !== 'suspended') recoveryAbortActionRef.current = null
        onRuntimeChange((current) => current.operationId !== runtime.operationId
          ? current
          : {
              ...current,
              cursor: Math.max(current.cursor, receipt.cursor),
              operationId: receipt.operation_id,
              ...(current.phase !== 'suspended' ? { recoveryPaused: false, recoveryAbortAvailable: false } : {}),
              queue: mergeProjectedAgentQueue(current.queue, { command_id: commandId, operation_id: receipt.operation_id, delivery: 'follow_up', message: payload.message }),
            })
      },
    )
  }, [branchId, onRuntimeChange, requireProjectedOperation, runTargetedCommand, storyId])

  const submitQueuedControl = useCallback(async (item: AgentRuntimeQueuedCommand, action: AgentQueuedCommandAction, reason?: string) => {
    const runtime = action === 'steer_queued' ? requireProjectedOperation() : readRuntime()
    const operationId = item.operation_id
    if (!operationId || (action === 'steer_queued' && operationId !== runtime.operationId) ||
      !runtime.queue.some((c) => c.command_id === item.command_id && c.operation_id === operationId)) {
      throw new Error(t('chat.runtime.invalidCommand'))
    }
    const { receipt } = await runTargetedCommand(
      agentCommandRetryKey(operationId, action, { target_command_id: item.command_id, ...(reason ? { reason } : {}) }),
      (commandId) => ({ type: action, commandId, targetOperationId: operationId, targetCommandId: item.command_id, storyId, branchId, ...(reason ? { reason } : {}) }),
      (_, receipt) => {
        if (action === 'steer_queued' && runtime.phase !== 'suspended') recoveryAbortActionRef.current = null
        onRuntimeChange((current) => action === 'steer_queued' && current.operationId !== operationId
          ? current
          : {
              ...current,
              cursor: Math.max(current.cursor, receipt.cursor),
              ...(action === 'steer_queued' && current.phase !== 'suspended' ? { recoveryPaused: false, recoveryAbortAvailable: false } : {}),
              queue: action === 'cancel_queued'
                ? current.queue.filter((c) => c.command_id !== item.command_id)
                : current.queue.map((c) => (c.command_id === item.command_id ? { ...c, steer_requested: true } : c)),
            })
      },
    )
    return receipt
  }, [branchId, onRuntimeChange, readRuntime, requireProjectedOperation, runTargetedCommand, storyId, t])

  const steerQueued = useCallback((item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'steer_queued'), [submitQueuedControl])
  const cancelQueued = useCallback((item: AgentRuntimeQueuedCommand, reason = 'user_deleted') => submitQueuedControl(item, 'cancel_queued', reason), [submitQueuedControl])

  return { abort, cancelQueued, followUp, project, recover, steerQueued }
}

function interactiveRecoveryActionsToSubmit(active: ActiveInteractiveChat, continuePaused: boolean) {
  if (!active.runtime_recoverable || (active.stream_attached && !active.recovery_paused)) return []
  const projected = active.recovery_actions || []
  const attach = active.stream_attached ? undefined : projected.find((a) => a.kind === 'start_turn')
  const stateChange = projected.find((a) => a.kind !== 'start_turn' && a.kind !== 'abort' && (continuePaused || a.kind !== 'resume'))
  return [attach, stateChange].filter((action): action is AgentRuntimeRecoveryAction => Boolean(action))
}

export function runtimeFromActiveInteractiveChat(
  active: ActiveInteractiveChat,
  connection: StoryStageRuntimeState['connection'] = 'connected',
): StoryStageRuntimeState {
  return {
    cursor: active.cursor || 0,
    phase: active.phase || (active.active ? 'running' : 'idle'),
    recoveryPaused: Boolean(active.recovery_paused),
    recoveryAbortAvailable: Boolean(active.recovery_actions?.some((action) => action.kind === 'abort')),
    pendingInterruptionId: active.pending_interruption_id?.trim() || '',
    operationId: active.active_operation_id || '',
    cycle: active.active_cycle || 0,
    activeOutput: active.active_output,
    pendingAsk: active.pending_ask,
    queue: active.queue || [],
    openTools: active.open_tools || [],
    connection,
    streamEventCursor: '',
    abortPending: false,
  }
}

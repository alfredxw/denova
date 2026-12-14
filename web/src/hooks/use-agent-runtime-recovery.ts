import { useCallback, useEffect, useRef, useState } from 'react'
import type { ActiveChatTask, AgentRuntimeRecoveryAction, AgentRuntimeRecoveryReceipt } from '@/lib/api'
import type { AgentChatTransport } from '@/lib/agent-ui'
import type { AgentChatClient } from './agent-chat-client'
import { isAbortError } from './agent-chat-state'
import type { AgentStreamCompletion } from './use-agent-stream'

export interface WritingDisplayRehydrateRequest {
  signal: number
  taskID: string
  cursor: number
  settled: boolean
  status?: WritingTaskStatus
  terminalReason?: string
  terminalReasonTruncated?: boolean
}

export type WritingTaskStatus = 'running' | 'done' | 'aborted' | 'error' | 'suspended'

interface WritingAgentRuntimeRecoveryOptions {
  activeSessionId: string
  displayRehydrateRequest: WritingDisplayRehydrateRequest | null
  loadHistoryAuthoritative: (sessionId?: string) => Promise<void>
  onDisplayRehydrated: () => void
  onDisplayTerminalRestored: (request: WritingDisplayRehydrateRequest) => void
  onSettled: () => void
  runtimeRecoverySignal: number
  resumeStream: () => Promise<boolean | void>
  transport: AgentChatTransport
  transportError?: Error
  transportStatus: 'ready' | 'submitted' | 'streaming' | 'error'
  transportCompletion: AgentStreamCompletion
  transportStreaming: boolean
  client: AgentChatClient
}

/** Owns project/session display attachment and cold-runtime recovery. */
export function useWritingAgentRuntimeRecovery({
  activeSessionId, displayRehydrateRequest, loadHistoryAuthoritative, onDisplayRehydrated,
  onDisplayTerminalRestored, onSettled, runtimeRecoverySignal, resumeStream, transport,
  transportError, transportStatus, transportCompletion, transportStreaming, client,
}: WritingAgentRuntimeRecoveryOptions) {
  const [runtimeProjection, setRuntimeProjection] = useState<ActiveChatTask | null>(null)
  const [recoveryPending, setRecoveryPending] = useState(false)
  const [recoveryAttempt, setRecoveryAttempt] = useState(0)
  const [retryVersion, setRetryVersion] = useState(0)
  const [recoveryFailed, setRecoveryFailed] = useState(false)

  const failuresRef = useRef(0)
  const recoveryFailedRef = useRef(false)
  const lastFocusRetryAtRef = useRef(0)
  const generationRef = useRef(0)
  const requestsRef = useRef(new Set<AbortController>())
  const runtimeProjectionRef = useRef<ActiveChatTask | null>(null)
  const streamCycleVersionRef = useRef(0)
  const recoveryActionInFlightRef = useRef(false)
  const attachmentInFlightRef = useRef<{ key: string; generation: number; promise: Promise<boolean> } | null>(null)
  const checkInFlightRef = useRef<{ sessionID: string; generation: number; promise: Promise<void> } | null>(null)
  const attachedRetryNeededRef = useRef(false)
  const retryNeededRef = useRef(false)
  const immediateRetryProjectionRef = useRef('')
  const displayRehydrateRef = useRef<WritingDisplayRehydrateRequest | null>(null)
  const displayRehydrateCompletedRef = useRef(0)
  const displayRehydrateInFlightRef = useRef(false)
  const displayOmissionActiveRef = useRef(false)
  const wasStreamingRef = useRef(false)
  const transportResponseStreaming = transportStatus === 'streaming'
  const transportErrorRef = useRef<Error | undefined>(transportError)
  const transportStatusRef = useRef(transportStatus)
  const onSettledRef = useRef(onSettled)
  const activeSessionIdRef = useRef(activeSessionId)
  const explicitlyResumedSessionIdRef = useRef('')

  const abortRequests = useCallback(() => {
    generationRef.current += 1
    for (const req of requestsRef.current) req.abort()
  }, [])

  if (activeSessionIdRef.current !== activeSessionId) abortRequests()
  activeSessionIdRef.current = activeSessionId
  transportStatusRef.current = transportStatus
  transportErrorRef.current = transportError
  runtimeProjectionRef.current = runtimeProjection
  onSettledRef.current = onSettled
  if (displayRehydrateRequest && displayRehydrateRequest.signal > displayRehydrateCompletedRef.current) {
    displayRehydrateRef.current = displayRehydrateRequest
  }

  const setProjection = useCallback((next: ActiveChatTask | null) => {
    runtimeProjectionRef.current = next
    setRuntimeProjection(next)
  }, [])

  const resetFailureBudget = useCallback(() => {
    failuresRef.current = 0
    lastFocusRetryAtRef.current = 0
    recoveryFailedRef.current = false
    setRecoveryFailed(false)
  }, [])

  const resetSessionRuntime = useCallback(() => {
    displayOmissionActiveRef.current = false
    displayRehydrateInFlightRef.current = false
    retryNeededRef.current = false
    attachedRetryNeededRef.current = false
    setProjection(null)
    setRecoveryPending(false)
    transport.clearActiveStreamTarget()
  }, [setProjection, transport])

  const markSubmissionAccepted = useCallback(() => {
    if (activeSessionIdRef.current.trim()) wasStreamingRef.current = true
  }, [])

  const projectStreamCycle = useCallback((operationID: string, cycle?: number) => {
    const normalized = operationID.trim()
    if (!normalized) return
    streamCycleVersionRef.current += 1
    setProjection({
      ...(runtimeProjectionRef.current || {}),
      active: true, status: 'running', phase: 'running', recovery_paused: false,
      runtime_recoverable: false, stream_attached: true, recovery_actions: [],
      active_operation_id: normalized,
      ...(Number.isSafeInteger(cycle) && (cycle || 0) > 0 ? { active_cycle: cycle } : {}),
    })
  }, [setProjection])

  const markRecoveryRetry = useCallback((retryImmediately: boolean, projectionFingerprint?: string) => {
    if (recoveryFailedRef.current) return
    retryNeededRef.current = true
    setRecoveryPending(true)
    if (!retryImmediately) return
    const fp = projectionFingerprint || projectionFingerprintOf(runtimeProjectionRef.current)
    if (!fp || immediateRetryProjectionRef.current === fp) return
    immediateRetryProjectionRef.current = fp
    setRecoveryAttempt((c) => c + 1)
  }, [])

  const recordRecoveryFailure = useCallback(() => {
    failuresRef.current += 1
    retryNeededRef.current = true
    setRetryVersion((c) => c + 1)
    if (failuresRef.current >= 5) {
      recoveryFailedRef.current = true
      setRecoveryFailed(true)
      retryNeededRef.current = false
      setRecoveryPending(false)
    } else setRecoveryPending(true)
  }, [])

  useEffect(() => abortRequests, [abortRequests])

  const attachDisplayStream = useCallback(async (failureContext: string, sessionID: string, taskID: string, beforeResume?: () => void): Promise<boolean> => {
    const generation = generationRef.current
    const current = () => activeSessionIdRef.current === sessionID && generationRef.current === generation
    const key = `${generation}:${sessionID}:${taskID}`
    while (attachmentInFlightRef.current && attachmentInFlightRef.current.generation === generation) {
      if (attachmentInFlightRef.current.key === key) return attachmentInFlightRef.current.promise
      await attachmentInFlightRef.current.promise
    }
    if (!current()) return false
    const attachment = (async () => {
      const statusAtStart = transportStatusRef.current
      const errorAtStart = transportErrorRef.current
      const fpAtStart = projectionFingerprintOf(runtimeProjectionRef.current)
      try {
        await loadHistoryAuthoritative(sessionID)
        if (!current()) return false
        if (displayOmissionActiveRef.current) onDisplayRehydrated()
        beforeResume?.()
        const resumed = await Promise.resolve(resumeStream())
        if (!current()) return false
        if (resumed !== false && transportStatusRef.current !== 'error') return true
        if (resumed !== false && statusAtStart === 'error' && transportErrorRef.current === errorAtStart) return false
        recordRecoveryFailure()
        markRecoveryRetry(true, fpAtStart)
        return false
      } catch (error) {
        if (!current() || isAbortError(error)) return false
        console.warn(`[use-agent-runtime-recovery.ts] ${failureContext}`, error)
        recordRecoveryFailure()
        if (errorCode(error) === 'agent_runtime.rehydrate_required') setRecoveryAttempt((c) => c + 1)
        return false
      }
    })()
    const tracked = { key, generation, promise: attachment }
    attachmentInFlightRef.current = tracked
    try { return await attachment }
    finally { if (attachmentInFlightRef.current === tracked) attachmentInFlightRef.current = null }
  }, [loadHistoryAuthoritative, markRecoveryRetry, onDisplayRehydrated, recordRecoveryFailure, resumeStream])

  const inspectAndAttach = useCallback(async (mode: 'recover' | 'settle' | 'sync' | 'probe', attachStream = true, requestedSessionID = activeSessionIdRef.current) => {
    const sessionID = requestedSessionID.trim()
    if (checkInFlightRef.current?.sessionID === sessionID && checkInFlightRef.current.generation === generationRef.current) return checkInFlightRef.current.promise
    if (activeSessionIdRef.current !== sessionID) return
    const generation = generationRef.current
    const controller = new AbortController()
    requestsRef.current.add(controller)
    const current = () => activeSessionIdRef.current === sessionID && generationRef.current === generation
      && ((mode !== 'settle' && mode !== 'sync') || (transportStatusRef.current !== 'submitted' && transportStatusRef.current !== 'streaming'))
    const previousProjection = runtimeProjectionRef.current

    const inspection = (async () => {
      if (attachStream && (mode === 'recover' || mode === 'probe')) setRecoveryPending(true)
      try {
        let projection = await client.getActiveChatTask(sessionID, controller.signal)
        if (!current()) return
        setProjection(projection)
        if (projection.active || projection.task_id?.trim() || projection.runtime_recoverable) wasStreamingRef.current = true

        let recovered: { projection: ActiveChatTask; taskID: string }
        while (true) {
          const fp = projectionFingerprintOf(projection)
          try {
            recovered = await recoverWritingProjection(projection, (action) => client.recoverChatAgentRuntime(action, sessionID, controller.signal))
            break
          } catch (error) {
            if (!isRecoveryProjectionRefreshError(error)) throw error
            projection = await client.getActiveChatTask(sessionID, controller.signal)
            if (!current()) return
            setProjection(projection)
            if (projectionFingerprintOf(projection) === fp) {
              if (attachStream) throw error
              attachedRetryNeededRef.current = false
              setRecoveryPending(false)
              return
            }
          }
        }
        if (!current()) return
        setProjection(recovered.projection)
        if (recovered.taskID) {
          retryNeededRef.current = false
          if (attachStream) {
            setRecoveryPending(true)
            transport.setActiveStreamTarget(recovered.taskID, undefined, { session_id: sessionID })
            void attachDisplayStream('failed to attach writing Agent stream; preserving recovery state', sessionID, recovered.taskID)
          } else {
            attachedRetryNeededRef.current = false
            setRecoveryPending(false)
          }
          return
        }
        if (recovered.projection.runtime_recoverable) {
          retryNeededRef.current = false
          attachedRetryNeededRef.current = false
          setRecoveryPending(attachStream && recovered.projection.phase !== 'suspended')
          return
        }
        retryNeededRef.current = false
        wasStreamingRef.current = false
        if (attachStream) transport.clearActiveStreamTarget()
        onSettledRef.current()
        const historyChanged = previousProjection?.cursor === undefined || previousProjection.cursor !== recovered.projection.cursor
        if (mode === 'recover' || (mode === 'sync' && historyChanged)) {
          setRecoveryPending(true)
          await loadHistoryAuthoritative(sessionID)
          if (!current()) return
          displayOmissionActiveRef.current = false
        }
        failuresRef.current = 0
        lastFocusRetryAtRef.current = 0
        setRecoveryPending(false)
      } catch (error) {
        if (!current() || isAbortError(error)) return
        console.warn('[use-agent-runtime-recovery.ts] failed to inspect or recover writing Agent runtime; waiting for a safe retry opportunity', error)
        retryNeededRef.current = true
        attachedRetryNeededRef.current = !attachStream
        wasStreamingRef.current = true
        recordRecoveryFailure()
      }
    })()

    const tracked = { sessionID, generation, promise: inspection }
    checkInFlightRef.current = tracked
    try { await inspection }
    finally {
      requestsRef.current.delete(controller)
      if (checkInFlightRef.current === tracked) checkInFlightRef.current = null
    }
  }, [attachDisplayStream, client, loadHistoryAuthoritative, recordRecoveryFailure, setProjection, transport])

  useEffect(() => {
    const req = displayRehydrateRef.current
    if (!req || transportStreaming || displayRehydrateInFlightRef.current) return
    displayRehydrateInFlightRef.current = true
    wasStreamingRef.current = true
    retryNeededRef.current = false
    setRecoveryPending(true)
    if (!req.settled) displayOmissionActiveRef.current = true

    const generation = generationRef.current
    const current = () => generationRef.current === generation
    const finish = (completed: boolean) => {
      if (!current()) return
      displayRehydrateInFlightRef.current = false
      if (recoveryFailedRef.current) return
      if (!completed) { retryNeededRef.current = true; setRecoveryPending(true); return }
      displayRehydrateCompletedRef.current = req.signal
      if (displayRehydrateRef.current?.signal === req.signal) displayRehydrateRef.current = null
    }

    const sessionID = activeSessionIdRef.current.trim()
    if (req.settled) {
      void loadHistoryAuthoritative(sessionID).then(() => {
        if (!current() || activeSessionIdRef.current !== sessionID) { finish(false); return }
        onDisplayTerminalRestored(req)
        transport.clearActiveStreamTarget()
        displayOmissionActiveRef.current = false
        retryNeededRef.current = false
        wasStreamingRef.current = false
        onSettledRef.current()
        setRecoveryPending(false)
        finish(true)
      }).catch((error) => {
        if (!current()) return
        if (!isAbortError(error)) {
          console.warn('[use-agent-runtime-recovery.ts] failed to canonically rehydrate a settled Writing display', error)
          recordRecoveryFailure()
        }
        finish(false)
      })
      return
    }
    void attachDisplayStream('failed to canonically rehydrate and resume the same Writing Task', sessionID, req.taskID, () => {
      transport.setActiveStreamTarget(req.taskID, req.cursor, { session_id: sessionID })
    }).then(finish)
  }, [activeSessionId, attachDisplayStream, displayRehydrateRequest, loadHistoryAuthoritative, onDisplayTerminalRestored, recoveryAttempt, recordRecoveryFailure, transport, transportStreaming])

  useEffect(() => {
    displayOmissionActiveRef.current = false
    if (explicitlyResumedSessionIdRef.current === activeSessionId) {
      explicitlyResumedSessionIdRef.current = ''
      return
    }
    resetFailureBudget()
    streamCycleVersionRef.current += 1
    resetSessionRuntime()
  }, [activeSessionId, resetFailureBudget, resetSessionRuntime])

  useEffect(() => {
    if (transportStatus !== 'error' || !wasStreamingRef.current) return
    if (!activeSessionIdRef.current.trim()) {
      retryNeededRef.current = false; wasStreamingRef.current = false; setRecoveryPending(false)
      transport.clearActiveStreamTarget(); onSettledRef.current()
      return
    }
    if (transportError) console.warn('[use-agent-runtime-recovery.ts] writing Agent stream entered the AI SDK error state; waiting for a safe retry opportunity', transportError)
    immediateRetryProjectionRef.current = projectionFingerprintOf(runtimeProjectionRef.current)
    markRecoveryRetry(false)
  }, [markRecoveryRetry, transport, transportError, transportStatus])

  useEffect(() => {
    if (displayRehydrateRef.current) {
      if (!transportResponseStreaming || !displayRehydrateInFlightRef.current) return
      displayRehydrateCompletedRef.current = displayRehydrateRef.current.signal
      displayRehydrateRef.current = null
      displayRehydrateInFlightRef.current = false
    }
    if (transportStatus === 'submitted') {
      abortRequests()
      immediateRetryProjectionRef.current = ''
      retryNeededRef.current = false
      wasStreamingRef.current = false
      setRecoveryPending(false)
      return
    }
    if (transportResponseStreaming) {
      resetFailureBudget()
      immediateRetryProjectionRef.current = ''
      const sessionID = activeSessionIdRef.current.trim()
      if (!sessionID) {
        retryNeededRef.current = false; wasStreamingRef.current = false; setRecoveryPending(false); transport.clearActiveStreamTarget()
        return
      }
      wasStreamingRef.current = true
      retryNeededRef.current = false
      setRecoveryPending(false)
      let cancelled = false
      const version = streamCycleVersionRef.current
      client.getActiveChatTask(sessionID).then((projection) => {
        if (cancelled || activeSessionIdRef.current !== sessionID || streamCycleVersionRef.current !== version) return
        setProjection(projection)
        const taskID = projection.task_id?.trim()
        if (taskID) transport.setActiveStreamTarget(taskID, undefined, { session_id: sessionID })
      }).catch((error) => {
        if (!cancelled && !isAbortError(error)) console.warn('[use-agent-runtime-recovery.ts] failed to refresh writing Agent projection', error)
      })
      return () => { cancelled = true }
    }
    if (!wasStreamingRef.current || recoveryFailedRef.current) return
    void inspectAndAttach(transportStatus === 'ready' && transportCompletion === 'terminal' && !retryNeededRef.current ? 'settle' : 'recover')
  }, [abortRequests, activeSessionId, client, inspectAndAttach, recoveryAttempt, resetFailureBudget, setProjection, transport, transportCompletion, transportResponseStreaming, transportStatus])

  useEffect(() => { if (runtimeRecoverySignal > 0) void inspectAndAttach('probe', false) }, [inspectAndAttach, runtimeRecoverySignal])

  useEffect(() => {
    if (!recoveryPending || recoveryFailed) return
    const retry = () => {
      if (displayRehydrateRef.current) { if (!displayRehydrateInFlightRef.current && !transportStreaming) setRecoveryAttempt((c) => c + 1); return }
      if (attachedRetryNeededRef.current) { void inspectAndAttach('probe', false); return }
      if (!transportStreaming && retryNeededRef.current) setRecoveryAttempt((c) => c + 1)
    }
    const retryFromWakeup = () => {
      const now = Date.now()
      if (now - lastFocusRetryAtRef.current < 2_000) return
      lastFocusRetryAtRef.current = now
      retry()
    }
    const onVisible = () => { if (document.visibilityState === 'visible') retryFromWakeup() }
    const timer = setTimeout(retry, Math.min(10_000, 1000 * 2 ** Math.max(0, failuresRef.current - 1) * (0.75 + Math.random() * 0.5)))
    window.addEventListener('online', retry)
    window.addEventListener('focus', retryFromWakeup)
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      clearTimeout(timer)
      window.removeEventListener('online', retry)
      window.removeEventListener('focus', retryFromWakeup)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [inspectAndAttach, recoveryPending, recoveryFailed, retryVersion, recoveryAttempt, transportStreaming])

  const resumeActiveChat = useCallback(async (sessionID = activeSessionIdRef.current) => {
    if (transportStreaming && !recoveryFailedRef.current) return
    resetFailureBudget()
    const targetSessionID = sessionID.trim()
    explicitlyResumedSessionIdRef.current = targetSessionID
    if (activeSessionIdRef.current !== targetSessionID) {
      abortRequests()
      resetSessionRuntime()
      activeSessionIdRef.current = targetSessionID
    }
    await inspectAndAttach('probe', !transportStreaming, targetSessionID)
  }, [abortRequests, inspectAndAttach, resetFailureBudget, resetSessionRuntime, transportStreaming])

  useEffect(() => {
    if (!recoveryFailed) return
    const recover = () => { void resumeActiveChat() }
    const onVisible = () => { if (document.visibilityState === 'visible') recover() }
    window.addEventListener('online', recover)
    document.addEventListener('visibilitychange', onVisible)
    return () => { window.removeEventListener('online', recover); document.removeEventListener('visibilitychange', onVisible) }
  }, [recoveryFailed, resumeActiveChat])

  const synchronizeActiveChat = useCallback(async () => {
    if (!transportStreaming && !recoveryPending && !recoveryFailedRef.current) await inspectAndAttach('sync')
  }, [inspectAndAttach, recoveryPending, transportStreaming])

  const executeRecoveryAction = useCallback(async (kind: 'abort' | 'resume') => {
    const action = runtimeProjection?.recovery_actions?.find((c) => c.kind === kind)
    if (!action) return false
    if (recoveryActionInFlightRef.current) return true
    recoveryActionInFlightRef.current = true
    try {
      const sessionID = activeSessionIdRef.current.trim()
      const generation = generationRef.current
      const controller = new AbortController()
      requestsRef.current.add(controller)
      let receipt: AgentRuntimeRecoveryReceipt
      try { receipt = await client.recoverChatAgentRuntime(action, sessionID, controller.signal) }
      finally { requestsRef.current.delete(controller) }
      if (activeSessionIdRef.current !== sessionID || generationRef.current !== generation) return false
      if (!sameRecoveryAction(receipt.recovery_action, action)) throw new Error('The writing Agent recovery action changed while aborting')
      const taskID = receipt.task_id?.trim()
      if (!taskID) throw new Error('Recovered writing Agent abort did not return a display task')
      retryNeededRef.current = false
      wasStreamingRef.current = true
      if (!transportStreaming) setRecoveryPending(true)
      setRuntimeProjection((cur) => cur ? {
        ...cur, active: true, status: 'running', phase: 'running', task_id: taskID,
        recovery_paused: false, runtime_recoverable: false, stream_attached: true, recovery_actions: [],
      } : cur)
      if (!transportStreaming) {
        transport.setActiveStreamTarget(taskID, undefined, { session_id: sessionID })
        void attachDisplayStream('failed to attach recovered writing Agent stream', sessionID, taskID)
      }
      return true
    } finally { recoveryActionInFlightRef.current = false }
  }, [attachDisplayStream, client, runtimeProjection, transport, transportStreaming])

  return {
    abortRecovery: useCallback(() => executeRecoveryAction('abort'), [executeRecoveryAction]),
    markSubmissionAccepted,
    resumeTask: useCallback(() => executeRecoveryAction('resume'), [executeRecoveryAction]),
    projectStreamCycle, recoveryPending, recoveryFailed, resumeActiveChat, synchronizeActiveChat,
    runtimeProjection, setRuntimeProjection,
  }
}

async function recoverWritingProjection(
  initial: ActiveChatTask,
  recover: (action: AgentRuntimeRecoveryAction) => Promise<AgentRuntimeRecoveryReceipt>,
): Promise<{ projection: ActiveChatTask; taskID: string }> {
  let taskID = initial.task_id?.trim() || ''
  if (initial.phase === 'suspended') return { projection: initial, taskID: '' }
  const projected = initial.runtime_recoverable && !(initial.stream_attached && !initial.recovery_paused) ? (initial.recovery_actions || []) : []
  const actions = [
    initial.stream_attached ? undefined : projected.find((a) => a.kind === 'start_turn'),
    projected.find((a) => a.kind !== 'start_turn' && a.kind !== 'abort' && a.kind !== 'resume'),
  ].filter((a): a is AgentRuntimeRecoveryAction => Boolean(a))
  for (const action of actions) {
    const receipt = await recover(action)
    if (!sameRecoveryAction(receipt.recovery_action, action)) throw new Error('The writing Agent recovery action changed while it was being resumed')
    taskID = receipt.task_id?.trim() || taskID
  }
  if (!actions.length) {
    const existingDisplayTask = initial.active || (initial.stream_attached && initial.runtime_recoverable)
    return { projection: initial, taskID: existingDisplayTask ? taskID : '' }
  }
  if (!taskID) throw new Error('Recovered writing Agent runtime did not return a display task')
  const executionResumed = actions.some((a) => a.kind !== 'start_turn')
  return {
    taskID,
    projection: {
      ...initial, active: true, status: 'running', task_id: taskID, stream_attached: true,
      recovery_paused: !executionResumed && Boolean(initial.recovery_paused),
      runtime_recoverable: !executionResumed && Boolean(initial.recovery_paused),
      recovery_actions: executionResumed ? [] : (initial.recovery_actions || []).filter((a) => a.kind === 'abort'),
    },
  }
}

function sameRecoveryAction(a: AgentRuntimeRecoveryAction, b: AgentRuntimeRecoveryAction) {
  return a.action_id === b.action_id && a.kind === b.kind && a.command_id === b.command_id && a.operation_id === b.operation_id
}

function projectionFingerprintOf(p: ActiveChatTask | null) {
  return p ? JSON.stringify([p.task_id || '', p.active_operation_id || '', p.cursor || 0, p.recovery_paused === true, p.pending_interruption_id || '', p.recovery_actions || []]) : ''
}

function errorCode(error: unknown) {
  return error && typeof error === 'object' ? (error as { code?: unknown }).code : undefined
}

function isRecoveryProjectionRefreshError(error: unknown) {
  const code = errorCode(error)
  return code === 'agent_runtime.rehydrate_required' || code === 'agent_runtime.recovery_changed' || code === 'agent_runtime.stream_attached'
}

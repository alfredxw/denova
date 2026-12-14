import { useCallback, useEffect, useRef, useState } from 'react'
import type { ActiveChatTask, AgentRuntimeRecoveryAction, AgentRuntimeRecoveryReceipt } from '@/lib/api'
import type { AgentChatTransport } from '@/lib/agent-ui'
import type { AgentChatClient } from './agent-chat-client'
import { isAbortError } from './agent-chat-state'
import type { AgentStreamCompletion } from './use-agent-stream'

export type WritingTaskStatus = 'running' | 'done' | 'aborted' | 'error' | 'suspended'
export interface WritingDisplayRehydrateRequest {
  signal: number; taskID: string; cursor: number; settled: boolean
  status?: WritingTaskStatus; terminalReason?: string; terminalReasonTruncated?: boolean
}

const sameAction = (a: AgentRuntimeRecoveryAction, b: AgentRuntimeRecoveryAction) =>
  a.action_id === b.action_id && a.kind === b.kind && a.command_id === b.command_id && a.operation_id === b.operation_id
const fingerprintOf = (p: ActiveChatTask | null) =>
  (p ? JSON.stringify([p.task_id || '', p.active_operation_id || '', p.cursor || 0, p.recovery_paused === true, p.pending_interruption_id || '', p.recovery_actions || []]) : '')
const errCode = (e: unknown) => (e && typeof e === 'object' ? (e as { code?: unknown }).code : undefined)
const isRefreshError = (e: unknown) => {
  const c = errCode(e)
  return c === 'agent_runtime.rehydrate_required' || c === 'agent_runtime.recovery_changed' || c === 'agent_runtime.stream_attached'
}

/** Owns project/session display attachment and cold-runtime recovery. */
export function useWritingAgentRuntimeRecovery(options: {
  activeSessionId: string; displayRehydrateRequest: WritingDisplayRehydrateRequest | null
  loadHistoryAuthoritative: (sessionId?: string) => Promise<void>
  onDisplayRehydrated: () => void; onDisplayTerminalRestored: (request: WritingDisplayRehydrateRequest) => void
  onSettled: () => void; runtimeRecoverySignal: number; resumeStream: () => Promise<boolean | void>
  transport: AgentChatTransport; transportError?: Error; transportStatus: 'ready' | 'submitted' | 'streaming' | 'error'
  transportCompletion: AgentStreamCompletion; transportStreaming: boolean; client: AgentChatClient
}) {
  const {
    activeSessionId, displayRehydrateRequest, loadHistoryAuthoritative, onDisplayRehydrated,
    onDisplayTerminalRestored, onSettled, runtimeRecoverySignal, resumeStream, transport,
    transportError, transportStatus, transportCompletion, transportStreaming, client,
  } = options

  const [runtimeProjection, setRuntimeProjection] = useState<ActiveChatTask | null>(null)
  const [recoveryPending, setRecoveryPending] = useState(false)
  const [recoveryAttempt, setRecoveryAttempt] = useState(0)
  const [retryVersion, setRetryVersion] = useState(0)
  const [recoveryFailed, setRecoveryFailed] = useState(false)

  const state = useRef({
    failures: 0, recoveryFailed: false, lastFocusRetryAt: 0, generation: 0, streamCycleVersion: 0,
    recoveryActionInFlight: false, attachedRetryNeeded: false, retryNeeded: false, immediateRetryFp: '',
    displayRehydrate: null as WritingDisplayRehydrateRequest | null, displayRehydrateCompleted: 0,
    displayRehydrateInFlight: false, displayOmissionActive: false, wasStreaming: false,
    explicitlyResumedSessionId: '', activeSessionId, transportStatus, transportError, onSettled,
    projection: null as ActiveChatTask | null,
    requests: new Set<AbortController>(),
    attachmentInFlight: null as { key: string; generation: number; promise: Promise<boolean> } | null,
    checkInFlight: null as { sessionID: string; generation: number; promise: Promise<void> } | null,
  })
  const s = state.current
  const transportResponseStreaming = transportStatus === 'streaming'

  const abortRequests = useCallback(() => {
    s.generation += 1
    for (const req of s.requests) req.abort()
  }, [s])

  if (s.activeSessionId !== activeSessionId) abortRequests()
  s.activeSessionId = activeSessionId; s.transportStatus = transportStatus; s.transportError = transportError
  s.projection = runtimeProjection; s.onSettled = onSettled
  if (displayRehydrateRequest && displayRehydrateRequest.signal > s.displayRehydrateCompleted) s.displayRehydrate = displayRehydrateRequest

  const setProjection = useCallback((next: ActiveChatTask | null) => { s.projection = next; setRuntimeProjection(next) }, [s])
  const resetFailureBudget = useCallback(() => { s.failures = 0; s.lastFocusRetryAt = 0; s.recoveryFailed = false; setRecoveryFailed(false) }, [s])
  const resetSessionRuntime = useCallback(() => {
    s.displayOmissionActive = false; s.displayRehydrateInFlight = false; s.retryNeeded = false; s.attachedRetryNeeded = false
    setProjection(null); setRecoveryPending(false); transport.clearActiveStreamTarget()
  }, [s, setProjection, transport])

  const markSubmissionAccepted = useCallback(() => { if (s.activeSessionId.trim()) s.wasStreaming = true }, [s])
  const projectStreamCycle = useCallback((operationID: string, cycle?: number) => {
    const normalized = operationID.trim()
    if (!normalized) return
    s.streamCycleVersion += 1
    setProjection({
      ...(s.projection || {}), active: true, status: 'running', phase: 'running', recovery_paused: false,
      runtime_recoverable: false, stream_attached: true, recovery_actions: [], active_operation_id: normalized,
      ...(Number.isSafeInteger(cycle) && (cycle || 0) > 0 ? { active_cycle: cycle } : {}),
    })
  }, [s, setProjection])

  const markRecoveryRetry = useCallback((retryImmediately: boolean, fp?: string) => {
    if (s.recoveryFailed) return
    s.retryNeeded = true; setRecoveryPending(true)
    if (!retryImmediately) return
    const nextFp = fp || fingerprintOf(s.projection)
    if (!nextFp || s.immediateRetryFp === nextFp) return
    s.immediateRetryFp = nextFp; setRecoveryAttempt((c) => c + 1)
  }, [s])

  const recordRecoveryFailure = useCallback(() => {
    s.failures += 1; s.retryNeeded = true; setRetryVersion((c) => c + 1)
    if (s.failures >= 5) { s.recoveryFailed = true; setRecoveryFailed(true); s.retryNeeded = false; setRecoveryPending(false) }
    else setRecoveryPending(true)
  }, [s])

  useEffect(() => abortRequests, [abortRequests])

  const attachDisplayStream = useCallback(async (failureContext: string, sessionID: string, taskID: string, beforeResume?: () => void): Promise<boolean> => {
    const gen = s.generation
    const current = () => s.activeSessionId === sessionID && s.generation === gen
    const key = `${gen}:${sessionID}:${taskID}`
    while (s.attachmentInFlight && s.attachmentInFlight.generation === gen) {
      if (s.attachmentInFlight.key === key) return s.attachmentInFlight.promise
      await s.attachmentInFlight.promise
    }
    if (!current()) return false
    const attachment = (async () => {
      const statusAtStart = s.transportStatus, errorAtStart = s.transportError, fpAtStart = fingerprintOf(s.projection)
      try {
        await loadHistoryAuthoritative(sessionID)
        if (!current()) return false
        if (s.displayOmissionActive) onDisplayRehydrated()
        beforeResume?.()
        const resumed = await Promise.resolve(resumeStream())
        if (!current()) return false
        if (resumed !== false && s.transportStatus !== 'error') return true
        if (resumed !== false && statusAtStart === 'error' && s.transportError === errorAtStart) return false
        recordRecoveryFailure(); markRecoveryRetry(true, fpAtStart)
        return false
      } catch (error) {
        if (!current() || isAbortError(error)) return false
        console.warn(`[use-agent-runtime-recovery.ts] ${failureContext}`, error)
        recordRecoveryFailure()
        if (errCode(error) === 'agent_runtime.rehydrate_required') setRecoveryAttempt((c) => c + 1)
        return false
      }
    })()
    const tracked = { key, generation: gen, promise: attachment }
    s.attachmentInFlight = tracked
    try { return await attachment }
    finally { if (s.attachmentInFlight === tracked) s.attachmentInFlight = null }
  }, [loadHistoryAuthoritative, markRecoveryRetry, onDisplayRehydrated, recordRecoveryFailure, resumeStream, s])

  const inspectAndAttach = useCallback(async (mode: 'recover' | 'settle' | 'sync' | 'probe', attachStream = true, requestedSessionID = s.activeSessionId) => {
    const sessionID = requestedSessionID.trim()
    if (s.checkInFlight?.sessionID === sessionID && s.checkInFlight.generation === s.generation) return s.checkInFlight.promise
    if (s.activeSessionId !== sessionID) return
    const gen = s.generation, controller = new AbortController()
    s.requests.add(controller)
    const current = () => s.activeSessionId === sessionID && s.generation === gen
      && ((mode !== 'settle' && mode !== 'sync') || (s.transportStatus !== 'submitted' && s.transportStatus !== 'streaming'))
    const previousProjection = s.projection

    const inspection = (async () => {
      if (attachStream && (mode === 'recover' || mode === 'probe')) setRecoveryPending(true)
      try {
        let projection = await client.getActiveChatTask(sessionID, controller.signal)
        if (!current()) return
        setProjection(projection)
        if (projection.active || projection.task_id?.trim() || projection.runtime_recoverable) s.wasStreaming = true

        let recovered: { projection: ActiveChatTask; taskID: string }
        while (true) {
          const fp = fingerprintOf(projection)
          try {
            recovered = await recoverWritingProjection(projection, (action) => client.recoverChatAgentRuntime(action, sessionID, controller.signal))
            break
          } catch (error) {
            if (!isRefreshError(error)) throw error
            projection = await client.getActiveChatTask(sessionID, controller.signal)
            if (!current()) return
            setProjection(projection)
            if (fingerprintOf(projection) === fp) {
              if (attachStream) throw error
              s.attachedRetryNeeded = false; setRecoveryPending(false); return
            }
          }
        }
        if (!current()) return
        setProjection(recovered.projection)
        if (recovered.taskID) {
          s.retryNeeded = false
          if (attachStream) {
            setRecoveryPending(true)
            transport.setActiveStreamTarget(recovered.taskID, undefined, { session_id: sessionID })
            void attachDisplayStream('failed to attach writing Agent stream; preserving recovery state', sessionID, recovered.taskID)
          } else { s.attachedRetryNeeded = false; setRecoveryPending(false) }
          return
        }
        if (recovered.projection.runtime_recoverable) {
          s.retryNeeded = false; s.attachedRetryNeeded = false
          setRecoveryPending(attachStream && recovered.projection.phase !== 'suspended')
          return
        }
        s.retryNeeded = false; s.wasStreaming = false
        if (attachStream) transport.clearActiveStreamTarget()
        s.onSettled()
        const historyChanged = previousProjection?.cursor === undefined || previousProjection.cursor !== recovered.projection.cursor
        if (mode === 'recover' || (mode === 'sync' && historyChanged)) {
          setRecoveryPending(true)
          await loadHistoryAuthoritative(sessionID)
          if (!current()) return
          s.displayOmissionActive = false
        }
        s.failures = 0; s.lastFocusRetryAt = 0; setRecoveryPending(false)
      } catch (error) {
        if (!current() || isAbortError(error)) return
        console.warn('[use-agent-runtime-recovery.ts] failed to inspect or recover writing Agent runtime; waiting for a safe retry opportunity', error)
        s.retryNeeded = true; s.attachedRetryNeeded = !attachStream; s.wasStreaming = true
        recordRecoveryFailure()
      }
    })()

    const tracked = { sessionID, generation: gen, promise: inspection }
    s.checkInFlight = tracked
    try { await inspection }
    finally { s.requests.delete(controller); if (s.checkInFlight === tracked) s.checkInFlight = null }
  }, [attachDisplayStream, client, loadHistoryAuthoritative, recordRecoveryFailure, s, setProjection, transport])

  useEffect(() => {
    const req = s.displayRehydrate
    if (!req || transportStreaming || s.displayRehydrateInFlight) return
    s.displayRehydrateInFlight = true; s.wasStreaming = true; s.retryNeeded = false; setRecoveryPending(true)
    if (!req.settled) s.displayOmissionActive = true
    const gen = s.generation
    const current = () => s.generation === gen
    const finish = (completed: boolean) => {
      if (!current()) return
      s.displayRehydrateInFlight = false
      if (s.recoveryFailed) return
      if (!completed) { s.retryNeeded = true; setRecoveryPending(true); return }
      s.displayRehydrateCompleted = req.signal
      if (s.displayRehydrate?.signal === req.signal) s.displayRehydrate = null
    }
    const sessionID = s.activeSessionId.trim()
    if (req.settled) {
      void loadHistoryAuthoritative(sessionID).then(() => {
        if (!current() || s.activeSessionId !== sessionID) { finish(false); return }
        onDisplayTerminalRestored(req); transport.clearActiveStreamTarget()
        s.displayOmissionActive = false; s.retryNeeded = false; s.wasStreaming = false
        s.onSettled(); setRecoveryPending(false); finish(true)
      }).catch((error) => {
        if (!current()) return
        if (!isAbortError(error)) { console.warn('[use-agent-runtime-recovery.ts] failed to canonically rehydrate a settled Writing display', error); recordRecoveryFailure() }
        finish(false)
      })
      return
    }
    void attachDisplayStream('failed to canonically rehydrate and resume the same Writing Task', sessionID, req.taskID, () => {
      transport.setActiveStreamTarget(req.taskID, req.cursor, { session_id: sessionID })
    }).then(finish)
  }, [activeSessionId, attachDisplayStream, displayRehydrateRequest, loadHistoryAuthoritative, onDisplayTerminalRestored, recoveryAttempt, recordRecoveryFailure, s, transport, transportStreaming])

  useEffect(() => {
    s.displayOmissionActive = false
    if (s.explicitlyResumedSessionId === activeSessionId) { s.explicitlyResumedSessionId = ''; return }
    resetFailureBudget(); s.streamCycleVersion += 1; resetSessionRuntime()
  }, [activeSessionId, resetFailureBudget, resetSessionRuntime, s])

  useEffect(() => {
    if (transportStatus !== 'error' || !s.wasStreaming) return
    if (!s.activeSessionId.trim()) {
      s.retryNeeded = false; s.wasStreaming = false; setRecoveryPending(false); transport.clearActiveStreamTarget(); s.onSettled(); return
    }
    if (transportError) console.warn('[use-agent-runtime-recovery.ts] writing Agent stream entered error state; waiting for retry', transportError)
    s.immediateRetryFp = fingerprintOf(s.projection)
    markRecoveryRetry(false)
  }, [markRecoveryRetry, s, transport, transportError, transportStatus])

  useEffect(() => {
    if (s.displayRehydrate) {
      if (!transportResponseStreaming || !s.displayRehydrateInFlight) return
      s.displayRehydrateCompleted = s.displayRehydrate.signal; s.displayRehydrate = null; s.displayRehydrateInFlight = false
    }
    if (transportStatus === 'submitted') {
      abortRequests(); s.immediateRetryFp = ''; s.retryNeeded = false; s.wasStreaming = false; setRecoveryPending(false); return
    }
    if (transportResponseStreaming) {
      resetFailureBudget(); s.immediateRetryFp = ''
      const sessionID = s.activeSessionId.trim()
      if (!sessionID) { s.retryNeeded = false; s.wasStreaming = false; setRecoveryPending(false); transport.clearActiveStreamTarget(); return }
      s.wasStreaming = true; s.retryNeeded = false; setRecoveryPending(false)
      let cancelled = false
      const version = s.streamCycleVersion
      client.getActiveChatTask(sessionID).then((projection) => {
        if (cancelled || s.activeSessionId !== sessionID || s.streamCycleVersion !== version) return
        setProjection(projection)
        const taskID = projection.task_id?.trim()
        if (taskID) transport.setActiveStreamTarget(taskID, undefined, { session_id: sessionID })
      }).catch((error) => { if (!cancelled && !isAbortError(error)) console.warn('[use-agent-runtime-recovery.ts] failed to refresh writing Agent projection', error) })
      return () => { cancelled = true }
    }
    if (!s.wasStreaming || s.recoveryFailed) return
    void inspectAndAttach(transportStatus === 'ready' && transportCompletion === 'terminal' && !s.retryNeeded ? 'settle' : 'recover')
  }, [abortRequests, activeSessionId, client, inspectAndAttach, recoveryAttempt, resetFailureBudget, s, setProjection, transport, transportCompletion, transportResponseStreaming, transportStatus])

  useEffect(() => { if (runtimeRecoverySignal > 0) void inspectAndAttach('probe', false) }, [inspectAndAttach, runtimeRecoverySignal])

  useEffect(() => {
    if (!recoveryPending || recoveryFailed) return
    const retry = () => {
      if (s.displayRehydrate) { if (!s.displayRehydrateInFlight && !transportStreaming) setRecoveryAttempt((c) => c + 1); return }
      if (s.attachedRetryNeeded) { void inspectAndAttach('probe', false); return }
      if (!transportStreaming && s.retryNeeded) setRecoveryAttempt((c) => c + 1)
    }
    const retryWake = () => { const now = Date.now(); if (now - s.lastFocusRetryAt >= 2_000) { s.lastFocusRetryAt = now; retry() } }
    const onVisible = () => { if (document.visibilityState === 'visible') retryWake() }
    const timer = setTimeout(retry, Math.min(10_000, 1000 * 2 ** Math.max(0, s.failures - 1) * (0.75 + Math.random() * 0.5)))
    window.addEventListener('online', retry); window.addEventListener('focus', retryWake); document.addEventListener('visibilitychange', onVisible)
    return () => { clearTimeout(timer); window.removeEventListener('online', retry); window.removeEventListener('focus', retryWake); document.removeEventListener('visibilitychange', onVisible) }
  }, [inspectAndAttach, recoveryPending, recoveryFailed, retryVersion, recoveryAttempt, s, transportStreaming])

  const resumeActiveChat = useCallback(async (sessionID = s.activeSessionId) => {
    if (transportStreaming && !s.recoveryFailed) return
    resetFailureBudget()
    const targetSessionID = sessionID.trim()
    s.explicitlyResumedSessionId = targetSessionID
    if (s.activeSessionId !== targetSessionID) { abortRequests(); resetSessionRuntime(); s.activeSessionId = targetSessionID }
    await inspectAndAttach('probe', !transportStreaming, targetSessionID)
  }, [abortRequests, inspectAndAttach, resetFailureBudget, resetSessionRuntime, s, transportStreaming])

  useEffect(() => {
    if (!recoveryFailed) return
    const recover = () => void resumeActiveChat()
    const onVisible = () => { if (document.visibilityState === 'visible') recover() }
    window.addEventListener('online', recover); document.addEventListener('visibilitychange', onVisible)
    return () => { window.removeEventListener('online', recover); document.removeEventListener('visibilitychange', onVisible) }
  }, [recoveryFailed, resumeActiveChat])

  const synchronizeActiveChat = useCallback(async () => {
    if (!transportStreaming && !recoveryPending && !s.recoveryFailed) await inspectAndAttach('sync')
  }, [inspectAndAttach, recoveryPending, s, transportStreaming])

  const executeRecoveryAction = useCallback(async (kind: 'abort' | 'resume') => {
    const action = runtimeProjection?.recovery_actions?.find((c) => c.kind === kind)
    if (!action) return false
    if (s.recoveryActionInFlight) return true
    s.recoveryActionInFlight = true
    try {
      const sessionID = s.activeSessionId.trim(), gen = s.generation, controller = new AbortController()
      s.requests.add(controller)
      let receipt: AgentRuntimeRecoveryReceipt
      try { receipt = await client.recoverChatAgentRuntime(action, sessionID, controller.signal) } finally { s.requests.delete(controller) }
      if (s.activeSessionId !== sessionID || s.generation !== gen) return false
      if (!sameAction(receipt.recovery_action, action)) throw new Error('The writing Agent recovery action changed while aborting')
      const taskID = receipt.task_id?.trim()
      if (!taskID) throw new Error('Recovered writing Agent abort did not return a display task')
      s.retryNeeded = false; s.wasStreaming = true
      if (!transportStreaming) setRecoveryPending(true)
      setRuntimeProjection((cur) => (cur ? { ...cur, active: true, status: 'running', phase: 'running', task_id: taskID, recovery_paused: false, runtime_recoverable: false, stream_attached: true, recovery_actions: [] } : cur))
      if (!transportStreaming) {
        transport.setActiveStreamTarget(taskID, undefined, { session_id: sessionID })
        void attachDisplayStream('failed to attach recovered writing Agent stream', sessionID, taskID)
      }
      return true
    } finally { s.recoveryActionInFlight = false }
  }, [attachDisplayStream, client, runtimeProjection, s, transport, transportStreaming])

  return {
    abortRecovery: useCallback(() => executeRecoveryAction('abort'), [executeRecoveryAction]),
    markSubmissionAccepted,
    resumeTask: useCallback(() => executeRecoveryAction('resume'), [executeRecoveryAction]),
    projectStreamCycle, recoveryPending, recoveryFailed, resumeActiveChat, synchronizeActiveChat, runtimeProjection, setRuntimeProjection,
  }
}

async function recoverWritingProjection(initial: ActiveChatTask, recover: (action: AgentRuntimeRecoveryAction) => Promise<AgentRuntimeRecoveryReceipt>) {
  let taskID = initial.task_id?.trim() || ''
  if (initial.phase === 'suspended') return { projection: initial, taskID: '' }
  const projected = initial.runtime_recoverable && !(initial.stream_attached && !initial.recovery_paused) ? (initial.recovery_actions || []) : []
  const actions = [
    initial.stream_attached ? undefined : projected.find((a) => a.kind === 'start_turn'),
    projected.find((a) => a.kind !== 'start_turn' && a.kind !== 'abort' && a.kind !== 'resume'),
  ].filter((a): a is AgentRuntimeRecoveryAction => Boolean(a))
  for (const action of actions) {
    const receipt = await recover(action)
    if (!sameAction(receipt.recovery_action, action)) throw new Error('The writing Agent recovery action changed while it was being resumed')
    taskID = receipt.task_id?.trim() || taskID
  }
  if (!actions.length) return { projection: initial, taskID: initial.active || (initial.stream_attached && initial.runtime_recoverable) ? taskID : '' }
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

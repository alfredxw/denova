import { useCallback, useEffect, useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import { toast } from '@/lib/toast'
import { createAgentCommandID, type AgentCommandReceipt, type AgentQueuedCommandAction, type AgentRuntimeQueuedCommand, type AgentRuntimeRecoveryAction, type AgentRuntimeRecoveryReceipt, type InteractiveImage, type InteractiveImageError } from '@/lib/api'
import { localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import type { AgentUIMessage, TimelineStreamEvent } from '@/lib/agent-ui'
import { createAgentDataMessage } from '@/lib/agent-ui-message'
import { agentCommandErrorCode, agentCommandErrorMessage, agentCommandRetryKey, isKnownAgentCommandOutcome, mergeProjectedAgentQueue, rememberAgentCommandID } from '@/lib/agent-command'
import { attachmentDescriptors, attachmentUploadsRetryIdentity, filesToAttachmentUploads, type ChatAttachmentDescriptor, type ChatAttachmentUpload } from '@/lib/chat-attachments'
import {
  abandonInteractivePendingTurn, compactInteractiveContext, generateInteractiveImage, getActiveInteractiveChat,
  recoverInteractiveAgentRuntime, sendInteractiveMessage, streamActiveInteractiveChat, submitInteractiveAgentCommand,
  type ActiveInteractiveChat, type InteractiveAgentCommand,
} from '../../api'
import type { InteractiveTurnPersistedEvent, Snapshot } from '../../types'
import { emptyStoryStageRun, useInteractiveStore, type StoryStageRunState, type StoryStageRuntimeState } from '../../stores/interactive-store'
import { uniqueStrings } from '../../story-helpers'
import { createStoryStageStreamConsumer, isAbortError, type LiveTurnIdentity, type StoryStageStreamOutcome } from './story-stage-timeline-consumer'

const EMPTY_RUN = emptyStoryStageRun()
const IDLE_FIELDS = { phase: 'idle', recoveryPaused: false, recoveryAbortAvailable: false, operationId: '', cycle: 0, activeOutput: undefined, openTools: [] }
const stageAbortControllers = new Map<string, AbortController>()
const stageResumeClaims = new Map<string, symbol>()

const dataMsg = (type: 'agent-system' | 'agent-error', role: 'system' | 'error', content: string) => createAgentDataMessage({ type, data: { role, content } })
const receiptMatches = (r: AgentRuntimeRecoveryReceipt, a: AgentRuntimeRecoveryAction) =>
  r.recovery_action.action_id === a.action_id && r.recovery_action.kind === a.kind && r.recovery_action.command_id === a.command_id && r.recovery_action.operation_id === a.operation_id
const isProjectionRefreshErr = (err: unknown) => {
  const code = err && typeof err === 'object' ? (err as { code?: unknown }).code : undefined
  return code === 'agent_runtime.rehydrate_required' || code === 'agent_runtime.recovery_changed' || code === 'agent_runtime.stream_attached'
}
const isRetryableErr = (err: unknown) => {
  const status = err && typeof err === 'object' ? Number((err as { status?: unknown }).status) : NaN
  return !Number.isFinite(status) || status < 400 || status >= 500 || isProjectionRefreshErr(err)
}
const projectionFingerprint = (a: ActiveInteractiveChat) => JSON.stringify([a.task_id || '', a.active_operation_id || '', a.recovery_paused === true, a.pending_interruption_id || '', a.recovery_actions || []])
const autoImageCommandID = (storyID: string, branchID: string, turnID: string) => ['interactive-image', 'auto', storyID, branchID, turnID].map(encodeURIComponent).join(':')
const isObservableRuntime = (a: ActiveInteractiveChat) =>
  a.phase !== 'suspended' && Boolean((a.active && a.task_id?.trim()) || (a.stream_attached && a.runtime_recoverable && a.task_id?.trim()) || (a.runtime_recoverable && a.recovery_actions?.length))

export function parseInlineStyleScenes(input: string): string[] {
  return uniqueStrings([...input.matchAll(/(?:^|\s)#([^\s#]+)/g)].map((m) => m[1]))
}

function waitForReconnect(signal: AbortSignal, isDisposed: () => boolean, attempt = 0) {
  if (signal.aborted || isDisposed()) return Promise.reject(signal.reason || new DOMException('Aborted', 'AbortError'))
  const delay = Math.min(15_000, Math.round(1_000 * 2 ** Math.max(0, Math.min(4, attempt)) * (0.75 + Math.random() * 0.5)))
  return new Promise<void>((resolve, reject) => {
    const ac = new AbortController()
    const done = (ok: boolean) => { clearTimeout(timer); ac.abort(); ok && !signal.aborted && !isDisposed() ? resolve() : reject(signal.reason || new DOMException('Aborted', 'AbortError')) }
    const timer = setTimeout(() => done(true), delay)
    window.addEventListener('online', () => done(true), { once: true, signal: ac.signal })
    window.addEventListener('focus', () => done(true), { once: true, signal: ac.signal })
    document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') done(true) }, { signal: ac.signal })
    signal.addEventListener('abort', () => done(false), { once: true, signal: ac.signal })
  })
}

const runtimeFromActive = (a: ActiveInteractiveChat, connection: StoryStageRuntimeState['connection'] = 'connected'): StoryStageRuntimeState => ({
  cursor: a.cursor || 0, phase: a.phase || (a.active ? 'running' : 'idle'),
  recoveryPaused: Boolean(a.recovery_paused), recoveryAbortAvailable: Boolean(a.recovery_actions?.some((x) => x.kind === 'abort')),
  pendingInterruptionId: a.pending_interruption_id?.trim() || '', operationId: a.active_operation_id || '',
  cycle: a.active_cycle || 0, activeOutput: a.active_output, pendingAsk: a.pending_ask,
  queue: a.queue || [], openTools: a.open_tools || [], connection, streamEventCursor: '', abortPending: false,
})

/** Coordinates one durable game agent operation, commands, image generation, and resumable SSE observation. */
export function useStoryStageRuntime({
  storyId, branchId, stageKey, input, editingTurnId, styleScenes, streaming, branchTerminal, blocked,
  autoImageEnabled = true, autoImageIntervalTurns = 1, stageRun, snapshot, liveTurnNavigationAnchorId, t, liveTurn, onSubmissionAccepted, onTurnPersisted, onDone,
}: {
  storyId: string; branchId: string; stageKey: string; input: string; editingTurnId?: string; styleScenes: string[]
  streaming: boolean; branchTerminal: boolean; blocked: boolean; autoImageEnabled?: boolean; autoImageIntervalTurns?: number; stageRun: StoryStageRunState; snapshot: Snapshot | null
  liveTurnNavigationAnchorId: string; t: TFunction; liveTurn: LiveTurnIdentity; onSubmissionAccepted: () => void
  onTurnPersisted: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  onDone: (options?: { silent?: boolean; includeBranches?: boolean }) => void | Promise<Snapshot | void>
}) {
  const setStoryStageRun = useInteractiveStore((s) => s.setStoryStageRun)
  const [commandSubmitting, setCommandSubmitting] = useState(false), [queueActionPendingCommandID, setQueueActionPendingCommandID] = useState('')
  const [optimisticImages, setOptimisticImages] = useState<Record<string, InteractiveImage[]>>({}), [generatingTurnId, setGeneratingTurnId] = useState<string | null>(null)
  const [imageErrors, setImageErrors] = useState<Record<string, InteractiveImageError>>({})
  const busyRef = useRef(false), cmdIDsRef = useRef(new Map<string, string>()), recoveryAbortRef = useRef<AgentRuntimeRecoveryAction | null>(null)
  const imageGenRef = useRef<{ stageKey: string; turnId: string; controller: AbortController } | null>(null)
  const stageKeyRef = useRef(stageKey)
  stageKeyRef.current = stageKey

  useEffect(() => {
    const active = imageGenRef.current
    if (active && active.stageKey !== stageKey) {
      imageGenRef.current = null
      active.controller.abort()
      setGeneratingTurnId(null)
    }
    setOptimisticImages({})
    setImageErrors({})
  }, [stageKey])

  useEffect(() => () => {
    const active = imageGenRef.current
    if (active) {
      imageGenRef.current = null
      active.controller.abort()
    }
  }, [])

  const updateStageRun = useCallback((u: Partial<StoryStageRunState> | ((c: StoryStageRunState) => StoryStageRunState)) => setStoryStageRun(stageKey, u), [setStoryStageRun, stageKey])
  const setStageRuntime = useCallback((r: StoryStageRuntimeState | ((c: StoryStageRuntimeState) => StoryStageRuntimeState)) => updateStageRun((c) => ({ ...c, runtime: typeof r === 'function' ? r(c.runtime) : r })), [updateStageRun])
  const setMessages = useCallback((u: AgentUIMessage[] | ((c: AgentUIMessage[]) => AgentUIMessage[])) => updateStageRun((c) => ({ ...c, liveMessages: typeof u === 'function' ? u(c.liveMessages) : u })), [updateStageRun])
  const setActivity = useCallback((activityContent: string) => updateStageRun({ activityContent }), [updateStageRun])
  const readRuntime = () => useInteractiveStore.getState().storyStageRuns[stageKey]?.runtime || EMPTY_RUN.runtime
  const appendError = (err: unknown) => setMessages((cur) => [...cur, dataMsg('agent-error', 'error', err instanceof Error ? err.message : t('storyStage.activity.runFailed'))])
  const setDisconnectedStreaming = () => updateStageRun((c) => ({ ...c, streaming: true, runtime: { ...c.runtime, connection: 'disconnected' } }))
  const setBusy = (busy: boolean) => { busyRef.current = busy; setCommandSubmitting(busy) }
  const resetIdle = (keepSuspended = false) => updateStageRun((c) => ({
    ...c, streaming: false, runtime: { ...c.runtime, ...(keepSuspended && c.runtime.phase === 'suspended' ? {} : IDLE_FIELDS), connection: 'disconnected', streamEventCursor: '', abortPending: false },
  }))

  async function withLock<T>(fallback: T, guard: boolean, fn: () => Promise<T>): Promise<T> {
    if (busyRef.current || !guard) return fallback
    setBusy(true)
    try { return await fn() } finally { setBusy(false) }
  }

  const project = useCallback((active: ActiveInteractiveChat, connection: StoryStageRuntimeState['connection'] = 'connected') => {
    recoveryAbortRef.current = active.recovery_actions?.find((a) => a.kind === 'abort') || null
    setStageRuntime((cur) => {
      const next = runtimeFromActive(active, connection), sameOp = Boolean(next.operationId && next.operationId === cur.operationId)
      return { ...next, streamEventCursor: sameOp ? cur.streamEventCursor : '', abortPending: sameOp ? cur.abortPending : false }
    })
  }, [setStageRuntime])

  const refreshProjection = async (connection: StoryStageRuntimeState['connection'] = 'disconnected') => {
    const active = await getActiveInteractiveChat(storyId, branchId)
    project(active, connection)
    return active
  }
  const requireOp = () => {
    const rt = readRuntime()
    if ((rt.phase !== 'running' && rt.phase !== 'suspended') || !rt.operationId) throw new Error(t('chat.runtime.operationChanged'))
    return rt
  }

  async function runTargeted(retryKey: string, build: (commandId: string) => InteractiveAgentCommand, onSuccess: (commandId: string, receipt: AgentCommandReceipt) => void) {
    const commandId = rememberAgentCommandID(cmdIDsRef.current, retryKey, createAgentCommandID)
    try {
      const receipt = await submitInteractiveAgentCommand(build(commandId))
      cmdIDsRef.current.delete(retryKey); onSuccess(commandId, receipt); return { commandId, receipt }
    } catch (error) { if (isKnownAgentCommandOutcome(error)) cmdIDsRef.current.delete(retryKey); throw new Error(agentCommandErrorMessage(error, t)) }
  }

  async function recoverRuntime(active: ActiveInteractiveChat, continuePaused = false) {
    const recAbort = active.recovery_actions?.find((a) => a.kind === 'abort') || null
    recoveryAbortRef.current = recAbort
    setStageRuntime((c) => ({ ...c, recoveryAbortAvailable: Boolean(recAbort) }))
    const actions = !active.runtime_recoverable || (active.stream_attached && !active.recovery_paused) ? [] : [
      active.stream_attached ? undefined : active.recovery_actions?.find((a) => a.kind === 'start_turn'),
      active.recovery_actions?.find((a) => a.kind !== 'start_turn' && a.kind !== 'abort' && (continuePaused || a.kind !== 'resume')),
    ].filter((a): a is AgentRuntimeRecoveryAction => Boolean(a))
    if (!actions.length) return active
    let taskId = active.task_id?.trim() || ''
    for (const action of actions) {
      const receipt = await recoverInteractiveAgentRuntime({ storyId, branchId, action })
      if (!receiptMatches(receipt, action)) throw new Error(t('chat.runtime.operationChanged'))
      taskId = receipt.task_id?.trim() || taskId
    }
    if (!taskId) throw new Error(t('chat.runtime.operationUnavailable'))
    const resumed = actions.some((a) => a.kind !== 'start_turn')
    if (resumed) recoveryAbortRef.current = null
    return {
      ...active, active: true, status: 'running' as const, phase: 'running', task_id: taskId,
      recovery_paused: !resumed && Boolean(active.recovery_paused), runtime_recoverable: !resumed && Boolean(active.recovery_paused),
      stream_attached: true, recovery_actions: resumed ? [] : recAbort ? [recAbort] : [],
    }
  }

  const rememberImage = (image?: InteractiveImage) => {
    if (!image?.turn_id || !image.image_path) return
    setOptimisticImages((cur) => {
      const list = cur[image.turn_id] || []
      return list.some((i) => i.image_path === image.image_path) ? cur : { ...cur, [image.turn_id]: [...list, image] }
    })
  }

  const cancelImageGeneration = useCallback((turnId?: string) => {
    const active = imageGenRef.current
    if (!active) return
    if (turnId && active.turnId !== turnId) return
    imageGenRef.current = null
    active.controller.abort()
    setGeneratingTurnId(null)
  }, [])

  const generateImageForTurn = async (turnId: string, source: 'manual' | 'auto' = 'manual', force = true, explicitBranchId?: string) => {
    if (!turnId || !storyId) {
      if (source === 'manual') toast.error(t('storyStage.interactiveImage.targetMissing'))
      return null
    }
    if (imageGenRef.current) {
      if (source === 'manual') toast.warning(t('storyStage.interactiveImage.alreadyGenerating'))
      return null
    }
    const startedStageKey = stageKeyRef.current
    const targetBranch = explicitBranchId || branchId || snapshot?.branch_id || ''
    const retryKey = agentCommandRetryKey(startedStageKey, 'interactive-image', { storyId, branchId: targetBranch, turnId, source, force })
    const command_id = source === 'auto' ? autoImageCommandID(storyId, targetBranch, turnId) : rememberAgentCommandID(cmdIDsRef.current, retryKey, createAgentCommandID)
    const controller = new AbortController()
    imageGenRef.current = { stageKey: startedStageKey, turnId, controller }
    setGeneratingTurnId(turnId)
    setImageErrors((cur) => {
      if (!(turnId in cur)) return cur
      const next = { ...cur }
      delete next[turnId]
      return next
    })
    try {
      const res = await generateInteractiveImage(storyId, { command_id, branch_id: targetBranch, turn_id: turnId, source, force }, { signal: controller.signal })
      if (source === 'manual') cmdIDsRef.current.delete(retryKey)
      if (controller.signal.aborted || imageGenRef.current?.controller !== controller || stageKeyRef.current !== startedStageKey) return null
      if (!res.skipped && res.image) {
        rememberImage(res.image)
        await onDone({ silent: true, includeBranches: false })
      }
      return res
    } catch (error) {
      if (isAbortError(error) || controller.signal.aborted) return null
      if (source === 'manual' && isKnownAgentCommandOutcome(error)) cmdIDsRef.current.delete(retryKey)
      const message = error instanceof Error && error.message.trim() ? error.message : t('storyStage.interactiveImage.generateFailed')
      if (stageKeyRef.current === startedStageKey) {
        setImageErrors((cur) => ({
          ...cur,
          [turnId]: { schema: 'interactive_image_error.v1', story_id: storyId, branch_id: targetBranch, turn_id: turnId, message },
        }))
        toast.error(t('storyStage.interactiveImage.generateFailed'), { description: message })
      }
      return null
    } finally {
      if (imageGenRef.current?.controller === controller) {
        imageGenRef.current = null
        setGeneratingTurnId(null)
      }
    }
  }

  async function retryLoop<T>(ac: AbortController, isDisposed: () => boolean, warnMsg: string, step: () => Promise<{ done: true; value: T } | { done: false }>, onRetryError?: (err: unknown) => boolean | void): Promise<T | undefined> {
    let attempt = 0
    while (!ac.signal.aborted && !isDisposed()) {
      try { const res = await step(); if (res.done) return res.value }
      catch (err) {
        if (isAbortError(err) || ac.signal.aborted || isDisposed()) throw err
        if (onRetryError?.(err) === true) continue
        console.warn(warnMsg, err)
        await waitForReconnect(ac.signal, isDisposed, attempt++)
      }
    }
    return undefined
  }

  async function recoverAttachedRuntime() {
    let failedFp = ''
    while (true) {
      const proj = await getActiveInteractiveChat(storyId, branchId), fp = projectionFingerprint(proj)
      if (!proj.runtime_recoverable || !proj.recovery_paused || fp === failedFp) { project(proj, 'connected'); return }
      const taskId = proj.task_id?.trim() || ''
      try {
        const rec = await recoverRuntime(proj), recTaskId = rec.task_id?.trim() || ''
        if (taskId && proj.active && recTaskId && taskId !== recTaskId) throw new Error(t('chat.runtime.operationChanged'))
        if (recTaskId && recTaskId !== taskId) { project(rec, 'connecting'); return { handoffTaskId: recTaskId } }
        project(rec, 'connected'); return
      } catch (error) { if (!isProjectionRefreshErr(error)) throw error; failedFp = fp }
    }
  }

  const commitStreamFrame = useCallback((messagesUpdater: ((cur: AgentUIMessage[]) => AgentUIMessage[]) | null, streamEventCursor?: string) => {
    updateStageRun((cur) => {
      const nextMessages = messagesUpdater ? messagesUpdater(cur.liveMessages) : cur.liveMessages
      const nextRuntime = streamEventCursor !== undefined && cur.runtime.streamEventCursor !== streamEventCursor
        ? { ...cur.runtime, streamEventCursor }
        : cur.runtime
      if (nextMessages === cur.liveMessages && nextRuntime === cur.runtime) return cur
      return { ...cur, liveMessages: nextMessages, runtime: nextRuntime }
    })
  }, [updateStageRun])

  const streamConsumer = createStoryStageStreamConsumer({ commitStreamFrame, liveTurn, liveTurnNavigationAnchorId, onRuntimeRecoveryRequired: recoverAttachedRuntime, onTurnPersisted, setActivity, setMessages, setStageRuntime, t, updateStageRun })

  function prepareLiveRun(message: string, rewindTurnId?: string, attachments: ChatAttachmentDescriptor[] = [], modelOnly = false) {
    setActivity(message || modelOnly ? t('storyStage.activity.thinking') : t('storyStage.activity.recovering'))
    if (message || attachments.length > 0) { liveTurn.prepareTurn(message, liveTurnNavigationAnchorId, 'replace', attachments); updateStageRun({ rewindTurnId: rewindTurnId || undefined, retryMessage: message }) }
    else if (modelOnly) liveTurn.resetTurn()
    liveTurn.beginStage(stageKey)
    updateStageRun((c) => ({ ...c, streaming: true, runtime: { ...c.runtime, ...IDLE_FIELDS, streamEventCursor: '', phase: 'running', connection: 'connected', abortPending: false } }))
  }

  function finishRun(ac: AbortController) {
    if (stageAbortControllers.get(stageKey) !== ac) return
    stageAbortControllers.delete(stageKey); resetIdle(true); setBusy(false); liveTurn.endRun(); setActivity('')
  }

  function handleStreamError(error: unknown) {
    setMessages((cur) => cur.map((i) => (i.streaming ? { ...i, streaming: false, ...(i.kind === 'tool' && i.status === 'running' ? { status: isAbortError(error) ? 'cancelled' : 'success' } : {}) } : i)))
    setActivity('')
    if (!isAbortError(error)) appendError(error)
  }

  async function completeStream({ receivedPersistedTurn, persistedSnapshot }: StoryStageStreamOutcome): Promise<Snapshot | undefined> {
    let nextSnapshot: Snapshot | void = persistedSnapshot
    try {
      if (persistedSnapshot) void Promise.resolve(onDone({ silent: true, includeBranches: false })).catch((e) => console.warn('[interactive-stage] Silent refresh failed', e))
      else nextSnapshot = await onDone(receivedPersistedTurn ? { silent: true } : undefined)
    } finally { try { await refreshProjection('disconnected') } catch (e) { console.warn('[interactive-stage] Failed to refresh settled projection', e) } }
    return (nextSnapshot || snapshot) ?? undefined
  }

  async function settleCompletedStream(outcome: StoryStageStreamOutcome, ac: AbortController) {
    const settledSnapshot = await completeStream(outcome)
    // Release the narrative streaming lock immediately so the player can read
    // choices or submit the next turn while post-turn auto-image runs asynchronously.
    finishRun(ac)
    if (outcome.finishedNormally && storyId && autoImageEnabled) {
      const turn = settledSnapshot?.turns?.[settledSnapshot.turns.length - 1]
      const turnNumber = settledSnapshot?.turn_count ?? settledSnapshot?.turns?.length ?? 0
      const interval = Math.max(1, autoImageIntervalTurns || 1)
      if (turn && (interval <= 1 || (turnNumber > 0 && turnNumber % interval === 0))) {
        void generateImageForTurn(turn.id, 'auto', false, settledSnapshot?.branch_id || branchId)
      }
    }
  }

  async function observeStream(initialStream: ReadableStream<TimelineStreamEvent>, ac: AbortController, isDisposed: () => boolean = () => false): Promise<StoryStageStreamOutcome> {
    let stream = initialStream, progress = streamConsumer.initialOutcome(readRuntime().streamEventCursor), lastRetry = ''
    while (!ac.signal.aborted && !isDisposed()) {
      progress = await streamConsumer.consume(stream, progress)
      if (progress.terminalEventReceived) return progress
      if (progress.displayRehydrate) {
        const reh = progress.displayRehydrate
        setActivity(t('storyStage.activity.recovering'))
        await retryLoop(ac, isDisposed, '[interactive-stage] Failed to restore canonical history', async () => { await onDone({ silent: true }); return { done: true, value: undefined } }, () => { setDisconnectedStreaming() })
        if (ac.signal.aborted || isDisposed()) return progress
        setMessages((cur) => [...cur, dataMsg('agent-system', 'system', t('storyStage.activity.rehydrateRequired'))])
        progress = { ...progress, displayRehydrate: undefined, streamEventCursor: String(reh.cursor) }
        setStageRuntime((c) => ({ ...c, connection: reh.settled ? 'disconnected' : 'connecting', streamEventCursor: String(reh.cursor) }))
        if (reh.settled) return streamConsumer.settleInactiveProjection(progress)
        const nextStream = await retryLoop(ac, isDisposed, '[interactive-stage] Failed to restore display suffix', async () => {
          const s = await streamActiveInteractiveChat({ storyId, branchId, taskId: reh.taskId, after: String(reh.cursor), signal: ac.signal })
          setStageRuntime((c) => ({ ...c, connection: 'connected' })); setActivity(t('storyStage.activity.thinking')); return { done: true, value: s }
        }, () => { setStageRuntime((c) => ({ ...c, connection: 'disconnected' })) })
        if (nextStream) stream = nextStream
        continue
      }
      if (progress.streamHandoffTaskId) {
        const taskId = progress.streamHandoffTaskId
        progress = { ...progress, streamEventCursor: '', streamHandoffTaskId: undefined }
        setStageRuntime((c) => ({ ...c, connection: 'connecting', streamEventCursor: '' }))
        stream = await streamActiveInteractiveChat({ storyId, branchId, taskId, signal: ac.signal })
        setStageRuntime((c) => ({ ...c, connection: 'connected' })); setActivity(t('storyStage.activity.thinking')); continue
      }
      setDisconnectedStreaming(); setActivity(t('storyStage.activity.reconnecting'))
      let curFp = ''
      const reconnected = await retryLoop<{ settled: true } | { settled: false; stream: ReadableStream<TimelineStreamEvent> }>(
        ac, isDisposed, '[interactive-stage] Stream reconnection failed',
        async () => {
          const proj = await getActiveInteractiveChat(storyId, branchId); curFp = projectionFingerprint(proj)
          if (proj.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
          const active = await recoverRuntime(proj)
          if (!active.active || !active.task_id?.trim()) return { done: true, value: { settled: true as const } }
          project(active, 'connecting')
          const s = await streamActiveInteractiveChat({ storyId, branchId, taskId: active.task_id, after: progress.streamEventCursor || undefined, signal: ac.signal })
          project(active, 'connected'); setActivity(t('storyStage.activity.thinking')); return { done: true, value: { settled: false as const, stream: s } }
        },
        (err) => { if (isProjectionRefreshErr(err) && curFp && curFp !== lastRetry) { lastRetry = curFp; return true } return false },
      )
      if (!reconnected) break
      if (reconnected.settled) return streamConsumer.settleInactiveProjection(progress)
      stream = reconnected.stream
    }
    return progress
  }

  async function resumeActiveRun(active: ActiveInteractiveChat, ac: AbortController, isDisposed: () => boolean) {
    const prevRt = readRuntime()
    prepareLiveRun(active.message?.trim() || '', active.regenerate_from_turn_id, active.attachments)
    try {
      if (active.runtime_recoverable) setActivity(t('storyStage.activity.recovering'))
      const rec = await recoverRuntime(active)
      if (isDisposed()) return
      const taskId = rec.task_id?.trim()
      if (!taskId) throw new Error(t('chat.runtime.operationUnavailable'))
      const sameOp = Boolean(rec.active_operation_id && rec.active_operation_id === prevRt.operationId)
      project(rec, 'connecting')
      if (sameOp) setStageRuntime((c) => ({ ...c, streamEventCursor: prevRt.streamEventCursor, abortPending: prevRt.abortPending }))
      const stream = await streamActiveInteractiveChat({ storyId, branchId, taskId, after: sameOp ? prevRt.streamEventCursor || undefined : undefined, signal: ac.signal })
      if (isDisposed()) return
      project(rec, 'connected'); setActivity(t('storyStage.activity.thinking'))
      const outcome = await observeStream(stream, ac, isDisposed)
      if (outcome.terminalEventReceived) await settleCompletedStream(outcome, ac)
    } catch (error) {
      if (!isDisposed() && !isAbortError(error)) {
        if (isRetryableErr(error)) { setDisconnectedStreaming(); setActivity(t('storyStage.activity.recovering')); throw error }
        handleStreamError(error); finishRun(ac)
      }
    }
  }

  const launchObserver = (active: ActiveInteractiveChat) => {
    const ac = new AbortController(); stageAbortControllers.set(stageKey, ac)
    void resumeActiveRun(active, ac, () => ac.signal.aborted).catch(appendError)
  }

  const recoveryCallbacksRef = useRef({ resumeActiveRun, project, updateStageRun, setMessages, t })
  recoveryCallbacksRef.current = { resumeActiveRun, project, updateStageRun, setMessages, t }

  useEffect(() => {
    if (!storyId || useInteractiveStore.getState().storyStageRuns[stageKey]?.streaming || stageResumeClaims.has(stageKey)) return
    const claim = Symbol(stageKey), ac = new AbortController()
    stageResumeClaims.set(stageKey, claim)
    let disposed = false, registered = false, lastRetry = '', attempt = 0
    void Promise.resolve().then(async () => {
      if (disposed || useInteractiveStore.getState().storyStageRuns[stageKey]?.streaming) return
      while (!disposed && !ac.signal.aborted) {
        let fp = ''
        try {
          const active = await getActiveInteractiveChat(storyId, branchId); fp = projectionFingerprint(active)
          if (disposed) return
          attempt = 0
          const cb = recoveryCallbacksRef.current
          cb.project(active, 'disconnected')
          if (!active.active && !active.runtime_recoverable && active.last_operation?.status === 'failed') {
            cb.setMessages((cur) => (cur.length ? cur : [dataMsg('agent-error', 'error', localizeAgentRuntimeReason(active.last_operation!.reason, cb.t('storyStage.activity.runFailed'), cb.t))]))
          }
          if (!isObservableRuntime(active)) return
          if (!registered) { registered = true; stageAbortControllers.set(stageKey, ac) }
          await cb.resumeActiveRun(active, ac, () => disposed); return
        } catch (error) {
          if (disposed || ac.signal.aborted) return
          if (isProjectionRefreshErr(error) && fp && fp !== lastRetry) { lastRetry = fp; continue }
          if (isKnownAgentCommandOutcome(error)) return
          await waitForReconnect(ac.signal, () => disposed, attempt++)
        }
      }
    }).finally(() => { if (stageResumeClaims.get(stageKey) === claim) stageResumeClaims.delete(stageKey) })
    return () => {
      disposed = true; ac.abort()
      if (registered && stageAbortControllers.get(stageKey) === ac) {
        stageAbortControllers.delete(stageKey)
        recoveryCallbacksRef.current.updateStageRun((c) => ({ ...c, streaming: false, activityContent: '', runtime: { ...c.runtime, connection: 'disconnected' } }))
      }
      if (stageResumeClaims.get(stageKey) === claim) stageResumeClaims.delete(stageKey)
    }
  }, [branchId, stageKey, storyId])

  async function reconcileConflict(error: unknown) {
    const code = agentCommandErrorCode(error)
    if (code !== 'agent_runtime.invalid_phase' && code !== 'agent_runtime.target_operation_mismatch') return false
    try {
      const proj = await getActiveInteractiveChat(storyId, branchId)
      project(proj, proj.active ? 'connected' : 'disconnected')
      if (!proj.active && !proj.runtime_recoverable) {
        stageAbortControllers.get(stageKey)?.abort(); resetIdle(); liveTurn.endRun(); setActivity(''); await onDone({ silent: true }); return true
      }
    } catch (e) { console.warn('[interactive-stage] Failed to reconcile stale command conflict', e) }
    return false
  }

  async function send(override?: { message?: string; rewindTurnId?: string; attachments?: File[]; startOpening?: boolean; resumeAfterSwitch?: boolean; onSubmissionAccepted?: () => void }) {
    const startOpening = override?.startOpening === true, resumeAfterSwitch = override?.resumeAfterSwitch === true
    const rawMsg = (override?.message ?? input).trim(), files = override?.attachments || [], rewindTurnId = override?.rewindTurnId ?? editingTurnId
    const resumeID = !startOpening && (!streaming || resumeAfterSwitch) && !rewindTurnId ? readRuntime().pendingInterruptionId.trim() : ''
    const resumeEmpty = Boolean(!startOpening && resumeID && !rawMsg && !files.length)
    const message = resumeEmpty ? 'Continue.' : rawMsg, displayMessage = startOpening ? '' : resumeEmpty ? t('chat.input.resume') : rawMsg
    if ((!message && !files.length && !startOpening) || !storyId || branchTerminal || (blocked && !resumeAfterSwitch) || busyRef.current) return false

    const accept = () => { onSubmissionAccepted(); override?.onSubmissionAccepted?.() }
    let uploads: ChatAttachmentUpload[] = []
    if (files.length) { try { uploads = await filesToAttachmentUploads(files) } catch (e) { appendError(e); return false } }

    if (!resumeAfterSwitch && (streaming || readRuntime().phase === 'suspended')) {
      const rt = readRuntime()
      if (rt.abortPending || !rt.operationId || (rt.phase !== 'suspended' && rt.connection !== 'connected')) return false
      return withLock(false, true, async () => {
        try {
          const scenes = uniqueStrings([...styleScenes, ...parseInlineStyleScenes(message)].map((s) => s.trim()).filter(Boolean))
          await runTargeted(
            agentCommandRetryKey(rt.operationId, 'follow_up', { message, style_scenes: scenes, attachments: attachmentUploadsRetryIdentity(uploads) }),
            (commandId) => ({ type: 'follow_up', commandId, targetOperationId: rt.operationId, storyId, branchId, input: { message, styleScenes: scenes, ...(uploads.length ? { attachments: uploads } : {}) } }),
            (commandId, receipt) => {
              if (rt.phase !== 'suspended') recoveryAbortRef.current = null
              setStageRuntime((c) => c.operationId !== rt.operationId ? c : { ...c, cursor: Math.max(c.cursor, receipt.cursor), operationId: receipt.operation_id, ...(c.phase !== 'suspended' ? { recoveryPaused: false, recoveryAbortAvailable: false } : {}), queue: mergeProjectedAgentQueue(c.queue, { command_id: commandId, operation_id: receipt.operation_id, delivery: 'follow_up', message }) })
            },
          )
          accept()
          if (readRuntime().phase === 'suspended') await refreshProjection('disconnected')
          return true
        } catch (err) { await reconcileConflict(err); appendError(err); return false }
      })
    }

    if (message === '/compact' && !uploads.length) {
      if (!storyId || streaming) return false
      updateStageRun({ streaming: true, activityContent: t('chat.contextCompaction.status.running') }); setMessages([])
      try { await compactInteractiveContext(storyId, branchId); await onDone(); setMessages([]); accept(); return true }
      catch (err) { setMessages([dataMsg('agent-error', 'error', err instanceof Error ? err.message : t('storyStage.contextCompaction.failed'))]); return false }
      finally { updateStageRun({ streaming: false, activityContent: '' }) }
    }

    setBusy(true); prepareLiveRun(displayMessage, rewindTurnId, attachmentDescriptors(files), startOpening)
    const ac = new AbortController(); stageAbortControllers.set(stageKey, ac)
    const req = {
      mode: 'story' as const, story_id: storyId, branch: branchId, ...(startOpening ? { start_opening: true } : { message }),
      resume_interruption_id: resumeID || undefined, attachments: uploads,
      style_scenes: startOpening ? [] : uniqueStrings([...styleScenes, ...parseInlineStyleScenes(message)]), regenerate_from_turn_id: rewindTurnId || undefined,
    }
    const retryKey = agentCommandRetryKey('', 'start_turn', { ...req, attachments: attachmentUploadsRetryIdentity(uploads) })
    const command_id = rememberAgentCommandID(cmdIDsRef.current, retryKey, createAgentCommandID)
    try {
      const stream = await sendInteractiveMessage({ ...req, command_id, signal: ac.signal })
      cmdIDsRef.current.delete(retryKey); accept(); setBusy(false)
      const outcome = await observeStream(stream, ac)
      if (outcome.terminalEventReceived) await settleCompletedStream(outcome, ac)
      return true
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) cmdIDsRef.current.delete(retryKey)
      handleStreamError(error)
      if (agentCommandErrorCode(error) === 'agent_runtime.operation_paused') { try { await refreshProjection('disconnected') } catch { /* ignore */ } }
      finishRun(ac); return false
    }
  }

  const stop = () => withLock(undefined, !stageRun.runtime.abortPending, async () => {
    setActivity(t('storyStage.activity.aborting'))
    try {
      const recAction = recoveryAbortRef.current
      let taskID = ''
      if (recAction) {
        try {
          const receipt = await recoverInteractiveAgentRuntime({ storyId, branchId, action: recAction })
          if (!receiptMatches(receipt, recAction)) throw new Error(t('chat.runtime.operationChanged'))
          recoveryAbortRef.current = null
          setStageRuntime((c) => ({ ...c, cursor: Math.max(c.cursor, receipt.cursor), recoveryPaused: false, recoveryAbortAvailable: false, abortPending: true }))
          taskID = String(receipt.task_id || '').trim()
        } catch (err) {
          if (isKnownAgentCommandOutcome(err)) { recoveryAbortRef.current = null; setStageRuntime((c) => ({ ...c, recoveryAbortAvailable: false })) }
          throw new Error(agentCommandErrorMessage(err, t))
        }
      } else {
        const rt = requireOp()
        if (!rt.abortPending) {
          await runTargeted(
            agentCommandRetryKey(rt.operationId, 'abort', { reason: 'user_requested' }),
            (commandId) => ({ type: 'abort', commandId, targetOperationId: rt.operationId, storyId, branchId, reason: 'user_requested' }),
            (_, r) => setStageRuntime((c) => c.operationId !== rt.operationId ? c : { ...c, cursor: Math.max(c.cursor, r.cursor), operationId: r.operation_id, abortPending: true }),
          )
        }
      }
      if (taskID) launchObserver({ ...(await getActiveInteractiveChat(storyId, branchId)), task_id: taskID, runtime_recoverable: false })
    } catch (error) { setActivity(''); if (!(await reconcileConflict(error))) appendError(error) }
  })

  const submitQueuedControl = (item: AgentRuntimeQueuedCommand, action: AgentQueuedCommandAction, reason?: string) =>
    withLock(false, !stageRun.runtime.abortPending, async () => {
      setQueueActionPendingCommandID(item.command_id)
      try {
        const rt = action === 'steer_queued' ? requireOp() : readRuntime(), opId = item.operation_id
        if (!opId || (action === 'steer_queued' && opId !== rt.operationId) || !rt.queue.some((c) => c.command_id === item.command_id && c.operation_id === opId)) throw new Error(t('chat.runtime.invalidCommand'))
        await runTargeted(
          agentCommandRetryKey(opId, action, { target_command_id: item.command_id, ...(reason ? { reason } : {}) }),
          (commandId) => ({ type: action, commandId, targetOperationId: opId, targetCommandId: item.command_id, storyId, branchId, ...(reason ? { reason } : {}) }),
          (_, r) => {
            if (action === 'steer_queued' && rt.phase !== 'suspended') recoveryAbortRef.current = null
            setStageRuntime((c) => action === 'steer_queued' && c.operationId !== opId ? c : {
              ...c, cursor: Math.max(c.cursor, r.cursor), ...(action === 'steer_queued' && c.phase !== 'suspended' ? { recoveryPaused: false, recoveryAbortAvailable: false } : {}),
              queue: action === 'cancel_queued' ? c.queue.filter((q) => q.command_id !== item.command_id) : c.queue.map((q) => (q.command_id === item.command_id ? { ...q, steer_requested: true } : q)),
            })
          },
        )
        if (readRuntime().phase === 'suspended') await refreshProjection('disconnected')
        return true
      } catch (err) { appendError(err); return false }
      finally { setQueueActionPendingCommandID('') }
    })

  const suspend = () => withLock(undefined, Boolean(stageRun.runtime.operationId), async () => {
    try {
      await runTargeted(agentCommandRetryKey(stageRun.runtime.operationId, 'suspend', {}), (commandId) => ({ type: 'suspend', commandId, targetOperationId: stageRun.runtime.operationId, storyId, branchId }), () => undefined)
      await refreshProjection('connected')
    } catch (error) { if (!(await reconcileConflict(error))) appendError(error) }
  })

  const resumeTask = async () => {
    if (busyRef.current) return
    setBusy(true)
    try {
      const active = await getActiveInteractiveChat(storyId, branchId)
      if (!active.runtime_recoverable && !active.active && active.pending_interruption_id) {
        project(active, 'disconnected'); setBusy(false); await send({ message: '', resumeAfterSwitch: true }); return
      }
      const rec = await recoverRuntime(active, true)
      setStageRuntime((c) => ({ ...c, streamEventCursor: '' }))
      launchObserver(rec)
    } catch (error) { appendError(error) } finally { setBusy(false) }
  }

  const abandonPendingTurn = () => withLock(undefined, Boolean(storyId), async () => {
    try {
      const cur = await getActiveInteractiveChat(storyId, branchId), id = cur.pending_interruption_id?.trim()
      if (!id || cur.active || cur.phase !== 'idle') throw new Error(t('chat.runtime.operationChanged'))
      await abandonInteractivePendingTurn(storyId, branchId, id)
      await refreshProjection('disconnected'); await onDone({ silent: true })
    } catch (error) { appendError(error) }
  })

  return {
    commandSubmitting, queueActionPendingCommandID, optimisticImages, generatingTurnId, imageErrors,
    generateImageForTurn, cancelImageGeneration,
    project, setMessages, setActivity, abandonPendingTurn, send, stop, suspend, resumeTask,
    steerQueuedCommand: (item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'steer_queued'),
    deleteQueuedCommand: (item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'cancel_queued', 'user_deleted'),
  }
}

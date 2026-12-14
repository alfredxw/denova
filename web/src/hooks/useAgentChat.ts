import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { isProjectChangeForProject, type WorkspaceChangeEvent } from '@/features/changes/types'
import { fetchProjectSettings, fetchSettings } from '@/features/settings/api'
import { agentCommandErrorCode, agentCommandErrorMessage, agentCommandRetryKey, isKnownAgentCommandOutcome, mergeProjectedAgentQueue, rememberAgentCommandID } from '@/lib/agent-command'
import { agentViewContent, type AgentPartRef } from '@/lib/agent-message-view'
import { localizeAgentRuntimeError, localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import { AgentChatTransport, buildAgentChatRequestBody, type AgentChatRequestMetadata } from '@/lib/agent-ui'
import { createAgentCommandID, type AgentQueuedCommandAction, type AgentRuntimeQueuedCommand, type ContextAnalysis, type IDEContext, type SessionSummary, type TextSelection } from '@/lib/api'
import { APIError, isSSEStreamStaleError, withErrorLogID } from '@/lib/api-client'
import type { AgentPageContext } from '@/lib/api-client/types'
import { attachmentDescriptors, attachmentUploadsRetryIdentity, filesToAttachmentUploads, type ChatAttachmentDescriptor, type ChatAttachmentUpload } from '@/lib/chat-attachments'
import { formatApprovedPlanExecutionMessage } from '@/lib/plan-mode'
import { STREAMING_RENDER_INTERVAL_MS } from '@/lib/streaming/raf-update-batcher'
import { toast } from '@/lib/toast'
import type { AgentChatClient } from './agent-chat-client'
import {
  agentBypassCommand,
  appendDataMessage,
  buildUserMessageReferences,
  collectPlanUserContext,
  findAgentMessageView,
  markPlanUIMessageAction,
  normalizeIDEContext,
  parseInlineReferences,
  parseInlineStyleScenes,
  planModeForSession,
  readChatPlanModes,
  writeChatPlanModes,
} from './agent-chat-state'
import { useWritingAgentHistory } from './use-agent-history'
import { useWritingAgentRuntimeRecovery, type WritingDisplayRehydrateRequest, type WritingTaskStatus } from './use-agent-runtime-recovery'
import { useAgentStream } from './use-agent-stream'

interface ChatOptions {
  projectId?: string
  client: AgentChatClient
  onAgentFileChange?: (path?: string) => void | Promise<void>
  onWorkspaceChange?: (event: WorkspaceChangeEvent) => void | Promise<void>
}

export interface ChatSendOptions {
  pageContext?: AgentPageContext
  attachments?: File[]
  writingSkill?: string
  ideContext?: IDEContext
  imagePresetId?: string
  tellerId?: string
  planMode?: boolean
  displayMessage?: string
  hideUserMessage?: boolean
  reviewFeedback?: Array<{ source?: 'workspace_change' | 'document'; reviewThreadId: string; commentIds: string[] }>
  reviewFeedbackDisplay?: { comments: Array<{ id: string; body: string; path?: string; review_path?: string; review_line?: number }> }
  loreReferenceLabels?: Record<string, string>
  onSubmissionStart?: () => void
  onSubmissionAccepted?: () => void
  onSubmissionError?: () => void
}

interface ComposerRefSnapshot {
  composerReferences: string[]
  composerLoreReferences: string[]
  composerStyleScenes: string[]
  composerTextSelections: TextSelection[]
}

interface QueuedComposerDraft extends ComposerRefSnapshot {
  message: string
  restoreSubmission?: () => void
}

const VALID_TASK_STATUSES = new Set<WritingTaskStatus>(['running', 'suspended', 'done', 'aborted', 'error'])

export function useAgentChat({ projectId = '', client, onAgentFileChange, onWorkspaceChange }: ChatOptions) {
  const { t } = useTranslation()
  const terminalDiagnosticReceived = useRef(false)
  const transport = useMemo(() => new AgentChatTransport(client.transportOptions), [client])
  const [runtimeRecoverySignal, setRuntimeRecoverySignal] = useState(0)
  const projectStreamCycleRef = useRef<(operationID: string, cycle?: number) => void>(() => undefined)
  const refreshSessionsRef = useRef<() => Promise<SessionSummary[]>>(async () => [])
  const [displayRehydrateRequest, setDisplayRehydrateRequest] = useState<WritingDisplayRehydrateRequest | null>(null)

  const { messages: uiMessages, setMessages: setUIMessages, sendMessage, resumeStream, stop: stopAIStream, status, error, completion, retryInfo } = useAgentStream({
    transport,
    throttle: STREAMING_RENDER_INTERVAL_MS,
    onTurnEvent: (turnEvent) => {
      const data = turnEvent.data || {}
      switch (turnEvent.event) {
        case 'error':
          terminalDiagnosticReceived.current = data.terminal === true
          toast.error(localizeAgentRuntimeError(data, t('chat.activity.unknownError'), t))
          return
        case 'goal_evaluation_failed':
          toast.error(t('chat.activity.goalEvaluationFailed'))
          return
        case 'cycle_started': {
          const commandID = typeof data.command_id === 'string' ? data.command_id.trim() : ''
          const attachments = data.attachments as ChatAttachmentDescriptor[] | undefined
          if (commandID && Array.isArray(attachments) && attachments.length > 0) {
            setUIMessages((cur) => cur.map((item) => item.kind === 'user' && item.id === commandID ? { ...item, metadata: { ...item.metadata, attachments } } : item))
          }
          const operationID = typeof data.operation_id === 'string' ? data.operation_id.trim() : ''
          const cycle = typeof data.cycle === 'number' ? data.cycle : Number(data.cycle)
          projectStreamCycleRef.current(operationID, Number.isSafeInteger(cycle) ? cycle : undefined)
          return
        }
        case 'rehydrate_required': {
          const taskID = typeof data.task_id === 'string' ? data.task_id.trim() : ''
          const cursor = typeof data.cursor === 'number' ? data.cursor : Number(data.cursor)
          if (taskID && Number.isSafeInteger(cursor) && cursor >= 0) {
            setDisplayRehydrateRequest((cur) => ({
              signal: (cur?.signal || 0) + 1,
              taskID,
              cursor,
              settled: data.settled === true,
              status: VALID_TASK_STATUSES.has(data.status as WritingTaskStatus) ? (data.status as WritingTaskStatus) : undefined,
              terminalReason: typeof data.terminal_reason === 'string' ? data.terminal_reason.trim() : undefined,
              terminalReasonTruncated: data.terminal_reason_truncated === true,
            }))
          }
          return
        }
        case 'recovery_required':
          setRuntimeRecoverySignal((c) => c + 1)
          return
        case 'workspace_change': {
          const event = data as WorkspaceChangeEvent
          if (!projectId || !isProjectChangeForProject(event, projectId)) return
          window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: event }))
          void onWorkspaceChange?.(event)
          return
        }
      }
    },
    onError: (err) => {
      if ((err instanceof APIError && err.code === 'agent_runtime.rehydrate_required') || isSSEStreamStaleError(err)) return
      if (terminalDiagnosticReceived.current) { terminalDiagnosticReceived.current = false; return }
      toast.error(withErrorLogID(err.message || t('chat.activity.unknownError'), err))
    },
    onFinish: () => {
      terminalDiagnosticReceived.current = false
      void onAgentFileChange?.()
      void refreshSessionsRef.current()
    },
  })

  const messages = useMemo(() => uiMessages.filter((item) => item.kind !== 'error'), [uiMessages])
  const transportStreaming = status === 'submitted' || status === 'streaming'
  const history = useWritingAgentHistory({ setMessages: setUIMessages, client, transportStreaming })
  const { activeSessionId, loadHistory, loadHistoryAuthoritative, loadSessions, setActiveSessionId } = history
  refreshSessionsRef.current = loadSessions

  const [references, setReferences] = useState<string[]>([])
  const [loreReferences, setLoreReferences] = useState<string[]>([])
  const [styleScenes, setStyleScenes] = useState<string[]>([])
  const [textSelections, setTextSelections] = useState<TextSelection[]>([])
  const [defaultPlanMode, setDefaultPlanMode] = useState(false)
  const [planModes, setPlanModes] = useState<Record<string, boolean>>(() => readChatPlanModes())
  const [abortPending, setAbortPending] = useState(false)
  const [commandSubmitting, setCommandSubmitting] = useState(false)
  const [sessionTransitionPending, setSessionTransitionPending] = useState(false)
  const [queueActionPendingCommandID, setQueueActionPendingCommandID] = useState('')
  const commandSubmittingRef = useRef(false)
  const sessionTransitionPendingRef = useRef(false)
  const retryCommandIDsRef = useRef(new Map<string, string>())
  const initialStartCommandIDsRef = useRef(new Map<string, string>())
  const queuedComposerDraftsRef = useRef(new Map<string, QueuedComposerDraft>())
  const commandBindingRef = useRef({ client, projectId, sessionID: '' })
  commandBindingRef.current = { client, projectId, sessionID: client.fixedSessionId || activeSessionId }
  const projectedOperationIDRef = useRef('')
  const activePlanMode = planModeForSession(planModes, activeSessionId, defaultPlanMode)

  const clearComposerRefs = useCallback((snap: ComposerRefSnapshot) => {
    setReferences((c) => c.filter((x) => !snap.composerReferences.includes(x)))
    setLoreReferences((c) => c.filter((x) => !snap.composerLoreReferences.includes(x)))
    setStyleScenes((c) => c.filter((x) => !snap.composerStyleScenes.includes(x)))
    setTextSelections((c) => c.filter((x) => !snap.composerTextSelections.includes(x)))
  }, [])

  const restoreComposerRefs = useCallback((snap: ComposerRefSnapshot) => {
    setReferences((c) => Array.from(new Set([...snap.composerReferences, ...c])))
    setLoreReferences((c) => Array.from(new Set([...snap.composerLoreReferences, ...c])))
    setStyleScenes((c) => Array.from(new Set([...snap.composerStyleScenes, ...c])))
    setTextSelections((c) => [...snap.composerTextSelections.filter((x) => !c.includes(x)), ...c])
  }, [])

  useEffect(() => {
    let cancelled = false
    const req = projectId.trim() ? fetchProjectSettings(projectId) : fetchSettings()
    req.then((data) => { if (!cancelled) setDefaultPlanMode(data.effective?.plan_mode_default === true) })
      .catch((e) => console.warn('Failed to load the default Plan Mode setting', e))
    return () => { cancelled = true }
  }, [projectId])

  const setActivePlanMode = useCallback((value: boolean) => {
    const id = activeSessionId || 'default'
    setPlanModes((cur) => { const next = { ...cur, [id]: value }; writeChatPlanModes(next); return next })
  }, [activeSessionId])
  const togglePlanMode = useCallback(() => setActivePlanMode(!activePlanMode), [activePlanMode, setActivePlanMode])

  const notifyDisplayRehydrated = useCallback(() => {
    appendDataMessage(setUIMessages, 'data-agent-system', { content: t('chat.activity.displayRehydrated') })
  }, [setUIMessages, t])

  const restoreDisplayTerminal = useCallback((req: WritingDisplayRehydrateRequest) => {
    if (req.status === 'error') toast.error(localizeAgentRuntimeReason(req.terminalReason, t('chat.activity.unknownError'), t))
    else if (req.status === 'aborted') toast.info(t('chat.activity.abortMessage'))
  }, [t])

  const { abortRecovery, markSubmissionAccepted, resumeTask: continueTask, projectStreamCycle, recoveryPending, recoveryFailed, resumeActiveChat, synchronizeActiveChat, runtimeProjection, setRuntimeProjection } = useWritingAgentRuntimeRecovery({
    activeSessionId, displayRehydrateRequest, loadHistoryAuthoritative, onDisplayRehydrated: notifyDisplayRehydrated,
    onDisplayTerminalRestored: restoreDisplayTerminal, onSettled: () => setAbortPending(false), runtimeRecoverySignal,
    resumeStream, transport, transportError: error, transportStatus: status, transportCompletion: completion, transportStreaming, client,
  })
  projectStreamCycleRef.current = projectStreamCycle

  const isStreaming = transportStreaming || recoveryPending
  const isExecutionActive = transportStreaming || runtimeProjection?.active === true
  const activityContent = recoveryPending ? t('chat.activity.recovering') : retryInfo && transportStreaming
    ? t(retryInfo.output_state === 'complete' ? 'chat.activity.modelRepair' : 'chat.activity.modelRetry', {
      attempt: Number(retryInfo.attempt) + 1, total: Number(retryInfo.max_attempts), seconds: Math.ceil(Number(retryInfo.delay_ms) / 1000),
    }) : status === 'submitted' ? t('chat.activity.thinking') : ''

  useEffect(() => {
    const pending = runtimeProjection?.pending_asks ?? (runtimeProjection?.pending_ask ? [runtimeProjection.pending_ask] : [])
    for (const q of pending) appendDataMessage(setUIMessages, 'data-agent-ask', { ...q })
  }, [runtimeProjection?.pending_ask, runtimeProjection?.pending_asks, setUIMessages])

  useEffect(() => {
    const opID = runtimeProjection?.active_operation_id?.trim() || ''
    if (projectedOperationIDRef.current && projectedOperationIDRef.current !== opID) setAbortPending(false)
    projectedOperationIDRef.current = opID
  }, [runtimeProjection?.active_operation_id])

  useEffect(() => {
    const queuedIDs = new Set((runtimeProjection?.queue || []).map((item) => item.command_id))
    for (const id of queuedComposerDraftsRef.current.keys()) if (!queuedIDs.has(id)) queuedComposerDraftsRef.current.delete(id)
  }, [runtimeProjection?.queue])

  const addReference = useCallback((path: string) => setReferences((p) => Array.from(new Set([...p, path]))), [])
  const removeReference = useCallback((path: string) => setReferences((p) => p.filter((x) => x !== path)), [])
  const addLoreReference = useCallback((id: string) => setLoreReferences((p) => Array.from(new Set([...p, id]))), [])
  const removeLoreReference = useCallback((id: string) => setLoreReferences((p) => p.filter((x) => x !== id)), [])
  const addStyleScene = useCallback((scene: string) => setStyleScenes((p) => Array.from(new Set([...p, scene]))), [])
  const removeStyleScene = useCallback((scene: string) => setStyleScenes((p) => p.filter((x) => x !== scene)), [])
  const clearReferences = useCallback(() => setReferences([]), [])
  const clearStyleScenes = useCallback(() => setStyleScenes([]), [])
  const addTextSelection = useCallback((sel: TextSelection) => setTextSelections((p) => [...p, sel]), [])
  const removeTextSelection = useCallback((index: number) => setTextSelections((p) => p.filter((_, i) => i !== index)), [])

  const prepareAgentRequest = useCallback((input: string, forcedPlanMode?: boolean) => {
    if (input.startsWith('/') && ['clear', 'compact', 'status', 'help'].includes(input.slice(1).split(' ')[0])) {
      throw new Error(t('chat.contextAnalysis.commandUnavailable'))
    }
    let planMode = forcedPlanMode ?? activePlanMode
    let userMessage = input
    if (input.startsWith('/plan')) {
      planMode = true
      userMessage = input.replace(/^\/plan\s*/, '').trim()
      if (!userMessage) throw new Error(t('chat.planUsage'))
    }
    return {
      message: userMessage,
      references: Array.from(new Set([...references, ...parseInlineReferences(userMessage)])),
      loreReferences: Array.from(new Set(loreReferences)),
      styleScenes: Array.from(new Set([...styleScenes, ...parseInlineStyleScenes(userMessage)])),
      textSelections,
      composerReferences: references,
      composerLoreReferences: loreReferences,
      composerStyleScenes: styleScenes,
      composerTextSelections: textSelections,
      planMode,
    }
  }, [activePlanMode, loreReferences, references, styleScenes, t, textSelections])

  const reconcileStaleCommandConflict = useCallback(async (err: unknown, targetSessionID: string) => {
    const code = agentCommandErrorCode(err)
    if (code !== 'agent_runtime.invalid_phase' && code !== 'agent_runtime.target_operation_mismatch') return false
    try {
      const projection = await client.getActiveChatTask(targetSessionID)
      setRuntimeProjection(projection)
      if (!projection.active && !projection.runtime_recoverable) {
        if (transportStreaming) stopAIStream()
        setAbortPending(false)
        await loadHistoryAuthoritative(targetSessionID)
        return true
      }
      const nextOp = projection.active_operation_id?.trim() || ''
      if (transportStreaming && projection.active && nextOp && nextOp !== (runtimeProjection?.active_operation_id?.trim() || '')) {
        stopAIStream()
        await resumeActiveChat(targetSessionID)
        return true
      }
    } catch (refreshError) {
      console.warn('[useAgentChat] Failed to reconcile stale runtime command conflict', { targetSessionID, refreshError })
    }
    return false
  }, [client, loadHistoryAuthoritative, resumeActiveChat, runtimeProjection?.active_operation_id, setRuntimeProjection, stopAIStream, transportStreaming])

  const send = useCallback(async (input: string, sendOptions: ChatSendOptions = {}) => {
    if (sessionTransitionPendingRef.current) return false
    let targetSessionID = (client.fixedSessionId || activeSessionId).trim()
    if (!targetSessionID) {
      const available = await loadSessions()
      targetSessionID = (client.fixedSessionId || available.find((s) => s.active)?.id || available[0]?.id || '').trim()
      if (!targetSessionID) { toast.error(t('chat.sessionUnavailable')); return false }
    }
    const resumeInterruptionID = isStreaming ? '' : runtimeProjection?.pending_interruption_id?.trim() || ''
    const resumeFromEmpty = Boolean(resumeInterruptionID && !input.trim() && !sendOptions.attachments?.length)
    const canonicalInput = resumeFromEmpty ? 'Continue.' : input
    const command = isStreaming || sendOptions.attachments?.length ? '' : agentBypassCommand(canonicalInput)
    if (command) {
      const result = await client.executeCommand(command)
      if (command === 'compact') await loadHistory()
      appendDataMessage(setUIMessages, 'data-agent-system', { content: result })
      return true
    }

    let prepared: ReturnType<typeof prepareAgentRequest>
    try { prepared = prepareAgentRequest(canonicalInput, sendOptions.planMode) }
    catch (e) { toast.error((e as Error).message); return false }
    if (prepared.planMode !== activePlanMode || sendOptions.planMode !== undefined) setActivePlanMode(prepared.planMode)

    let attachmentUploads: ChatAttachmentUpload[] = []
    if (sendOptions.attachments?.length) {
      try { attachmentUploads = await filesToAttachmentUploads(sendOptions.attachments) }
      catch (err) { toast.error(t('chat.attachment.readFailed', { error: String(err) })); return false }
    }

    const body = buildAgentChatRequestBody({
      resume_interruption_id: resumeInterruptionID || undefined,
      references: prepared.references,
      lore_references: prepared.loreReferences,
      style_scenes: prepared.styleScenes,
      selections: prepared.textSelections.map((s) => ({ file_name: s.fileName, start_line: s.startLine, end_line: s.endLine, content: s.content })),
      ide_context: normalizeIDEContext(sendOptions.ideContext),
      page_context: sendOptions.pageContext,
      plan_mode: prepared.planMode,
      writing_skill: sendOptions.writingSkill,
      image_preset_id: sendOptions.imagePresetId,
      teller_id: sendOptions.tellerId,
      comment_ids: sendOptions.reviewFeedback?.flatMap((f) => f.commentIds),
      attachments: attachmentUploads,
    }) as Record<string, unknown>
    body.message = prepared.message
    if (sendOptions.displayMessage?.trim()) body.display_message = sendOptions.displayMessage
    body.session_id = targetSessionID
    const retryBody = { ...body, attachments: attachmentUploadsRetryIdentity(attachmentUploads) }
    const userReferences = buildUserMessageReferences(prepared, sendOptions)

    if (isStreaming || runtimeProjection?.phase === 'suspended') {
      if (abortPending || commandSubmittingRef.current) return false
      const operationID = runtimeProjection?.active_operation_id?.trim()
      if ((!runtimeProjection?.active && runtimeProjection?.phase !== 'suspended') || !operationID) {
        toast.error(t('chat.runtime.operationUnavailable'))
        return false
      }
      const delivery = 'follow_up' as const
      const retryKey = agentCommandRetryKey(operationID, delivery, retryBody)
      const commandID = rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID)
      commandSubmittingRef.current = true
      setCommandSubmitting(true)
      try {
        const receipt = await client.submitChatCommand(delivery, commandID, operationID, targetSessionID, body)
        retryCommandIDsRef.current.delete(retryKey)
        queuedComposerDraftsRef.current.set(commandID, { ...prepared, message: sendOptions.displayMessage || prepared.message, restoreSubmission: sendOptions.onSubmissionError })
        setRuntimeProjection((cur) => !cur || cur.active_operation_id !== operationID ? cur : {
          ...cur,
          cursor: receipt.cursor,
          active_operation_id: receipt.operation_id,
          ...(cur.phase !== 'suspended' ? { recovery_paused: false, runtime_recoverable: false, recovery_actions: [] } : {}),
          queue: mergeProjectedAgentQueue(cur.queue, { command_id: commandID, operation_id: receipt.operation_id, delivery, message: sendOptions.displayMessage || prepared.message }),
        })
        clearComposerRefs(prepared)
        sendOptions.onSubmissionStart?.()
        sendOptions.onSubmissionAccepted?.()
        if (runtimeProjection?.phase === 'suspended') {
          try { setRuntimeProjection(await client.getActiveChatTask(targetSessionID)) }
          catch (err) { console.warn('[useAgentChat] Failed to refresh runtime after accepted follow-up', { targetSessionID, error: err }) }
        }
        return true
      } catch (err) {
        if (isKnownAgentCommandOutcome(err)) retryCommandIDsRef.current.delete(retryKey)
        sendOptions.onSubmissionError?.()
        await reconcileStaleCommandConflict(err, targetSessionID)
        toast.error(agentCommandErrorMessage(err, t))
        return false
      } finally {
        commandSubmittingRef.current = false
        setCommandSubmitting(false)
      }
    }

    const initialRetryKey = agentCommandRetryKey('', 'start_turn', retryBody)
    const initialCommandID = rememberAgentCommandID(initialStartCommandIDsRef.current, initialRetryKey, createAgentCommandID)
    body.command_id = initialCommandID
    let submissionStarted = false
    try {
      const pendingRequest = sendMessage(
        {
          id: initialCommandID,
          kind: 'user',
          text: sendOptions.displayMessage || (resumeFromEmpty ? t('chat.input.resume') : '') || canonicalInput,
          metadata: {
            ...(sendOptions.hideUserMessage ? { display_hidden: true } : {}),
            ...(userReferences.length ? { user_references: userReferences } : {}),
            ...(sendOptions.attachments?.length ? { attachments: attachmentDescriptors(sendOptions.attachments) } : {}),
          },
        },
        {
          body,
          metadata: { onSubmissionAccepted: () => { markSubmissionAccepted(); sendOptions.onSubmissionAccepted?.() } } satisfies AgentChatRequestMetadata,
        },
      )
      clearComposerRefs(prepared)
      submissionStarted = true
      sendOptions.onSubmissionStart?.()
      await pendingRequest
      const acceptance = transport.takeInitialSubmissionOutcome(initialCommandID, 'accepted')
      if (acceptance === 'accepted') { initialStartCommandIDsRef.current.delete(initialRetryKey); return true }
      if (acceptance === 'rejected') {
        initialStartCommandIDsRef.current.delete(initialRetryKey)
        setUIMessages((c) => c.filter((item) => item.id !== initialCommandID))
      }
      restoreComposerRefs(prepared)
      sendOptions.onSubmissionError?.()
      if (acceptance === 'uncertain') await resumeActiveChat(targetSessionID)
      return false
    } catch (e) {
      const acceptance = transport.takeInitialSubmissionOutcome(initialCommandID)
      if (acceptance !== 'uncertain') {
        initialStartCommandIDsRef.current.delete(initialRetryKey)
        setUIMessages((c) => c.filter((item) => item.id !== initialCommandID))
      }
      if (submissionStarted) { restoreComposerRefs(prepared); sendOptions.onSubmissionError?.() }
      if (acceptance === 'uncertain') await resumeActiveChat(targetSessionID)
      toast.error(t('chat.activity.requestFailed', { error: String(e) }))
      return false
    }
  }, [abortPending, activePlanMode, activeSessionId, clearComposerRefs, client, isStreaming, loadHistory, loadSessions, markSubmissionAccepted, prepareAgentRequest, reconcileStaleCommandConflict, restoreComposerRefs, resumeActiveChat, runtimeProjection, sendMessage, setActivePlanMode, setRuntimeProjection, setUIMessages, t, transport])

  const submitQueuedControl = useCallback(async (item: AgentRuntimeQueuedCommand, action: AgentQueuedCommandAction, reason?: string) => {
    if (abortPending || commandSubmittingRef.current || sessionTransitionPendingRef.current) return false
    const operationID = item.operation_id.trim()
    const targetSessionID = (client.fixedSessionId || activeSessionId).trim()
    const bindingIsCurrent = () => {
      const cur = commandBindingRef.current
      return cur.client === client && cur.projectId === projectId && cur.sessionID === targetSessionID && !sessionTransitionPendingRef.current
    }
    if (action === 'steer_queued' && ((!runtimeProjection?.active && runtimeProjection?.phase !== 'suspended') || operationID !== runtimeProjection?.active_operation_id)) {
      toast.error(t('chat.runtime.operationUnavailable'))
      return false
    }
    if (!operationID || !runtimeProjection?.queue?.some((c) => c.command_id === item.command_id && c.operation_id === operationID)) {
      toast.error(t('chat.runtime.invalidCommand'))
      return false
    }
    const retryKey = agentCommandRetryKey(operationID, action, { target_command_id: item.command_id, ...(reason ? { reason } : {}) })
    const commandID = rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID)
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    setQueueActionPendingCommandID(item.command_id)
    try {
      const receipt = await client.submitQueuedChatCommand(action, commandID, operationID, item.command_id, targetSessionID, reason)
      retryCommandIDsRef.current.delete(retryKey)
      if (!bindingIsCurrent()) return false
      setRuntimeProjection((cur) => {
        if (!cur || (action === 'steer_queued' && cur.active_operation_id !== operationID)) return cur
        const queue = action === 'cancel_queued'
          ? (cur.queue || []).filter((c) => c.command_id !== item.command_id)
          : (cur.queue || []).map((c) => (c.command_id === item.command_id ? { ...c, steer_requested: true } : c))
        return {
          ...cur,
          cursor: Math.max(cur.cursor || 0, receipt.cursor),
          ...(action === 'steer_queued' && cur.phase !== 'suspended' ? { recovery_paused: false, runtime_recoverable: false, recovery_actions: [] } : {}),
          queue,
        }
      })
      if (action === 'steer_queued' && runtimeProjection?.phase === 'suspended') {
        const projection = await client.getActiveChatTask(targetSessionID)
        if (bindingIsCurrent()) setRuntimeProjection(projection)
      }
      return true
    } catch (err) {
      if (isKnownAgentCommandOutcome(err)) retryCommandIDsRef.current.delete(retryKey)
      if (bindingIsCurrent()) toast.error(agentCommandErrorMessage(err, t))
      return false
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
      setQueueActionPendingCommandID('')
    }
  }, [abortPending, activeSessionId, client, projectId, runtimeProjection, setRuntimeProjection, t])

  const steerQueuedCommand = useCallback((item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'steer_queued'), [submitQueuedControl])
  const deleteQueuedCommand = useCallback(async (item: AgentRuntimeQueuedCommand) => {
    const accepted = await submitQueuedControl(item, 'cancel_queued', 'user_deleted')
    if (accepted) queuedComposerDraftsRef.current.delete(item.command_id)
    return accepted
  }, [submitQueuedControl])
  const editQueuedCommand = useCallback(async (item: AgentRuntimeQueuedCommand) => {
    const draft = queuedComposerDraftsRef.current.get(item.command_id)
    if (!(await submitQueuedControl(item, 'cancel_queued', 'returned_to_editor'))) return null
    queuedComposerDraftsRef.current.delete(item.command_id)
    if (draft) { restoreComposerRefs(draft); draft.restoreSubmission?.() }
    return draft?.message || item.message
  }, [restoreComposerRefs, submitQueuedControl])

  const analyzeContext = useCallback(async (input: string, sendOptions: ChatSendOptions = {}): Promise<ContextAnalysis> => {
    if (isStreaming) throw new Error(t('chat.contextAnalysis.streamingUnavailable'))
    const p = prepareAgentRequest(input)
    return client.analyzeChatContext(p.message, p.references, p.loreReferences, p.styleScenes, p.textSelections, p.planMode, sendOptions.writingSkill, sendOptions.ideContext, sendOptions.imagePresetId, sendOptions.tellerId, sendOptions.pageContext)
  }, [client, isStreaming, prepareAgentRequest, t])

  const approveProposedPlan = useCallback((ref: AgentPartRef) => {
    const planView = findAgentMessageView(messages, ref)
    const plan = planView ? agentViewContent(planView) : ''
    if (!plan.trim()) return
    setUIMessages((prev) => markPlanUIMessageAction(prev, ref, 'approved'))
    void send(formatApprovedPlanExecutionMessage(plan, collectPlanUserContext(messages, ref)), { planMode: false, hideUserMessage: true })
  }, [messages, send, setUIMessages])

  const exitPlanMode = useCallback(() => setActivePlanMode(false), [setActivePlanMode])

  const suspend = useCallback(async () => {
    const operationID = runtimeProjection?.active_operation_id?.trim()
    if (!operationID || commandSubmittingRef.current) return
    commandSubmittingRef.current = true; setCommandSubmitting(true)
    const key = agentCommandRetryKey(operationID, 'suspend', {})
    const sessionID = (client.fixedSessionId || activeSessionId).trim()
    try {
      await client.submitChatCommand('suspend', rememberAgentCommandID(retryCommandIDsRef.current, key, createAgentCommandID), operationID, sessionID)
      retryCommandIDsRef.current.delete(key)
      setRuntimeProjection(await client.getActiveChatTask(sessionID))
    } catch (err) {
      if (isKnownAgentCommandOutcome(err)) retryCommandIDsRef.current.delete(key)
      if (!(await reconcileStaleCommandConflict(err, sessionID))) toast.error(agentCommandErrorMessage(err, t))
    } finally { commandSubmittingRef.current = false; setCommandSubmitting(false) }
  }, [activeSessionId, client, reconcileStaleCommandConflict, runtimeProjection, setRuntimeProjection, t])

  const resumeTask = useCallback(async () => {
    try { await continueTask() } catch (err) { toast.error(agentCommandErrorMessage(err, t)) }
  }, [continueTask, t])

  const stop = useCallback(async () => {
    if (abortPending || commandSubmittingRef.current || sessionTransitionPendingRef.current) return
    let retryKey = ''
    commandSubmittingRef.current = true; setCommandSubmitting(true)
    try {
      if (await abortRecovery()) { setAbortPending(true); return }
      const operationID = runtimeProjection?.active_operation_id?.trim()
      if (!runtimeProjection?.active || !operationID) { toast.error(t('chat.runtime.operationUnavailable')); return }
      retryKey = agentCommandRetryKey(operationID, 'abort', { reason: 'user_requested' })
      const targetSessionID = (client.fixedSessionId || activeSessionId).trim()
      try {
        const receipt = await client.submitChatCommand('abort', rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID), operationID, targetSessionID, undefined, 'user_requested')
        retryCommandIDsRef.current.delete(retryKey)
        setAbortPending(true)
        setRuntimeProjection((cur) => cur && cur.active_operation_id === operationID ? { ...cur, cursor: receipt.cursor, active_operation_id: receipt.operation_id } : cur)
      } catch (err) {
        if (isKnownAgentCommandOutcome(err)) retryCommandIDsRef.current.delete(retryKey)
        if (!(await reconcileStaleCommandConflict(err, targetSessionID))) toast.error(agentCommandErrorMessage(err, t))
      }
    } catch (err) {
      if (retryKey && isKnownAgentCommandOutcome(err)) retryCommandIDsRef.current.delete(retryKey)
      toast.error(agentCommandErrorMessage(err, t))
    } finally { commandSubmittingRef.current = false; setCommandSubmitting(false) }
  }, [abortPending, abortRecovery, activeSessionId, client, reconcileStaleCommandConflict, runtimeProjection, setRuntimeProjection, t])

  const runSessionTransition = useCallback(async (mutation: () => Promise<SessionSummary>) => {
    if (sessionTransitionPendingRef.current) return
    sessionTransitionPendingRef.current = true; setSessionTransitionPending(true)
    stopAIStream()
    try {
      const session = await mutation()
      setActiveSessionId(session.id)
      setUIMessages([])
      await Promise.all([loadSessions(), loadHistoryAuthoritative(session.id)])
      await resumeActiveChat(session.id)
    } finally { sessionTransitionPendingRef.current = false; setSessionTransitionPending(false) }
  }, [loadHistoryAuthoritative, loadSessions, resumeActiveChat, setActiveSessionId, setUIMessages, stopAIStream])

  const createChatSession = useCallback((title?: string, customAgentId?: string) => runSessionTransition(() => client.createSession(title, customAgentId)), [client, runSessionTransition])
  const switchChatSession = useCallback(async (id: string) => { if (id && id !== activeSessionId) await runSessionTransition(() => client.switchSession(id)) }, [activeSessionId, client, runSessionTransition])
  const renameChatSession = useCallback(async (id: string, title: string) => { await client.renameSession(id, title); await loadSessions() }, [client, loadSessions])
  const deleteChatSession = useCallback((id: string) => runSessionTransition(() => client.deleteSession(id)), [client, runSessionTransition])

  return {
    messages, suspend, resumeTask, sessions: history.sessions, activeSessionId, sessionTransitionPending,
    isStreaming, isExecutionActive, runtimeProjection, abortPending, commandSubmitting, queueActionPendingCommandID,
    activityContent, recoveryFailed, references, loreReferences, styleScenes, textSelections,
    planMode: activePlanMode, setPlanMode: setActivePlanMode, togglePlanMode, send, analyzeContext,
    approveProposedPlan, exitPlanMode, stop, steerQueuedCommand, deleteQueuedCommand, editQueuedCommand,
    loadSessions, loadHistory, loadEarlierHistory: history.loadEarlierHistory, hasEarlierMessages: history.hasEarlierMessages,
    isLoadingEarlierHistory: history.isLoadingEarlierHistory, resumeActiveChat, synchronizeActiveChat,
    createChatSession, switchChatSession, renameChatSession, deleteChatSession,
    addReference, removeReference, addLoreReference, removeLoreReference,
    addStyleScene, removeStyleScene, addTextSelection, removeTextSelection, clearReferences, clearStyleScenes,
  }
}

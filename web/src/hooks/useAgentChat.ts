import type { AgentPageContext } from '@/lib/api-client/types'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useAgentStream } from './use-agent-stream'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { createAgentCommandID } from '@/lib/api'
import type { AgentQueuedCommandAction, AgentRuntimeQueuedCommand, ContextAnalysis, IDEContext, SessionSummary, TextSelection } from '@/lib/api'
import { APIError, isSSEStreamStaleError, withErrorLogID } from '@/lib/api-client'
import { fetchProjectSettings, fetchSettings } from '@/features/settings/api'
import { formatApprovedPlanExecutionMessage } from '@/lib/plan-mode'
import { agentCommandErrorCode, agentCommandErrorMessage, agentCommandRetryKey, isKnownAgentCommandOutcome, mergeProjectedAgentQueue, rememberAgentCommandID } from '@/lib/agent-command'
import { localizeAgentRuntimeError, localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import { AgentChatTransport, buildAgentChatRequestBody, type AgentChatRequestMetadata } from '@/lib/agent-ui'
import { agentViewContent, type AgentPartRef } from '@/lib/agent-message-view'
import { STREAMING_RENDER_INTERVAL_MS } from '@/lib/streaming/raf-update-batcher'
import { isProjectChangeForProject, type WorkspaceChangeEvent } from '@/features/changes/types'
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
import {
  useWritingAgentRuntimeRecovery,
  type WritingDisplayRehydrateRequest,
  type WritingTaskStatus,
} from './use-agent-runtime-recovery'
import type { AgentChatClient } from './agent-chat-client'
import { attachmentDescriptors, attachmentUploadsRetryIdentity, filesToAttachmentUploads, type ChatAttachmentDescriptor, type ChatAttachmentUpload } from '@/lib/chat-attachments'

interface ChatOptions {
  projectId?: string
  /** Explicit API binding. Every conversation supplies its immutable project/session client. */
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
  reviewFeedback?: Array<{
    source?: 'workspace_change' | 'document'
    reviewThreadId: string
    commentIds: string[]
  }>
  reviewFeedbackDisplay?: {
    comments: Array<{
      id: string
      body: string
      path?: string
      review_path?: string
      review_line?: number
    }>
  }
  loreReferenceLabels?: Record<string, string>
  onSubmissionStart?: () => void
  /** The server has durably accepted the command, before the model finishes its turn. */
  onSubmissionAccepted?: () => void
  onSubmissionError?: () => void
}

interface QueuedComposerDraft {
  message: string
  composerReferences: string[]
  composerLoreReferences: string[]
  composerStyleScenes: string[]
  composerTextSelections: TextSelection[]
  restoreSubmission?: () => void
}

export function useAgentChat(options: ChatOptions) {
  const { t } = useTranslation()
  const { projectId = '', client, onAgentFileChange, onWorkspaceChange } = options
  const terminalDiagnosticReceived = useRef(false)
  const transport = useMemo(() => new AgentChatTransport(client.transportOptions), [client])
  const [runtimeRecoverySignal, setRuntimeRecoverySignal] = useState(0)
  const projectStreamCycleRef = useRef<(operationID: string, cycle?: number) => void>(() => undefined)
  const refreshSessionsRef = useRef<() => Promise<SessionSummary[]>>(async () => [])
  const [displayRehydrateRequest, setDisplayRehydrateRequest] = useState<WritingDisplayRehydrateRequest | null>(null)
  const {
    messages: uiMessages,
    setMessages: setUIMessages,
    sendMessage,
    resumeStream,
    stop: stopAIStream,
    status,
    error,
    completion,
    retryInfo,
  } = useAgentStream({
    transport,
    throttle: STREAMING_RENDER_INTERVAL_MS,
    onTurnEvent: (turnEvent) => {
      const data = turnEvent.data || {}
      switch (turnEvent.event) {
        case 'error': {
          const content = localizeAgentRuntimeError(data, t('chat.activity.unknownError'), t)
          terminalDiagnosticReceived.current = data.terminal === true
          toast.error(content)
          return
        }
        case 'goal_evaluation_failed':
          toast.error(t('chat.activity.goalEvaluationFailed'))
          return
        case 'cycle_started': {
          const commandID = typeof data.command_id === 'string' ? data.command_id.trim() : ''
          const attachments = data.attachments as ChatAttachmentDescriptor[] | undefined
          if (commandID && Array.isArray(attachments) && attachments.length > 0) {
            setUIMessages(current => current.map(item => item.kind === 'user' && item.id === commandID
              ? { ...item, metadata: { ...item.metadata, attachments } }
              : item))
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
            setDisplayRehydrateRequest((current) => ({
              signal: (current?.signal || 0) + 1,
              taskID,
              cursor,
              settled: data.settled === true,
              status: writingTaskStatus(data.status),
              terminalReason: typeof data.terminal_reason === 'string' ? data.terminal_reason.trim() : undefined,
              terminalReasonTruncated: data.terminal_reason_truncated === true,
            }))
          }
          return
        }
        case 'recovery_required':
          setRuntimeRecoverySignal((current) => current + 1)
          return
        case 'workspace_change': {
          const event = data as WorkspaceChangeEvent
          if (!projectId || !isProjectChangeForProject(event, projectId)) return
          window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: event }))
          void onWorkspaceChange?.(event)
          return
        }
        default:
          return
      }
    },
    onError: (error) => {
      // The task may settle before attachment or stall across sleep/network switches;
      // runtime recovery reloads the authoritative projection and history silently.
      if (error instanceof APIError && error.code === 'agent_runtime.rehydrate_required') return
      if (isSSEStreamStaleError(error)) return
      if (terminalDiagnosticReceived.current) { terminalDiagnosticReceived.current = false; return }
      toast.error(withErrorLogID(error.message || t('chat.activity.unknownError'), error))
    },
    onFinish: () => {
      terminalDiagnosticReceived.current = false
      void onAgentFileChange?.()
      void refreshSessionsRef.current()
    },
  })
  const messages = useMemo(
    () => uiMessages.filter((item) => item.kind !== 'error'),
    [uiMessages],
  )
  const transportStreaming = status === 'submitted' || status === 'streaming'
  const {
    activeSessionId,
    hasEarlierMessages,
    isLoadingEarlierHistory,
    loadEarlierHistory,
    loadHistory,
    loadHistoryAuthoritative,
    loadSessions,
    sessions,
    setActiveSessionId,
  } = useWritingAgentHistory({ setMessages: setUIMessages, client, transportStreaming })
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

  useEffect(() => {
    let cancelled = false
    const request = projectId?.trim() ? fetchProjectSettings(projectId) : fetchSettings()
    request
      .then((data) => {
        if (!cancelled) setDefaultPlanMode(data.effective?.plan_mode_default === true)
      })
      .catch((e) => console.warn('Failed to load the default Plan Mode setting', e))
    return () => {
      cancelled = true
    }
  }, [projectId])

  const setSessionPlanMode = useCallback((sessionId: string, value: boolean) => {
    const id = sessionId || 'default'
    setPlanModes((current) => {
      const next = { ...current, [id]: value }
      writeChatPlanModes(next)
      return next
    })
  }, [])

  const setActivePlanMode = useCallback(
    (value: boolean) => {
      setSessionPlanMode(activeSessionId || 'default', value)
    },
    [activeSessionId, setSessionPlanMode],
  )

  const togglePlanMode = useCallback(() => {
    setActivePlanMode(!activePlanMode)
  }, [activePlanMode, setActivePlanMode])

  const notifyDisplayRehydrated = useCallback(() => {
    appendDataMessage(setUIMessages, 'data-agent-system', {
      content: t('chat.activity.displayRehydrated'),
    })
  }, [setUIMessages, t])

  const restoreDisplayTerminal = useCallback(
    (request: WritingDisplayRehydrateRequest) => {
      switch (request.status) {
        case 'error':
          toast.error(localizeAgentRuntimeReason(request.terminalReason, t('chat.activity.unknownError'), t))
          return
        case 'aborted':
          toast.info(t('chat.activity.abortMessage'))
          return
        case 'running':
        case 'done':
        case undefined:
          return
      }
    },
    [t],
  )

  const { abortRecovery, markSubmissionAccepted, resumeTask: continueTask, projectStreamCycle, recoveryPending, recoveryFailed, resumeActiveChat, synchronizeActiveChat, runtimeProjection, setRuntimeProjection } = useWritingAgentRuntimeRecovery({
    activeSessionId,
    displayRehydrateRequest,
    loadHistoryAuthoritative,
    onDisplayRehydrated: notifyDisplayRehydrated,
    onDisplayTerminalRestored: restoreDisplayTerminal,
    onSettled: () => setAbortPending(false),
    runtimeRecoverySignal,
    resumeStream,
    transport,
    transportError: error,
    transportStatus: status,
    transportCompletion: completion,
    transportStreaming,
    client,
  })
  projectStreamCycleRef.current = projectStreamCycle
  const isStreaming = transportStreaming || recoveryPending
  // Recovery inspection temporarily sets recoveryPending even for an idle
  // conversation. Project-level running state must represent real execution,
  // not that startup probe.
  const isExecutionActive = transportStreaming || runtimeProjection?.active === true
  const activityContent = recoveryPending ? t('chat.activity.recovering') : retryInfo && transportStreaming
    ? t(retryInfo.output_state === 'complete' ? 'chat.activity.modelRepair' : 'chat.activity.modelRetry', {
      attempt: Number(retryInfo.attempt) + 1, total: Number(retryInfo.max_attempts), seconds: Math.ceil(Number(retryInfo.delay_ms) / 1000),
    }) : status === 'submitted' ? t('chat.activity.thinking') : ''

  useEffect(() => {
    const pending = runtimeProjection?.pending_asks ?? (runtimeProjection?.pending_ask ? [runtimeProjection.pending_ask] : [])
    for (const question of pending) appendDataMessage(setUIMessages, 'data-agent-ask', { ...question })
  }, [runtimeProjection?.pending_ask, runtimeProjection?.pending_asks, setUIMessages])

  useEffect(() => {
    const operationID = runtimeProjection?.active_operation_id?.trim() || ''
    if (projectedOperationIDRef.current && projectedOperationIDRef.current !== operationID) {
      setAbortPending(false)
    }
    projectedOperationIDRef.current = operationID
  }, [runtimeProjection?.active_operation_id])

  useEffect(() => {
    const queuedIDs = new Set((runtimeProjection?.queue || []).map((item) => item.command_id))
    for (const commandID of queuedComposerDraftsRef.current.keys()) {
      if (!queuedIDs.has(commandID)) queuedComposerDraftsRef.current.delete(commandID)
    }
  }, [runtimeProjection?.queue])

  const addReference = useCallback((path: string) => {
    setReferences((prev) => Array.from(new Set([...prev, path])))
  }, [])
  const addLoreReference = useCallback((id: string) => {
    setLoreReferences((prev) => Array.from(new Set([...prev, id])))
  }, [])
  const removeReference = useCallback((path: string) => {
    setReferences((prev) => prev.filter((item) => item !== path))
  }, [])
  const removeLoreReference = useCallback((id: string) => {
    setLoreReferences((prev) => prev.filter((item) => item !== id))
  }, [])
  const addStyleScene = useCallback((scene: string) => {
    setStyleScenes((prev) => Array.from(new Set([...prev, scene])))
  }, [])
  const removeStyleScene = useCallback((scene: string) => {
    setStyleScenes((prev) => prev.filter((item) => item !== scene))
  }, [])
  const clearReferences = useCallback(() => setReferences([]), [])
  const clearStyleScenes = useCallback(() => setStyleScenes([]), [])
  const addTextSelection = useCallback((sel: TextSelection) => {
    setTextSelections((prev) => [...prev, sel])
  }, [])
  const removeTextSelection = useCallback((index: number) => {
    setTextSelections((prev) => prev.filter((_, i) => i !== index))
  }, [])

  const prepareAgentRequest = useCallback(
    (input: string, forcedPlanMode?: boolean) => {
      if (input.startsWith('/')) {
        const cmd = input.slice(1).split(' ')[0]
        if (['clear', 'compact', 'status', 'help'].includes(cmd)) {
          throw new Error(t('chat.contextAnalysis.commandUnavailable'))
        }
      }

      let planMode = forcedPlanMode ?? activePlanMode
      let userMessage = input
      if (input.startsWith('/plan')) {
        planMode = true
        userMessage = input.replace(/^\/plan\s*/, '').trim()
        if (!userMessage) throw new Error(t('chat.planUsage'))
      }

      const inlineReferences = parseInlineReferences(userMessage)
      const inlineStyleScenes = parseInlineStyleScenes(userMessage)
      return {
        message: userMessage,
        references: Array.from(new Set([...references, ...inlineReferences])),
        loreReferences: Array.from(new Set(loreReferences)),
        styleScenes: Array.from(new Set([...styleScenes, ...inlineStyleScenes])),
        textSelections,
        composerReferences: references,
        composerLoreReferences: loreReferences,
        composerStyleScenes: styleScenes,
        composerTextSelections: textSelections,
        planMode,
      }
    },
    [activePlanMode, loreReferences, references, styleScenes, t, textSelections],
  )

  const reconcileStaleCommandConflict = useCallback(async (error: unknown, targetSessionID: string) => {
    const code = agentCommandErrorCode(error)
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
      const nextOperationID = projection.active_operation_id?.trim() || ''
      const currentOperationID = runtimeProjection?.active_operation_id?.trim() || ''
      if (transportStreaming && projection.active && nextOperationID && nextOperationID !== currentOperationID) {
        stopAIStream()
        await resumeActiveChat(targetSessionID)
        return true
      }
    } catch (refreshError) {
      console.warn('[useAgentChat] Failed to reconcile stale runtime command conflict', { targetSessionID, refreshError })
    }
    return false
  }, [client, loadHistoryAuthoritative, resumeActiveChat, runtimeProjection?.active_operation_id, setRuntimeProjection, stopAIStream, transportStreaming])

  const send = useCallback(
    async (input: string, sendOptions: ChatSendOptions = {}) => {
      if (sessionTransitionPendingRef.current) return false
      let targetSessionID = (client.fixedSessionId || activeSessionId).trim()
      if (!targetSessionID) {
        const availableSessions = await loadSessions()
        targetSessionID = (
          client.fixedSessionId || availableSessions.find((session) => session.active)?.id || availableSessions[0]?.id || ''
        ).trim()
        if (!targetSessionID) {
          toast.error(t('chat.sessionUnavailable'))
          return false
        }
      }
      const resumeInterruptionID = isStreaming ? '' : runtimeProjection?.pending_interruption_id?.trim() || ''
      const resumeFromEmptyComposer = Boolean(resumeInterruptionID && !input.trim() && !sendOptions.attachments?.length)
      const canonicalInput = resumeFromEmptyComposer ? 'Continue.' : input
      const resumeDisplayMessage = resumeFromEmptyComposer ? t('chat.input.resume') : ''
      const command = isStreaming || sendOptions.attachments?.length ? '' : agentBypassCommand(canonicalInput)
      if (command) {
        const result = await client.executeCommand(command)
        if (command === 'compact') await loadHistory()
        appendDataMessage(setUIMessages, 'data-agent-system', {
          content: result,
        })
        return true
      }

      let prepared: ReturnType<typeof prepareAgentRequest>
      try {
        prepared = prepareAgentRequest(canonicalInput, sendOptions.planMode)
      } catch (e) {
        toast.error((e as Error).message)
        return false
      }
      if (prepared.planMode !== activePlanMode || sendOptions.planMode !== undefined) {
        setActivePlanMode(prepared.planMode)
      }

      let attachmentUploads: ChatAttachmentUpload[] = []
      if (sendOptions.attachments?.length) {
        try {
          attachmentUploads = await filesToAttachmentUploads(sendOptions.attachments)
        } catch (error) {
          toast.error(t('chat.attachment.readFailed', { error: String(error) }))
          return false
        }
      }

      const body = buildAgentChatRequestBody({
        message: prepared.message,
        resume_interruption_id: resumeInterruptionID || undefined,
        references: prepared.references,
        lore_references: prepared.loreReferences,
        style_scenes: prepared.styleScenes,
        selections: prepared.textSelections.map((s) => ({
          file_name: s.fileName,
          start_line: s.startLine,
          end_line: s.endLine,
          content: s.content,
        })),
        ide_context: normalizeIDEContext(sendOptions.ideContext),
        page_context: sendOptions.pageContext,
        plan_mode: prepared.planMode,
        writing_skill: sendOptions.writingSkill,
        image_preset_id: sendOptions.imagePresetId,
        teller_id: sendOptions.tellerId,
        comment_ids: sendOptions.reviewFeedback?.flatMap((feedback) => feedback.commentIds),
        attachments: attachmentUploads,
      } as Parameters<typeof buildAgentChatRequestBody>[0] & {
        message: string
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
          queuedComposerDraftsRef.current.set(commandID, {
            message: sendOptions.displayMessage || prepared.message,
            composerReferences: prepared.composerReferences,
            composerLoreReferences: prepared.composerLoreReferences,
            composerStyleScenes: prepared.composerStyleScenes,
            composerTextSelections: prepared.composerTextSelections,
            restoreSubmission: sendOptions.onSubmissionError,
          })
          setRuntimeProjection((current) => {
            if (!current || current.active_operation_id !== operationID) return current
            return {
              ...current,
              cursor: receipt.cursor,
              active_operation_id: receipt.operation_id,
              ...(current.phase !== 'suspended' ? { recovery_paused: false, runtime_recoverable: false, recovery_actions: [] } : {}),
              queue: mergeProjectedAgentQueue(current.queue, {
                command_id: commandID,
                operation_id: receipt.operation_id,
                delivery,
                message: sendOptions.displayMessage || prepared.message,
              }),
            }
          })
          setReferences((current) => current.filter((item) => !prepared.composerReferences.includes(item)))
          setLoreReferences((current) => current.filter((item) => !prepared.composerLoreReferences.includes(item)))
          setStyleScenes((current) => current.filter((item) => !prepared.composerStyleScenes.includes(item)))
          setTextSelections((current) => current.filter((item) => !prepared.composerTextSelections.includes(item)))
          sendOptions.onSubmissionStart?.()
          sendOptions.onSubmissionAccepted?.()
          if (runtimeProjection?.phase === 'suspended') {
            try {
              setRuntimeProjection(await client.getActiveChatTask(targetSessionID))
            } catch (error) {
              console.warn('[useAgentChat] Failed to refresh runtime after accepted follow-up', { targetSessionID, error })
            }
          }
          return true
        } catch (error) {
          if (isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(retryKey)
          sendOptions.onSubmissionError?.()
          await reconcileStaleCommandConflict(error, targetSessionID)
          toast.error(agentCommandErrorMessage(error, t))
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
            text: sendOptions.displayMessage || resumeDisplayMessage || canonicalInput,
            metadata: {
              ...(sendOptions.hideUserMessage ? { display_hidden: true } : {}),
              ...(userReferences.length ? { user_references: userReferences } : {}),
              ...(sendOptions.attachments?.length ? { attachments: attachmentDescriptors(sendOptions.attachments) } : {}),
            },
          },
          {
            body,
            metadata: {
              onSubmissionAccepted: () => {
                markSubmissionAccepted()
                sendOptions.onSubmissionAccepted?.()
              },
            } satisfies AgentChatRequestMetadata,
          },
        )
        setReferences((current) => current.filter((item) => !prepared.composerReferences.includes(item)))
        setLoreReferences((current) => current.filter((item) => !prepared.composerLoreReferences.includes(item)))
        setStyleScenes((current) => current.filter((item) => !prepared.composerStyleScenes.includes(item)))
        setTextSelections((current) => current.filter((item) => !prepared.composerTextSelections.includes(item)))
        submissionStarted = true
        sendOptions.onSubmissionStart?.()
        await pendingRequest
        const acceptance = transport.takeInitialSubmissionOutcome(initialCommandID, 'accepted')
        if (acceptance === 'accepted') {
          initialStartCommandIDsRef.current.delete(initialRetryKey)
          return true
        }
        if (acceptance === 'rejected') {
          initialStartCommandIDsRef.current.delete(initialRetryKey)
          setUIMessages((current) => current.filter((item) => item.id !== initialCommandID))
        }
        setReferences((current) => Array.from(new Set([...prepared.composerReferences, ...current])))
        setLoreReferences((current) => Array.from(new Set([...prepared.composerLoreReferences, ...current])))
        setStyleScenes((current) => Array.from(new Set([...prepared.composerStyleScenes, ...current])))
        setTextSelections((current) => [...prepared.composerTextSelections.filter((item) => !current.includes(item)), ...current])
        sendOptions.onSubmissionError?.()
        if (acceptance === 'uncertain') await resumeActiveChat(targetSessionID)
        return false
      } catch (e) {
        const acceptance = transport.takeInitialSubmissionOutcome(initialCommandID)
        if (acceptance !== 'uncertain') {
          initialStartCommandIDsRef.current.delete(initialRetryKey)
          setUIMessages((current) => current.filter((item) => item.id !== initialCommandID))
        }
        if (submissionStarted) {
          setReferences((current) => Array.from(new Set([...prepared.composerReferences, ...current])))
          setLoreReferences((current) => Array.from(new Set([...prepared.composerLoreReferences, ...current])))
          setStyleScenes((current) => Array.from(new Set([...prepared.composerStyleScenes, ...current])))
          setTextSelections((current) => [...prepared.composerTextSelections.filter((item) => !current.includes(item)), ...current])
          sendOptions.onSubmissionError?.()
        }
        if (acceptance === 'uncertain') await resumeActiveChat(targetSessionID)
        toast.error(t('chat.activity.requestFailed', { error: String(e) }))
        return false
      }
    },
    [
      abortPending,
      activeSessionId,
      activePlanMode,
      client,
      isStreaming,
      loadHistory,
      loadSessions,
      markSubmissionAccepted,
      prepareAgentRequest,
      reconcileStaleCommandConflict,
      resumeActiveChat,
      runtimeProjection,
      sendMessage,
      setUIMessages,
      setActivePlanMode,
      setUIMessages,
      t,
      transport,
    ],
  )

  const submitQueuedControl = useCallback(
    async (item: AgentRuntimeQueuedCommand, action: AgentQueuedCommandAction, reason?: string) => {
      if (abortPending || commandSubmittingRef.current || sessionTransitionPendingRef.current) return false
      const operationID = item.operation_id.trim()
      const targetSessionID = (client.fixedSessionId || activeSessionId).trim()
      const bindingIsCurrent = () => {
        const current = commandBindingRef.current
        return current.client === client && current.projectId === projectId && current.sessionID === targetSessionID && !sessionTransitionPendingRef.current
      }
      if (action === 'steer_queued' && ((!runtimeProjection?.active && runtimeProjection?.phase !== 'suspended') || operationID !== runtimeProjection?.active_operation_id)) {
        toast.error(t('chat.runtime.operationUnavailable'))
        return false
      }
      if (!operationID || !runtimeProjection?.queue?.some((candidate) => candidate.command_id === item.command_id && candidate.operation_id === operationID)) {
        toast.error(t('chat.runtime.invalidCommand'))
        return false
      }

      const retryKey = agentCommandRetryKey(operationID, action, {
        target_command_id: item.command_id,
        ...(reason ? { reason } : {}),
      })
      const commandID = rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID)
      commandSubmittingRef.current = true
      setCommandSubmitting(true)
      setQueueActionPendingCommandID(item.command_id)
      try {
        const receipt = await client.submitQueuedChatCommand(action, commandID, operationID, item.command_id, targetSessionID, reason)
        retryCommandIDsRef.current.delete(retryKey)
        if (!bindingIsCurrent()) return false
        setRuntimeProjection((current) => {
          if (!current || (action === 'steer_queued' && current.active_operation_id !== operationID)) return current
          const queue = action === 'cancel_queued'
            ? (current.queue || []).filter((candidate) => candidate.command_id !== item.command_id)
            : (current.queue || []).map((candidate) => candidate.command_id === item.command_id
              ? { ...candidate, steer_requested: true }
              : candidate)
          return {
            ...current,
            cursor: Math.max(current.cursor || 0, receipt.cursor),
            ...(action === 'steer_queued' && current.phase !== 'suspended' ? {
              recovery_paused: false,
              runtime_recoverable: false,
              recovery_actions: [],
            } : {}),
            queue,
          }
        })
        if (action === 'steer_queued' && runtimeProjection?.phase === 'suspended') {
          const projection = await client.getActiveChatTask(targetSessionID)
          if (bindingIsCurrent()) setRuntimeProjection(projection)
        }
        return true
      } catch (error) {
        if (isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(retryKey)
        if (!bindingIsCurrent()) return false
        toast.error(agentCommandErrorMessage(error, t))
        return false
      } finally {
        commandSubmittingRef.current = false
        setCommandSubmitting(false)
        setQueueActionPendingCommandID('')
      }
    },
    [abortPending, activeSessionId, client, projectId, runtimeProjection, setRuntimeProjection, t],
  )

  const steerQueuedCommand = useCallback(
    (item: AgentRuntimeQueuedCommand) => submitQueuedControl(item, 'steer_queued'),
    [submitQueuedControl],
  )

  const deleteQueuedCommand = useCallback(async (item: AgentRuntimeQueuedCommand) => {
    const accepted = await submitQueuedControl(item, 'cancel_queued', 'user_deleted')
    if (accepted) queuedComposerDraftsRef.current.delete(item.command_id)
    return accepted
  }, [submitQueuedControl])

  const editQueuedCommand = useCallback(async (item: AgentRuntimeQueuedCommand) => {
    const draft = queuedComposerDraftsRef.current.get(item.command_id)
    const accepted = await submitQueuedControl(item, 'cancel_queued', 'returned_to_editor')
    if (!accepted) return null
    queuedComposerDraftsRef.current.delete(item.command_id)
    if (draft) {
      setReferences((current) => Array.from(new Set([...draft.composerReferences, ...current])))
      setLoreReferences((current) => Array.from(new Set([...draft.composerLoreReferences, ...current])))
      setStyleScenes((current) => Array.from(new Set([...draft.composerStyleScenes, ...current])))
      setTextSelections((current) => [...draft.composerTextSelections.filter((selection) => !current.includes(selection)), ...current])
      draft.restoreSubmission?.()
    }
    return draft?.message || item.message
  }, [submitQueuedControl])

  const analyzeContext = useCallback(
    async (input: string, sendOptions: ChatSendOptions = {}): Promise<ContextAnalysis> => {
      if (isStreaming) throw new Error(t('chat.contextAnalysis.streamingUnavailable'))
      const prepared = prepareAgentRequest(input)
      return client.analyzeChatContext(
        prepared.message,
        prepared.references,
        prepared.loreReferences,
        prepared.styleScenes,
        prepared.textSelections,
        prepared.planMode,
        sendOptions.writingSkill,
        sendOptions.ideContext,
        sendOptions.imagePresetId,
        sendOptions.tellerId,
        sendOptions.pageContext,
      )
    },
    [client, isStreaming, prepareAgentRequest, t],
  )

  const approveProposedPlan = useCallback(
    (ref: AgentPartRef) => {
      const planView = findAgentMessageView(messages, ref)
      const plan = planView ? agentViewContent(planView) : ''
      if (!plan.trim()) return
      const userContext = collectPlanUserContext(messages, ref)
      setUIMessages((prev) => markPlanUIMessageAction(prev, ref, 'approved'))
      void send(formatApprovedPlanExecutionMessage(plan, userContext), {
        planMode: false,
        hideUserMessage: true,
      })
    },
    [messages, send, setUIMessages],
  )

  const exitPlanMode = useCallback(() => {
    setActivePlanMode(false)
  }, [setActivePlanMode])

  const suspend = useCallback(async () => {
    const operationID = runtimeProjection?.active_operation_id?.trim()
    if (!operationID || commandSubmittingRef.current) return
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    const key = agentCommandRetryKey(operationID, 'suspend', {})
    const sessionID = (client.fixedSessionId || activeSessionId).trim()
    try {
      const commandID = rememberAgentCommandID(retryCommandIDsRef.current, key, createAgentCommandID)
      await client.submitChatCommand('suspend', commandID, operationID, sessionID)
      retryCommandIDsRef.current.delete(key)
      setRuntimeProjection(await client.getActiveChatTask(sessionID))
    } catch (error) {
      if (isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(key)
      if (!(await reconcileStaleCommandConflict(error, sessionID))) {
        toast.error(agentCommandErrorMessage(error, t))
      }
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }, [activeSessionId, client, reconcileStaleCommandConflict, runtimeProjection, setRuntimeProjection, t])

  const resumeTask = useCallback(async () => {
    try { await continueTask() } catch (error) { toast.error(agentCommandErrorMessage(error, t)) }
  }, [continueTask, t])

  const stop = useCallback(async () => {
    if (abortPending || commandSubmittingRef.current || sessionTransitionPendingRef.current) return
    let retryKey = ''
    commandSubmittingRef.current = true
    setCommandSubmitting(true)
    try {
      if (await abortRecovery()) {
        setAbortPending(true)
        return
      }
      const operationID = runtimeProjection?.active_operation_id?.trim()
      if (!runtimeProjection?.active || !operationID) {
        toast.error(t('chat.runtime.operationUnavailable'))
        return
      }
      retryKey = agentCommandRetryKey(operationID, 'abort', {
        reason: 'user_requested',
      })
      const commandID = rememberAgentCommandID(retryCommandIDsRef.current, retryKey, createAgentCommandID)
      const targetSessionID = (client.fixedSessionId || activeSessionId).trim()
      try {
        const receipt = await client.submitChatCommand('abort', commandID, operationID, targetSessionID, undefined, 'user_requested')
        retryCommandIDsRef.current.delete(retryKey)
        setAbortPending(true)
        setRuntimeProjection((current) =>
          current && current.active_operation_id === operationID
            ? {
                ...current,
                cursor: receipt.cursor,
                active_operation_id: receipt.operation_id,
              }
            : current,
        )
      } catch (error) {
        if (retryKey && isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(retryKey)
        if (!(await reconcileStaleCommandConflict(error, targetSessionID))) {
          toast.error(agentCommandErrorMessage(error, t))
        }
      }
    } catch (error) {
      if (retryKey && isKnownAgentCommandOutcome(error)) retryCommandIDsRef.current.delete(retryKey)
      toast.error(agentCommandErrorMessage(error, t))
    } finally {
      commandSubmittingRef.current = false
      setCommandSubmitting(false)
    }
  }, [abortPending, abortRecovery, activeSessionId, client, reconcileStaleCommandConflict, runtimeProjection, t])

  const runSessionTransition = useCallback(async (mutation: () => Promise<SessionSummary>) => {
    if (sessionTransitionPendingRef.current) return
    sessionTransitionPendingRef.current = true
    setSessionTransitionPending(true)
    stopAIStream()
    try {
      const session = await mutation()
      setActiveSessionId(session.id)
      // The server binding has changed. Clear the previous Session display
      // before loading so a failed history request cannot leave A visible while
      // subsequent controls and recovery are bound to B.
      setUIMessages([])
      await Promise.all([loadSessions(), loadHistoryAuthoritative(session.id)])
      await resumeActiveChat(session.id)
    } finally {
      sessionTransitionPendingRef.current = false
      setSessionTransitionPending(false)
    }
  }, [loadHistoryAuthoritative, loadSessions, resumeActiveChat, setActiveSessionId, setUIMessages, stopAIStream])

  const createChatSession = useCallback(
    async (title?: string, customAgentId?: string) => {
      await runSessionTransition(() => client.createSession(title, customAgentId))
    },
    [client, runSessionTransition],
  )

  const switchChatSession = useCallback(
    async (id: string) => {
      if (!id || id === activeSessionId) return
      await runSessionTransition(() => client.switchSession(id))
    },
    [activeSessionId, client, runSessionTransition],
  )

  const renameChatSession = useCallback(
    async (id: string, title: string) => {
      await client.renameSession(id, title)
      await loadSessions()
    },
    [client, loadSessions],
  )

  const deleteChatSession = useCallback(
    async (id: string) => {
      await runSessionTransition(() => client.deleteSession(id))
    },
    [client, runSessionTransition],
  )

  return {
    messages,
    suspend,
    resumeTask,
    sessions,
    activeSessionId,
    sessionTransitionPending,
    isStreaming,
    isExecutionActive,
    runtimeProjection,
    abortPending,
    commandSubmitting,
    queueActionPendingCommandID,
    activityContent,
    recoveryFailed,
    references,
    loreReferences,
    styleScenes,
    textSelections,
    planMode: activePlanMode,
    setPlanMode: setActivePlanMode,
    togglePlanMode,
    send,
    analyzeContext,
    approveProposedPlan,
    exitPlanMode,
    stop,
    steerQueuedCommand,
    deleteQueuedCommand,
    editQueuedCommand,
    loadSessions,
    loadHistory,
    loadEarlierHistory,
    hasEarlierMessages,
    isLoadingEarlierHistory,
    resumeActiveChat,
    synchronizeActiveChat,
    createChatSession,
    switchChatSession,
    renameChatSession,
    deleteChatSession,
    addReference,
    removeReference,
    addLoreReference,
    removeLoreReference,
    addStyleScene,
    removeStyleScene,
    addTextSelection,
    removeTextSelection,
    clearReferences,
    clearStyleScenes,
  }
}

function writingTaskStatus(value: unknown): WritingTaskStatus | undefined {
  switch (value) {
    case 'running':
    case 'suspended':
    case 'done':
    case 'aborted':
    case 'error':
      return value
    default:
      return undefined
  }
}

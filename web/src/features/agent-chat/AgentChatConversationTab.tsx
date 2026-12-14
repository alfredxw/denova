import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import {
  AgentPanel, type AgentPanelChrome, type AgentPanelProps, type AgentPanelView,
  type WritingComposerSettingsController,
} from '@/components/Chat/AgentPanel'
import type { AgentSubAgentAskResolver, AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import type { ReviewFeedbackBatch, ReviewFeedbackComment, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { workspaceChangeImpact, workspaceChangePaths, type WorkspaceChangeMetadata } from '@/features/changes/types'
import { useAgentChat } from '@/hooks/useAgentChat'
import { createProjectAgentChatClient } from '@/hooks/agent-chat-client'
import { resolveAgentAskAndRefresh } from '@/lib/agent-ask'
import { agentViewAskID, type AgentMessageView } from '@/lib/agent-message-view'
import { branchAgentChatSession, notifyAgentChatProjectUpdated, type AgentChatSession } from './api'

export interface AgentChatPendingAction {
  id: string
  message: string
  displayMessage: string
}

export interface AgentChatConversationTabProps {
  page?: AgentPanelProps['page']
  projectId: string
  projectType: 'book' | 'general' | 'agents'
  workspace: string
  sessionId: string
  syncRevision?: string
  draft?: boolean
  active: boolean
  composerSettings: WritingComposerSettingsController
  tellers: Teller[]
  imagePresets: ImagePreset[]
  reviewFeedback?: ReviewFeedbackBatch | null
  onReviewFeedbackOpen?: (selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => void
  onReviewFeedbackRemove?: (selection: ReviewFeedbackSelection, commentID: string) => void
  onReviewFeedbackSubmitted?: (feedback: ReviewFeedbackBatch) => void
  onReviewFeedbackSubmissionFailed?: (feedback: ReviewFeedbackBatch) => void
  onOpenChangeReview?: (reviewThreadID: string, groupID: string) => void
  onWorkspaceChanged?: (workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
  onRunningChange?: (projectID: string, sessionId: string, running: boolean | null) => void
  onCreateSession: AgentPanelProps['onCreateSession']
  onBranchSession?: (session: AgentChatSession) => void
  onDraftCommitted?: (message: string) => void
  pendingAction?: AgentChatPendingAction | null
  onPendingActionConsumed?: (id: string) => void
  messageTransform?: (message: string) => string
  quickPromptScope?: AgentPanelProps['quickPromptScope']
  onConversationStateChange?: (state: AgentChatConversationState) => void
  activeSubAgentSession?: AgentSubAgentSessionTarget | null
  onSubAgentSessionOpen?: (target: AgentSubAgentSessionTarget) => void | Promise<void>
  host?: AgentChatConversationHost
}

export interface AgentChatConversationState {
  sessionId: string
  messages: AgentPanelProps['messages']
  isStreaming: boolean
  onResolveAsk?: AgentSubAgentAskResolver
}

/** Optional controls supplied when a durable conversation is hosted in the Writing dock. */
export interface AgentChatConversationHost {
  chrome: AgentPanelChrome
  view: AgentPanelView
  onViewChange: (view: AgentPanelView) => void
  sessions: AgentPanelProps['sessions']
  sessionTransitionPending: boolean
  sessionActionsDisabled: boolean
  sessionRailVisible: boolean
  onSessionRailVisibleChange: (visible: boolean) => void
  onSwitchSession: AgentPanelProps['onSwitchSession']
  onRenameSession: AgentPanelProps['onRenameSession']
  onDeleteSession: AgentPanelProps['onDeleteSession']
  quickPromptScope?: AgentPanelProps['quickPromptScope']
  composerDraftScope?: AgentPanelProps['composerDraftScope']
  currentChapter?: AgentPanelProps['currentChapter']
  selectedFile: AgentPanelProps['selectedFile']
  ideContext?: AgentPanelProps['ideContext']
  fileSuggestions: AgentPanelProps['fileSuggestions']
  loreReferenceLabels: AgentPanelProps['loreReferenceLabels']
  loreSuggestions: AgentPanelProps['loreSuggestions']
  onInsertIllustration?: AgentPanelProps['onInsertIllustration']
  activeSubAgentSession?: AgentSubAgentSessionTarget | null
  onSubAgentSessionOpen?: (target: AgentSubAgentSessionTarget) => void | Promise<void>
  composerContext: {
    references: AgentPanelProps['references']
    loreReferences: AgentPanelProps['loreReferences']
    styleScenes: AgentPanelProps['styleScenes']
    textSelections: AgentPanelProps['textSelections']
    onReferenceConsumed: AgentPanelProps['onReferenceRemove']
    onLoreReferenceConsumed: AgentPanelProps['onLoreReferenceRemove']
    onStyleSceneConsumed: AgentPanelProps['onStyleSceneRemove']
    onTextSelectionConsumed: AgentPanelProps['onTextSelectionRemove']
  }
}

/** One independently running AgentChat conversation bound to an immutable project/session pair. */
function AgentChatConversationTabComponent(props: AgentChatConversationTabProps) {
  const {
    projectId, projectType, workspace, sessionId, syncRevision = '', draft = false, active,
    onWorkspaceChanged, onRunningChange, onBranchSession, onDraftCommitted, pendingAction,
    onPendingActionConsumed, messageTransform, onConversationStateChange, host,
  } = props
  const client = useMemo(() => createProjectAgentChatClient(projectId, sessionId), [projectId, sessionId])
  const { t } = useTranslation()
  const branchPendingRef = useRef(false)
  const chat = useAgentChat({
    projectId,
    client,
    onAgentFileChange: () => onWorkspaceChanged?.(workspace, [], { impact: 'structure', origin: 'external' }),
    onWorkspaceChange: (event) => onWorkspaceChanged?.(workspace, workspaceChangePaths(event), { impact: workspaceChangeImpact(event), origin: 'external' }),
  })
  const initializedRef = useRef(false)
  const draftCommittedRef = useRef(false)
  const observedSyncRevisionRef = useRef(syncRevision)
  const [initialContentReady, setInitialContentReady] = useState(draft)
  const mountedRef = useRef(false)
  const submittedActionRef = useRef('')
  const consumedStringsRef = useRef(new Set<string>())
  const consumedSelectionsRef = useRef(new Set<AgentPanelProps['textSelections'][number]>())

  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false } }, [])

  useEffect(() => {
    if (draft) { setInitialContentReady(true); return }
    if (initializedRef.current) return
    initializedRef.current = true
    void Promise.all([chat.loadSessions(), chat.loadHistory(sessionId)])
      .then(() => {
        if (mountedRef.current) setInitialContentReady(true)
        return chat.resumeActiveChat(sessionId)
      })
      .catch((error) => console.error('[AgentChatConversationTab] initial sync failed', { projectId, sessionId, error }))
      .finally(() => { if (mountedRef.current) setInitialContentReady(true) })
  }, [chat.loadHistory, chat.loadSessions, chat.resumeActiveChat, draft, projectId, sessionId])

  useEffect(() => {
    if (observedSyncRevisionRef.current === syncRevision) return
    observedSyncRevisionRef.current = syncRevision
    if (!draft && initializedRef.current && !chat.isExecutionActive) void chat.synchronizeActiveChat()
  }, [chat.isExecutionActive, chat.synchronizeActiveChat, draft, syncRevision])

  const send = useCallback((message: string, options?: Parameters<typeof chat.send>[1]) => {
    const transformed = messageTransform?.(message) ?? message
    return chat.send(transformed, {
      ...options,
      displayMessage: options?.displayMessage ?? (transformed === message ? undefined : message),
      onSubmissionAccepted: () => {
        options?.onSubmissionAccepted?.()
        if (!draft || draftCommittedRef.current) return
        draftCommittedRef.current = true
        initializedRef.current = true
        onDraftCommitted?.(message)
      },
    })
  }, [chat.send, draft, messageTransform, onDraftCommitted])

  useEffect(() => {
    if (!pendingAction || !initialContentReady || chat.isStreaming || chat.isExecutionActive || submittedActionRef.current === pendingAction.id) return
    submittedActionRef.current = pendingAction.id
    void Promise.resolve(send(pendingAction.message, { displayMessage: pendingAction.displayMessage }))
      .then((accepted) => { if (accepted) onPendingActionConsumed?.(pendingAction.id); else submittedActionRef.current = '' })
      .catch((error) => {
        submittedActionRef.current = ''
        console.error('[AgentChatConversationTab] pending action failed', { projectId, sessionId, actionId: pendingAction.id, error })
      })
  }, [chat.isExecutionActive, chat.isStreaming, initialContentReady, onPendingActionConsumed, pendingAction, projectId, send, sessionId])

  useEffect(() => { onRunningChange?.(projectId, sessionId, chat.isExecutionActive) }, [chat.isExecutionActive, onRunningChange, projectId, sessionId])
  useEffect(() => () => { onRunningChange?.(projectId, sessionId, null) }, [onRunningChange, projectId, sessionId])

  const resolveAsk = useCallback<AgentSubAgentAskResolver>(async (view, action) => {
    const askID = agentViewAskID(view)
    if (!askID) throw new Error('Cannot resolve an Ask without its interaction ID')
    return resolveAgentAskAndRefresh(
      action,
      { answer: (answers) => client.answerSessionAsk(sessionId, askID, answers), cancel: (reason) => client.cancelSessionAsk(sessionId, askID, reason) },
      () => chat.loadHistory(sessionId),
    )
  }, [chat.loadHistory, client, sessionId])

  const handleCreateBranch = useCallback(async (view: AgentMessageView) => {
    const messageId = view.metadata.canonical_message_id?.trim()
    if (!onBranchSession || draft || branchPendingRef.current || !messageId) return
    branchPendingRef.current = true
    try {
      const branched = await branchAgentChatSession(projectId, sessionId, messageId)
      onBranchSession(branched)
      notifyAgentChatProjectUpdated(projectId)
    } catch (error) {
      console.error(`[AgentChatConversationTab] branching failed project_id=${projectId} session_id=${sessionId} message_id=${messageId}`, error)
      toast.error(t('chat.sessionRail.branchFailed'), { description: error instanceof Error ? error.message : String(error) })
    } finally { branchPendingRef.current = false }
  }, [draft, onBranchSession, projectId, sessionId, t])

  useEffect(() => {
    onConversationStateChange?.({ sessionId, messages: chat.messages, isStreaming: chat.isStreaming, onResolveAsk: resolveAsk })
  }, [chat.isStreaming, chat.messages, onConversationStateChange, resolveAsk, sessionId])

  const ctx = host?.composerContext
  useEffect(() => {
    if (!active || !ctx) return
    const channels = [
      { prefix: 'file:', items: ctx.references, add: chat.addReference, consume: ctx.onReferenceConsumed },
      { prefix: 'lore:', items: ctx.loreReferences, add: chat.addLoreReference, consume: ctx.onLoreReferenceConsumed },
      { prefix: 'style:', items: ctx.styleScenes, add: chat.addStyleScene, consume: ctx.onStyleSceneConsumed },
    ]
    const available = new Set(channels.flatMap((c) => c.items.map((v) => `${c.prefix}${v}`)))
    for (const key of consumedStringsRef.current) if (!available.has(key)) consumedStringsRef.current.delete(key)
    for (const sel of consumedSelectionsRef.current) if (!ctx.textSelections.includes(sel)) consumedSelectionsRef.current.delete(sel)
    for (const ch of channels) {
      for (const value of ch.items) {
        const key = `${ch.prefix}${value}`
        if (consumedStringsRef.current.has(key)) continue
        consumedStringsRef.current.add(key)
        ch.add(value)
        ch.consume(value)
      }
    }
    for (let i = ctx.textSelections.length - 1; i >= 0; i -= 1) {
      const sel = ctx.textSelections[i]
      if (consumedSelectionsRef.current.has(sel)) continue
      consumedSelectionsRef.current.add(sel)
      chat.addTextSelection(sel)
      ctx.onTextSelectionConsumed(i)
    }
  }, [active, chat.addLoreReference, chat.addReference, chat.addStyleScene, chat.addTextSelection, ctx])

  return (
    <AgentPanel
      page={props.page} projectId={projectId} active={active} agentKind={projectType === 'book' ? 'writing' : 'general'}
      workspace={workspace} chrome={host?.chrome ?? 'workbench'} view={host?.view} onViewChange={host?.onViewChange}
      sessionActionsDisabled={host?.sessionActionsDisabled ?? false} sessionRailVisible={host?.sessionRailVisible}
      onSessionRailVisibleChange={host?.onSessionRailVisibleChange} initializing={!initialContentReady}
      quickPromptScope={host?.quickPromptScope ?? props.quickPromptScope} composerDraftScope={host?.composerDraftScope}
      composerSettings={props.composerSettings} currentChapter={host?.currentChapter} selectedFile={host?.selectedFile ?? null}
      tellers={props.tellers} imagePresets={props.imagePresets} reviewFeedback={props.reviewFeedback}
      onReviewFeedbackOpen={props.onReviewFeedbackOpen} onReviewFeedbackRemove={props.onReviewFeedbackRemove}
      onReviewFeedbackSubmitted={props.onReviewFeedbackSubmitted} onReviewFeedbackSubmissionFailed={props.onReviewFeedbackSubmissionFailed}
      messages={chat.messages} sessions={host?.sessions ?? chat.sessions} activeSessionId={chat.activeSessionId || sessionId}
      sessionDraft={draft} sessionTransitionPending={host?.sessionTransitionPending}
      conversationBinding={{ mode: 'agent_chat', project_id: projectId, session_id: sessionId }}
      isStreaming={chat.isStreaming} isExecutionActive={chat.isExecutionActive} runtimeProjection={chat.runtimeProjection}
      abortPending={chat.abortPending} commandSubmitting={chat.commandSubmitting} queueActionPendingCommandID={chat.queueActionPendingCommandID}
      activityContent={chat.activityContent} references={chat.references} loreReferences={chat.loreReferences}
      loreReferenceLabels={host?.loreReferenceLabels ?? {}} loreSuggestions={host?.loreSuggestions ?? []}
      styleScenes={chat.styleScenes} textSelections={chat.textSelections} planMode={chat.planMode}
      hasEarlierMessages={chat.hasEarlierMessages} isLoadingEarlierHistory={chat.isLoadingEarlierHistory}
      fileSuggestions={host?.fileSuggestions ?? []} onCreateSession={props.onCreateSession}
      onCreateBranch={onBranchSession && !draft ? (view) => { void handleCreateBranch(view) } : undefined}
      onSwitchSession={host?.onSwitchSession ?? chat.switchChatSession}
      onRenameSession={host?.onRenameSession ?? chat.renameChatSession}
      onDeleteSession={host?.onDeleteSession ?? chat.deleteChatSession}
      onLoadEarlierHistory={chat.loadEarlierHistory} onRefreshHistory={chat.loadHistory}
      onAnswerAsk={client.answerSessionAsk} onCancelAsk={client.cancelSessionAsk}
      onRemoveContextCompaction={client.removeContextCompaction} onSend={send}
      onAnalyzeContext={(message, options) => chat.analyzeContext(messageTransform?.(message) ?? message, options)}
      ideContext={host?.ideContext} onStop={chat.stop} onSuspend={chat.suspend} onResumeTask={chat.resumeTask}
      recoveryFailed={chat.recoveryFailed} onRetryRecovery={() => { void chat.resumeActiveChat() }}
      onSteerQueuedCommand={chat.steerQueuedCommand} onDeleteQueuedCommand={chat.deleteQueuedCommand}
      onEditQueuedCommand={chat.editQueuedCommand} onReferenceRemove={chat.removeReference}
      onLoreReferenceAdd={chat.addLoreReference} onLoreReferenceRemove={chat.removeLoreReference}
      onStyleSceneAdd={chat.addStyleScene} onStyleSceneRemove={chat.removeStyleScene}
      onTextSelectionRemove={chat.removeTextSelection} onInsertIllustration={host?.onInsertIllustration}
      onPlanModeChange={chat.setPlanMode} onPlanModeToggle={chat.togglePlanMode}
      onApproveProposedPlan={chat.approveProposedPlan} onExitPlanMode={chat.exitPlanMode}
      onOpenChangeReview={props.onOpenChangeReview}
      activeSubAgentSession={props.activeSubAgentSession ?? host?.activeSubAgentSession}
      onSubAgentSessionOpen={props.onSubAgentSessionOpen ?? host?.onSubAgentSessionOpen}
      onWorkspaceChanged={(paths) => onWorkspaceChanged?.(workspace, paths, { impact: 'structure', origin: 'external' })}
    />
  )
}

export const AgentChatConversationTab = memo(AgentChatConversationTabComponent)

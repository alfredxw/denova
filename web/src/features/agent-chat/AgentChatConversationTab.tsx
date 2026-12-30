import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { AgentPanel, type AgentPanelChrome, type AgentPanelProps, type AgentPanelView, type WritingComposerSettingsController } from '@/components/Chat/AgentPanel'
import type { AgentSubAgentAskResolver, AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import type { ReviewFeedbackBatch, ReviewFeedbackComment, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { workspaceChangeImpact, workspaceChangePaths, type WorkspaceChangeMetadata } from '@/features/changes/types'
import { createProjectAgentChatClient } from '@/hooks/agent-chat-client'
import { useAgentChat } from '@/hooks/useAgentChat'
import { resolveAgentAskAndRefresh } from '@/lib/agent-ask'
import { agentViewAskID, type AgentMessageView } from '@/lib/agent-message-view'
import { branchAgentChatSession, notifyAgentChatProjectUpdated, type AgentChatSession } from './api'

export interface AgentChatPendingAction { id: string; message: string; displayMessage: string }
export interface AgentChatConversationState { sessionId: string; messages: AgentPanelProps['messages']; isStreaming: boolean; onResolveAsk?: AgentSubAgentAskResolver }

/** Optional controls supplied when a durable conversation is hosted in the Writing dock. */
export interface AgentChatConversationHost {
  chrome: AgentPanelChrome; view: AgentPanelView; onViewChange: (view: AgentPanelView) => void
  sessions: AgentPanelProps['sessions']; sessionTransitionPending: boolean; sessionActionsDisabled: boolean
  sessionRailVisible: boolean; onSessionRailVisibleChange: (visible: boolean) => void
  onSwitchSession: AgentPanelProps['onSwitchSession']; onRenameSession: AgentPanelProps['onRenameSession']; onDeleteSession: AgentPanelProps['onDeleteSession']
  quickPromptScope?: AgentPanelProps['quickPromptScope']; composerDraftScope?: AgentPanelProps['composerDraftScope']
  currentChapter?: AgentPanelProps['currentChapter']; selectedFile: AgentPanelProps['selectedFile']; ideContext?: AgentPanelProps['ideContext']
  fileSuggestions: AgentPanelProps['fileSuggestions']; loreReferenceLabels: AgentPanelProps['loreReferenceLabels']; loreSuggestions: AgentPanelProps['loreSuggestions']
  onInsertIllustration?: AgentPanelProps['onInsertIllustration']
  activeSubAgentSession?: AgentSubAgentSessionTarget | null; onSubAgentSessionOpen?: (target: AgentSubAgentSessionTarget) => void | Promise<void>
  composerContext: {
    references: AgentPanelProps['references']; loreReferences: AgentPanelProps['loreReferences']
    styleScenes: AgentPanelProps['styleScenes']; textSelections: AgentPanelProps['textSelections']
    onReferenceConsumed: AgentPanelProps['onReferenceRemove']; onLoreReferenceConsumed: AgentPanelProps['onLoreReferenceRemove']
    onStyleSceneConsumed: AgentPanelProps['onStyleSceneRemove']; onTextSelectionConsumed: AgentPanelProps['onTextSelectionRemove']
  }
}

export interface AgentChatConversationTabProps {
  page?: AgentPanelProps['page']; projectId: string; projectType: 'book' | 'general' | 'agents'; workspace: string; sessionId: string
  syncRevision?: string; draft?: boolean; active: boolean; composerSettings: WritingComposerSettingsController
  tellers: Teller[]; imagePresets: ImagePreset[]; reviewFeedback?: ReviewFeedbackBatch | null
  onReviewFeedbackOpen?: (selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => void
  onReviewFeedbackRemove?: (selection: ReviewFeedbackSelection, commentID: string) => void
  onReviewFeedbackSubmitted?: (feedback: ReviewFeedbackBatch) => void
  onReviewFeedbackSubmissionFailed?: (feedback: ReviewFeedbackBatch) => void
  onOpenChangeReview?: (reviewThreadID: string, groupID: string) => void
  onWorkspaceChanged?: (workspace: string, paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
  onRunningChange?: (projectID: string, sessionId: string, running: boolean | null) => void
  onCreateSession: AgentPanelProps['onCreateSession']; onBranchSession?: (session: AgentChatSession) => void
  onDraftCommitted?: (message: string) => void; pendingAction?: AgentChatPendingAction | null
  onPendingActionConsumed?: (id: string) => void; messageTransform?: (message: string) => string
  quickPromptScope?: AgentPanelProps['quickPromptScope']; onConversationStateChange?: (state: AgentChatConversationState) => void
  activeSubAgentSession?: AgentSubAgentSessionTarget | null; onSubAgentSessionOpen?: (target: AgentSubAgentSessionTarget) => void | Promise<void>
  host?: AgentChatConversationHost
}

const EMPTY_LABELS: Record<string, string> = {}
const EMPTY_SUGGESTIONS: AgentPanelProps['loreSuggestions'] = []
const EMPTY_FILES: string[] = []

/** One independently running AgentChat conversation bound to an immutable project/session pair. */
function AgentChatConversationTabComponent(props: AgentChatConversationTabProps) {
  const { projectId, projectType, workspace, sessionId, syncRevision = '', draft = false, active, onWorkspaceChanged, onRunningChange, onBranchSession, onDraftCommitted, pendingAction, onPendingActionConsumed, messageTransform, onConversationStateChange, host } = props
  const { t } = useTranslation()
  const client = useMemo(() => createProjectAgentChatClient(projectId, sessionId), [projectId, sessionId])
  const conversationBinding = useMemo(() => ({ mode: 'agent_chat' as const, project_id: projectId, session_id: sessionId }), [projectId, sessionId])
  const chat = useAgentChat({
    projectId, client,
    onAgentFileChange: () => onWorkspaceChanged?.(workspace, [], { impact: 'structure', origin: 'external' }),
    onWorkspaceChange: (e) => onWorkspaceChanged?.(workspace, workspaceChangePaths(e), { impact: workspaceChangeImpact(e), origin: 'external' }),
  })
  const [ready, setReady] = useState(draft)
  const flags = useRef({ mounted: false, init: false, committed: false, branching: false, syncRevision, action: '' })
  const consumed = useRef({ strings: new Set<string>(), selections: new Set<AgentPanelProps['textSelections'][number]>() })

  useEffect(() => { flags.current.mounted = true; return () => { flags.current.mounted = false } }, [])
  useEffect(() => {
    if (draft) { setReady(true); return }
    if (flags.current.init) return
    flags.current.init = true
    const initLoads: Promise<unknown>[] = [chat.loadHistory(sessionId)]
    if (!host?.sessions) initLoads.push(chat.loadSessions())
    void Promise.all(initLoads)
      .then(() => chat.resumeActiveChat(sessionId))
      .then(() => { if (flags.current.mounted) setReady(true) })
      .catch((error) => console.error('[AgentChatConversationTab] initial sync failed', { projectId, sessionId, error }))
      .finally(() => { if (flags.current.mounted) setReady(true) })
  }, [chat.loadHistory, chat.loadSessions, chat.resumeActiveChat, draft, host?.sessions, projectId, sessionId])

  useEffect(() => {
    if (flags.current.syncRevision === syncRevision) return
    flags.current.syncRevision = syncRevision
    if (!draft && flags.current.init && !chat.isExecutionActive) void chat.synchronizeActiveChat()
  }, [chat.isExecutionActive, chat.synchronizeActiveChat, draft, syncRevision])

  const send = useCallback((message: string, options?: Parameters<typeof chat.send>[1]) => {
    const transformed = messageTransform?.(message) ?? message
    return chat.send(transformed, {
      ...options, displayMessage: options?.displayMessage ?? (transformed === message ? undefined : message),
      onSubmissionAccepted: () => {
        options?.onSubmissionAccepted?.()
        if (draft && !flags.current.committed) { flags.current.committed = true; flags.current.init = true; onDraftCommitted?.(message) }
      },
    })
  }, [chat.send, draft, messageTransform, onDraftCommitted])

  useEffect(() => {
    if (!pendingAction || !ready || chat.isStreaming || chat.isExecutionActive || flags.current.action === pendingAction.id) return
    flags.current.action = pendingAction.id
    void Promise.resolve(send(pendingAction.message, { displayMessage: pendingAction.displayMessage }))
      .then((ok) => { if (ok) onPendingActionConsumed?.(pendingAction.id); else flags.current.action = '' })
      .catch((error) => { flags.current.action = ''; console.error('[AgentChatConversationTab] pending action failed', { projectId, sessionId, actionId: pendingAction.id, error }) })
  }, [chat.isExecutionActive, chat.isStreaming, onPendingActionConsumed, pendingAction, projectId, ready, send, sessionId])

  useEffect(() => { onRunningChange?.(projectId, sessionId, chat.isExecutionActive) }, [chat.isExecutionActive, onRunningChange, projectId, sessionId])
  useEffect(() => () => { onRunningChange?.(projectId, sessionId, null) }, [onRunningChange, projectId, sessionId])

  const resolveAsk = useCallback<AgentSubAgentAskResolver>(async (view, action) => {
    const askID = agentViewAskID(view)
    if (!askID) throw new Error('Cannot resolve an Ask without its interaction ID')
    return resolveAgentAskAndRefresh(action, { answer: (a) => client.answerSessionAsk(sessionId, askID, a), cancel: (r) => client.cancelSessionAsk(sessionId, askID, r) }, () => chat.loadHistory(sessionId))
  }, [chat.loadHistory, client, sessionId])

  useEffect(() => { onConversationStateChange?.({ sessionId, messages: chat.messages, isStreaming: chat.isStreaming, onResolveAsk: resolveAsk }) }, [chat.isStreaming, chat.messages, onConversationStateChange, resolveAsk, sessionId])

  const ctx = host?.composerContext
  useEffect(() => {
    if (!active || !ctx) return
    const channels = [
      ['file:', ctx.references, chat.addReference, ctx.onReferenceConsumed],
      ['lore:', ctx.loreReferences, chat.addLoreReference, ctx.onLoreReferenceConsumed],
      ['style:', ctx.styleScenes, chat.addStyleScene, ctx.onStyleSceneConsumed],
    ] as const
    const avail = new Set(channels.flatMap(([p, items]) => items.map((v) => `${p}${v}`)))
    for (const k of consumed.current.strings) if (!avail.has(k)) consumed.current.strings.delete(k)
    for (const s of consumed.current.selections) if (!ctx.textSelections.includes(s)) consumed.current.selections.delete(s)
    for (const [p, items, add, consume] of channels) for (const v of items) { const k = `${p}${v}`; if (!consumed.current.strings.has(k)) { consumed.current.strings.add(k); add(v); consume(v) } }
    for (let i = ctx.textSelections.length - 1; i >= 0; i -= 1) {
      const sel = ctx.textSelections[i]
      if (!consumed.current.selections.has(sel)) { consumed.current.selections.add(sel); chat.addTextSelection(sel); ctx.onTextSelectionConsumed(i) }
    }
  }, [active, chat.addLoreReference, chat.addReference, chat.addStyleScene, chat.addTextSelection, ctx])

  const branch = useCallback(async (view: AgentMessageView) => {
    const messageId = view.metadata.canonical_message_id?.trim()
    if (!onBranchSession || draft || flags.current.branching || !messageId) return
    flags.current.branching = true
    try { onBranchSession(await branchAgentChatSession(projectId, sessionId, messageId)); notifyAgentChatProjectUpdated(projectId) }
    catch (error) { console.error(`[AgentChatConversationTab] branching failed project_id=${projectId} session_id=${sessionId}`, error); toast.error(t('chat.sessionRail.branchFailed'), { description: error instanceof Error ? error.message : String(error) }) }
    finally { flags.current.branching = false }
  }, [draft, onBranchSession, projectId, sessionId, t])

  const handleCreateBranch = useMemo(
    () => (onBranchSession && !draft ? (v: AgentMessageView) => { void branch(v) } : undefined),
    [branch, draft, onBranchSession],
  )
  const handleAnalyzeContext = useCallback(
    (m: string, o?: Parameters<typeof chat.analyzeContext>[1]) => chat.analyzeContext(messageTransform?.(m) ?? m, o),
    [chat.analyzeContext, messageTransform],
  )
  const handleRetryRecovery = useCallback(() => { void chat.resumeActiveChat() }, [chat.resumeActiveChat])
  const handleWorkspaceChanged = useCallback(
    (paths: string[]) => onWorkspaceChanged?.(workspace, paths, { impact: 'structure', origin: 'external' }),
    [onWorkspaceChanged, workspace],
  )

  return (
    <AgentPanel
      page={props.page} projectId={projectId} active={active} agentKind={projectType === 'book' ? 'writing' : 'general'} workspace={workspace}
      chrome={host?.chrome ?? 'workbench'} view={host?.view} onViewChange={host?.onViewChange} sessionActionsDisabled={host?.sessionActionsDisabled ?? false}
      sessionRailVisible={host?.sessionRailVisible} onSessionRailVisibleChange={host?.onSessionRailVisibleChange} initializing={!ready}
      quickPromptScope={host?.quickPromptScope ?? props.quickPromptScope} composerDraftScope={host?.composerDraftScope}
      composerSettings={props.composerSettings} currentChapter={host?.currentChapter} selectedFile={host?.selectedFile ?? null}
      tellers={props.tellers} imagePresets={props.imagePresets} reviewFeedback={props.reviewFeedback} onReviewFeedbackOpen={props.onReviewFeedbackOpen}
      onReviewFeedbackRemove={props.onReviewFeedbackRemove} onReviewFeedbackSubmitted={props.onReviewFeedbackSubmitted}
      onReviewFeedbackSubmissionFailed={props.onReviewFeedbackSubmissionFailed} messages={chat.messages} sessions={host?.sessions ?? chat.sessions}
      activeSessionId={chat.activeSessionId || sessionId} sessionDraft={draft} sessionTransitionPending={host?.sessionTransitionPending}
      conversationBinding={conversationBinding} isStreaming={chat.isStreaming}
      isExecutionActive={chat.isExecutionActive} runtimeProjection={chat.runtimeProjection} abortPending={chat.abortPending}
      commandSubmitting={chat.commandSubmitting} queueActionPendingCommandID={chat.queueActionPendingCommandID} activityContent={chat.activityContent}
      references={chat.references} loreReferences={chat.loreReferences} loreReferenceLabels={host?.loreReferenceLabels ?? EMPTY_LABELS}
      loreSuggestions={host?.loreSuggestions ?? EMPTY_SUGGESTIONS} styleScenes={chat.styleScenes} textSelections={chat.textSelections} planMode={chat.planMode}
      hasEarlierMessages={chat.hasEarlierMessages} isLoadingEarlierHistory={chat.isLoadingEarlierHistory} fileSuggestions={host?.fileSuggestions ?? EMPTY_FILES}
      onCreateSession={props.onCreateSession} onCreateBranch={handleCreateBranch}
      onSwitchSession={host?.onSwitchSession ?? chat.switchChatSession} onRenameSession={host?.onRenameSession ?? chat.renameChatSession}
      onDeleteSession={host?.onDeleteSession ?? chat.deleteChatSession} onLoadEarlierHistory={chat.loadEarlierHistory} onRefreshHistory={chat.loadHistory}
      onAnswerAsk={client.answerSessionAsk} onCancelAsk={client.cancelSessionAsk} onRemoveContextCompaction={client.removeContextCompaction}
      onSend={send} onAnalyzeContext={handleAnalyzeContext} ideContext={host?.ideContext}
      onStop={chat.stop} onSuspend={chat.suspend} onResumeTask={chat.resumeTask} recoveryFailed={chat.recoveryFailed}
      onRetryRecovery={handleRetryRecovery} onSteerQueuedCommand={chat.steerQueuedCommand}
      onDeleteQueuedCommand={chat.deleteQueuedCommand} onEditQueuedCommand={chat.editQueuedCommand} onReferenceRemove={chat.removeReference}
      onLoreReferenceAdd={chat.addLoreReference} onLoreReferenceRemove={chat.removeLoreReference} onStyleSceneAdd={chat.addStyleScene}
      onStyleSceneRemove={chat.removeStyleScene} onTextSelectionRemove={chat.removeTextSelection} onInsertIllustration={host?.onInsertIllustration}
      onPlanModeChange={chat.setPlanMode} onPlanModeToggle={chat.togglePlanMode} onApproveProposedPlan={chat.approveProposedPlan}
      onExitPlanMode={chat.exitPlanMode} onOpenChangeReview={props.onOpenChangeReview}
      activeSubAgentSession={props.activeSubAgentSession ?? host?.activeSubAgentSession}
      onSubAgentSessionOpen={props.onSubAgentSessionOpen ?? host?.onSubAgentSessionOpen}
      onWorkspaceChanged={handleWorkspaceChanged}
    />
  )
}

export const AgentChatConversationTab = memo(AgentChatConversationTabComponent)

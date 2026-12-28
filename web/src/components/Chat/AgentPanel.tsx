import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Plus, SlidersHorizontal, Sparkles } from 'lucide-react'
import { motion } from 'motion/react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { LoadingState } from '@/components/common/LoadingState'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { Button } from '@/components/ui/button'
import { useConversationGoal } from '@/features/agent-goal/use-conversation-goal'
import type { AgentQuickPromptScope } from '@/features/agent-quick-prompts/defaults'
import { useAgentQuickPromptControls } from '@/features/agent-quick-prompts/use-agent-quick-prompt-controls'
import { CustomAgentSelect } from '@/features/agents/CustomAgentSelect'
import { AgentChangeSummaryCard } from '@/features/changes/agent/AgentChangeSummaryCard'
import { MAX_REVIEW_FEEDBACK_COMMENT_COUNT, MAX_REVIEW_FEEDBACK_CONTEXT_BYTES, reviewFeedbackCommentCount, reviewFeedbackContextBytes, type ReviewFeedbackBatch, type ReviewFeedbackComment, type ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { useProjectChangeGroups } from '@/features/changes/use-change-review'
import { supportsRuntimeOperation, type ConversationConfigBinding } from '@/features/conversation-config/types'
import { useConversationConfig } from '@/features/conversation-config/use-conversation-config'
import { DEFAULT_NARRATIVE_STYLE_ID, narrativeStyleName, resolveNarrativeStyle } from '@/features/interactive/narrative-style'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { novaEase, sessionCanvas } from '@/features/motion/motion-tokens'
import type { ChatSendOptions } from '@/hooks/useAgentChat'
import type { PersistedUserSettingsController } from '@/hooks/usePersistedUserSettings'
import { useSkillCommands } from '@/hooks/useSkillCommands'
import { BUILTIN_WRITING_SKILLS, DEFAULT_WRITING_SKILL, resolveWritingSkillSelection, useWritingSkillOptions, type WritingSkillOption } from '@/hooks/useWritingSkillOptions'
import { resolveAgentAskAndRefresh } from '@/lib/agent-ask'
import { agentSubAgentSessionKey, agentViewAskID, agentViewContent, selectAgentTokenUsageRecords, type AgentMessageView, type AgentPartRef, type AgentTokenUsageRecord } from '@/lib/agent-message-view'
import { localizeAgentRuntimeReason } from '@/lib/agent-runtime-error'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { APIError, createVersion, versionQueryKeys, type ActiveChatTask, type AgentAskAnswer, type AgentAskResolution, type AgentRuntimeQueuedCommand, type ChapterIllustration, type ChapterSummary, type ContextAnalysis, type IDEContext, type SessionSummary, type TextSelection } from '@/lib/api'
import { formatPlanDiscussionMessage } from '@/lib/plan-mode'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { AgentSubAgentSessionPanel, type AgentSubAgentSessionTarget } from './AgentSubAgentSessionPanel'
import { AgentTaskControls } from './AgentTaskControls'
import { PersistedSettingsMenuSub } from './ComposerMenuRow'
import { CONTEXT_ANALYSIS_SIMULATED_MESSAGE, ContextAnalysisDialog } from './ContextAnalysisDialog'
import type { ReferencePickerItem } from './FileReferencePicker'
import { ImageGenerationSettingsMenu } from './ImageGenerationSettingsMenu'
import { InputArea, type AgentPage, type InputAreaPrefill, type InputAreaSendOptions } from './InputArea'
import { MessageList } from './MessageList'
import { SessionHistoryPopover, SessionManagementPanel } from './SessionHistoryPopover'
import { SessionRailToggle } from './SessionRailToggle'

export type AgentPanelView = 'chat' | 'sessions'
export type AgentPanelChrome = 'panel' | 'workbench'

const WRITING_AGENT_INIT_EVENT = 'nova:writing-agent-init'
const StableMessageList = memo(MessageList)
const EMPTY_STRING_ARRAY: string[] = []
const EMPTY_LORE_SUGGESTIONS: ReferencePickerItem[] = []
const EMPTY_QUEUED_COMMANDS: AgentRuntimeQueuedCommand[] = []

export const WRITING_COMPOSER_SETTING_DEFAULTS = {
  ide_story_teller_id: DEFAULT_NARRATIVE_STYLE_ID,
  ide_image_preset_id: 'game-cg',
  writing_skill_default: DEFAULT_WRITING_SKILL,
} as const

export type WritingComposerSettingsController = PersistedUserSettingsController<typeof WRITING_COMPOSER_SETTING_DEFAULTS>

export interface AgentPanelProps {
  page?: AgentPage; projectId: string; workspace: string; agentKind?: 'writing' | 'general'; active?: boolean
  chrome?: AgentPanelChrome; view?: AgentPanelView; onViewChange?: (view: AgentPanelView) => void
  sessionActionsDisabled?: boolean; sessionRailVisible?: boolean; onSessionRailVisibleChange?: (visible: boolean) => void
  initializing?: boolean; quickPromptScope?: AgentQuickPromptScope; composerDraftScope?: string
  composerSettings: WritingComposerSettingsController; currentChapter?: ChapterSummary; selectedFile: string | null
  tellers: Teller[]; imagePresets?: ImagePreset[]; messages: AgentUIMessage[]; sessions: SessionSummary[]
  activeSessionId: string; sessionDraft?: boolean; conversationBinding?: ConversationConfigBinding
  isStreaming: boolean; sessionTransitionPending?: boolean; isExecutionActive: boolean; runtimeProjection?: ActiveChatTask | null
  abortPending?: boolean; commandSubmitting?: boolean; queueActionPendingCommandID?: string; activityContent: string
  references: string[]; loreReferences: string[]; loreReferenceLabels: Record<string, string>; loreSuggestions: ReferencePickerItem[]
  styleScenes: string[]; textSelections: TextSelection[]; ideContext?: IDEContext; planMode: boolean
  hasEarlierMessages: boolean; isLoadingEarlierHistory: boolean; fileSuggestions: string[]
  onCreateSession: (title?: string, customAgentId?: string) => void | Promise<void>
  onCreateBranch?: (view: AgentMessageView) => void
  onSwitchSession: (id: string) => void | Promise<void>
  onRenameSession: (id: string, title: string) => void | Promise<void>
  onDeleteSession: (id: string) => void | Promise<void>
  onLoadEarlierHistory: () => void | Promise<void>
  onRefreshHistory: (sessionId?: string) => void | Promise<void>
  onAnswerAsk?: (sessionId: string, askId: string, answers: AgentAskAnswer[]) => Promise<AgentAskResolution>
  onCancelAsk?: (sessionId: string, askId: string, reason?: string) => Promise<AgentAskResolution>
  onRemoveContextCompaction?: (() => Promise<boolean>) | null
  onSend: (message: string, options?: ChatSendOptions) => boolean | Promise<boolean>
  onAnalyzeContext: (message: string, options?: { writingSkill?: string; pageContext?: ChatSendOptions['pageContext']; ideContext?: IDEContext; imagePresetId?: string; tellerId?: string }) => Promise<ContextAnalysis>
  onStop: () => void; onSuspend?: () => void; onResumeTask?: () => void; recoveryFailed?: boolean; onRetryRecovery?: () => void
  onSteerQueuedCommand?: (item: AgentRuntimeQueuedCommand) => boolean | Promise<boolean>
  onDeleteQueuedCommand?: (item: AgentRuntimeQueuedCommand) => boolean | Promise<boolean>
  onEditQueuedCommand?: (item: AgentRuntimeQueuedCommand) => string | null | Promise<string | null>
  onReferenceRemove: (path: string) => void; onLoreReferenceAdd: (id: string) => void; onLoreReferenceRemove: (id: string) => void
  onStyleSceneAdd: (scene: string) => void; onStyleSceneRemove: (scene: string) => void; onTextSelectionRemove: (index: number) => void
  onInsertIllustration?: (illustration: ChapterIllustration) => void; onPlanModeChange: (value: boolean) => void
  onPlanModeToggle: () => void; onApproveProposedPlan: (ref: AgentPartRef) => void; onExitPlanMode: () => void
  reviewFeedback?: ReviewFeedbackBatch | null
  onReviewFeedbackOpen?: (selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => void
  onReviewFeedbackRemove?: (selection: ReviewFeedbackSelection, commentID: string) => void
  onReviewFeedbackSubmitted?: (feedback: ReviewFeedbackBatch) => void
  onReviewFeedbackSubmissionFailed?: (feedback: ReviewFeedbackBatch) => void
  onOpenChangeReview?: (reviewThreadID: string, groupID: string) => void
  onWorkspaceChanged?: (paths: string[]) => void | Promise<void>
  activeSubAgentSession?: AgentSubAgentSessionTarget | null
  onSubAgentSessionOpen?: (target: AgentSubAgentSessionTarget) => void | Promise<void>
}

const writingSkillLabel = (name: string, t: ReturnType<typeof useTranslation>['t']) =>
  name === 'novel-lite' ? t('chat.writingSkill.preset.lite') : name === 'novel-standard' ? t('chat.writingSkill.preset.standard') : name

function WritingComposerMenus({ enabled, imagePresets, imagePresetID, tellers, tellerID, writingSkills, writingSkill, persistedSettings, projectId, streaming }: {
  enabled: boolean; imagePresets: ImagePreset[]; imagePresetID: string; tellers: Teller[]; tellerID: string
  writingSkills: WritingSkillOption[]; writingSkill: string; persistedSettings: WritingComposerSettingsController; projectId: string; streaming: boolean
}) {
  const { t } = useTranslation()
  const presets = useMemo(() => (
    imagePresets.some((p) => p.id === imagePresetID)
      ? imagePresets
      : [{ id: imagePresetID || 'game-cg', name: imagePresetID || 'game-cg', description: '', prompt: '', custom: true, version: 1 }, ...imagePresets]
  ), [imagePresetID, imagePresets])
  const selectedPreset = presets.find((p) => p.id === imagePresetID) ?? presets.find((p) => p.id === 'game-cg') ?? presets[0]
  const selectedTeller = resolveNarrativeStyle(tellers, tellerID)
  const restoreDefault = { id: '', label: t('chat.writingSettings.restoreDefault') }
  const normalizedSkills = useMemo(() => {
    if (writingSkills.some((o) => o.name === writingSkill)) return writingSkills
    const name = writingSkill || DEFAULT_WRITING_SKILL
    const scope = BUILTIN_WRITING_SKILLS.includes(name as typeof BUILTIN_WRITING_SKILLS[number]) ? 'builtin' : 'workspace'
    return [{ name, description: '', scope, path: '', active: true, agent: 'ide' as const }, ...writingSkills]
  }, [writingSkill, writingSkills])
  const selectedSkill = normalizedSkills.find((o) => o.name === writingSkill) ?? normalizedSkills.find((o) => o.name === DEFAULT_WRITING_SKILL)

  return (
    <>
      <ImageGenerationSettingsMenu projectId={projectId} disabled={!enabled || streaming}>
        <PersistedSettingsMenuSub
          icon={Sparkles} label={t('chat.imagePreset')} currentLabel={selectedPreset?.name || imagePresetID} value={selectedPreset?.id || imagePresetID}
          options={presets.map((p) => ({ id: p.id, label: p.name || p.id }))} saving={persistedSettings.isSaving('ide_image_preset_id')}
          disabled={!enabled || streaming} onValueChange={(v) => persistedSettings.persist('ide_image_preset_id', v)}
        />
      </ImageGenerationSettingsMenu>
      {tellers.length > 0 && (
        <PersistedSettingsMenuSub
          icon={SlidersHorizontal} label={t('chat.teller')} currentLabel={selectedTeller ? narrativeStyleName(selectedTeller, t) : tellerID} value={selectedTeller?.id || tellerID}
          options={[restoreDefault, ...tellers.map((i) => ({ id: i.id, label: narrativeStyleName(i, t) }))]}
          saving={persistedSettings.isSaving('ide_story_teller_id')} disabled={!enabled} onValueChange={(v) => persistedSettings.persist('ide_story_teller_id', v)}
        />
      )}
      <PersistedSettingsMenuSub
        icon={Sparkles} label={t('chat.writingSkill')}
        currentLabel={selectedSkill ? `${writingSkillLabel(selectedSkill.name, t)} · ${t(`chat.writingSkill.source.${selectedSkill.scope}`)}` : writingSkill}
        value={selectedSkill?.name || writingSkill}
        options={[restoreDefault, ...normalizedSkills.map((o) => ({ id: o.name, label: writingSkillLabel(o.name, t), meta: t(`chat.writingSkill.source.${o.scope}`) }))]}
        saving={persistedSettings.isSaving('writing_skill_default')} disabled={!enabled} emptyLabel={t('chat.writingSkill.empty')}
        onValueChange={(v) => persistedSettings.persist('writing_skill_default', v)}
      />
    </>
  )
}

/** Writing & General Agent surface, switchable between conversation and session management. */
function AgentPanelComponent({
  page, projectId, workspace, agentKind = 'writing', active = true, chrome = 'panel',
  view: controlledView, onViewChange, sessionActionsDisabled, sessionRailVisible = true,
  onSessionRailVisibleChange, initializing = false, quickPromptScope: configuredQuickPromptScope,
  composerDraftScope, composerSettings: persistedSettings, tellers, imagePresets = [],
  messages, sessions, activeSessionId, sessionDraft = false, conversationBinding, isStreaming,
  sessionTransitionPending = false, isExecutionActive, runtimeProjection = null,
  abortPending = false, commandSubmitting = false, queueActionPendingCommandID = '',
  activityContent, references, loreReferences, loreReferenceLabels, loreSuggestions,
  styleScenes, textSelections, ideContext, planMode, hasEarlierMessages, isLoadingEarlierHistory,
  fileSuggestions, onCreateSession, onCreateBranch, onSwitchSession, onRenameSession,
  onDeleteSession, onLoadEarlierHistory, onRefreshHistory, onAnswerAsk, onCancelAsk,
  onRemoveContextCompaction = null, onSend, onAnalyzeContext, onStop, onSuspend, onResumeTask,
  recoveryFailed = false, onRetryRecovery, onSteerQueuedCommand, onDeleteQueuedCommand,
  onEditQueuedCommand, onReferenceRemove, onLoreReferenceAdd, onLoreReferenceRemove,
  onStyleSceneAdd, onStyleSceneRemove, onTextSelectionRemove, onInsertIllustration,
  onPlanModeChange, onPlanModeToggle, onApproveProposedPlan, onExitPlanMode, reviewFeedback,
  onReviewFeedbackOpen, onReviewFeedbackRemove, onReviewFeedbackSubmitted,
  onReviewFeedbackSubmissionFailed, onOpenChangeReview, onWorkspaceChanged,
  activeSubAgentSession = null, onSubAgentSessionOpen,
}: AgentPanelProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const dockedChrome = chrome === 'panel'
  const generalAgent = agentKind === 'general'
  const [internalView, setInternalView] = useState<AgentPanelView>('chat')
  const view = controlledView ?? internalView
  const setView = useCallback((next: AgentPanelView) => { if (controlledView === undefined) setInternalView(next); onViewChange?.(next) }, [controlledView, onViewChange])

  const [inputPrefill, setInputPrefill] = useState<InputAreaPrefill | null>(null)
  const [analysisState, setAnalysisState] = useState<{ open: boolean; loading: boolean; error: string | null; data: ContextAnalysis | null }>({ open: false, loading: false, error: null, data: null })
  const [fallbackSubAgentSession, setFallbackSubAgentSession] = useState<AgentSubAgentSessionTarget | null>(null)
  const [inputAreaHeight, setInputAreaHeight] = useState(0)
  const pendingWritingInitRef = useRef<string | null>(null)
  const [chatPaneHost] = useState(() => createStablePortalHost('relative flex h-full min-h-0 w-full min-w-0 flex-col'))

  const recoveryPaused = Boolean(runtimeProjection?.recovery_paused)
  const runtimeRecovering = !recoveryFailed && Boolean(runtimeProjection?.runtime_recoverable && runtimeProjection.phase !== 'suspended' && !runtimeProjection.stream_attached)
  const recoveryAbortAvailable = Boolean(runtimeProjection?.recovery_actions?.some((a) => a.kind === 'abort'))
  const activeControlsDisabled = isStreaming && (!runtimeProjection?.active_operation_id?.trim() || Boolean(runtimeProjection?.runtime_recoverable && !runtimeProjection.stream_attached))
  const sessionControlsDisabled = sessionActionsDisabled ?? (isStreaming || sessionTransitionPending)

  const ideTellerId = persistedSettings.values.ide_story_teller_id
  const imagePresetId = persistedSettings.values.ide_image_preset_id
  const skillCatalogEnabled = Boolean(projectId.trim())
  const skillCommands = useSkillCommands({ agentKey: generalAgent ? 'general' : 'ide', projectId, enabled: skillCatalogEnabled })
  const writingSkillOptions = useWritingSkillOptions(projectId, skillCatalogEnabled)
  const writingSkill = useMemo(() => resolveWritingSkillSelection(persistedSettings.values.writing_skill_default, writingSkillOptions), [persistedSettings.values.writing_skill_default, writingSkillOptions])
  const changeGroupsQuery = useProjectChangeGroups(active && projectId && activeSessionId && !sessionDraft ? projectId : '', { sessionID: activeSessionId })
  const prevTokenUsageRef = useRef<AgentTokenUsageRecord[]>([])
  const tokenUsageMessages = useMemo(() => {
    const next = selectAgentTokenUsageRecords(messages)
    const prev = prevTokenUsageRef.current
    if (prev.length === next.length && prev.every((item, idx) => item === next[idx])) return prev
    prevTokenUsageRef.current = next
    return next
  }, [messages])

  const effectiveConversationBinding = useMemo<ConversationConfigBinding | undefined>(
    () => conversationBinding ?? (activeSessionId ? { mode: generalAgent ? 'agent_chat' : 'writing', project_id: projectId, session_id: activeSessionId } : undefined),
    [activeSessionId, conversationBinding, generalAgent, projectId],
  )
  const agentSelectionConfig = useConversationConfig(effectiveConversationBinding)
  const conversationGoal = useConversationGoal(effectiveConversationBinding, isExecutionActive)

  const activeRunID = useMemo(() => {
    if (!isExecutionActive) return ''
    if (runtimeProjection?.active_operation_id?.trim()) return runtimeProjection.active_operation_id.trim()
    for (let i = messages.length - 1; i >= 0; i -= 1) {
      const m = messages[i]?.metadata
      if (m && !m.subagent && m.run_id) return m.run_id
    }
    return ''
  }, [isExecutionActive, messages, runtimeProjection?.active_operation_id])

  const lastRuntimeFailure = !runtimeProjection?.active && runtimeProjection?.last_operation?.status === 'failed' ? localizeAgentRuntimeReason(runtimeProjection.last_operation.reason, '', t) : ''
  const styleSceneSuggestions = useMemo(() => {
    const teller = resolveNarrativeStyle(tellers, ideTellerId)
    return Array.from(new Set((teller?.style_rules || []).map((r) => r.scene.trim()).filter((s) => s && s.toLowerCase() !== 'global' && s !== '全局')))
  }, [ideTellerId, tellers])
  const pushPrefill = useCallback((prompt: string, mode?: 'replace' | 'append') => setInputPrefill((cur) => ({ prompt, nonce: (cur?.nonce || 0) + 1, mode })), [])

  useEffect(() => {
    if (page || generalAgent || chrome === 'workbench' || (configuredQuickPromptScope && configuredQuickPromptScope !== 'writing') || !active) return
    const onInit = (event: Event) => {
      const detail = (event as CustomEvent<{ prompt?: string; autoSend?: boolean }>).detail
      const prompt = detail?.prompt || t('writingAgent.initPrompt')
      setView('chat')
      if (detail?.autoSend && !isStreaming) {
        if (!persistedSettings.loading) onSend(prompt, { writingSkill, ideContext, imagePresetId, tellerId: ideTellerId })
        else pendingWritingInitRef.current = prompt
        return
      }
      pushPrefill(prompt)
    }
    window.addEventListener(WRITING_AGENT_INIT_EVENT, onInit)
    return () => window.removeEventListener(WRITING_AGENT_INIT_EVENT, onInit)
  }, [active, chrome, configuredQuickPromptScope, generalAgent, ideContext, ideTellerId, imagePresetId, isStreaming, onSend, page, persistedSettings.loading, pushPrefill, setView, t, writingSkill])

  useEffect(() => {
    if (generalAgent || persistedSettings.loading || isStreaming || !pendingWritingInitRef.current) return
    const prompt = pendingWritingInitRef.current
    pendingWritingInitRef.current = null
    onSend(prompt, { writingSkill, ideContext, imagePresetId, tellerId: ideTellerId })
  }, [generalAgent, ideContext, ideTellerId, imagePresetId, isStreaming, onSend, persistedSettings.loading, writingSkill])

  useEffect(() => { pendingWritingInitRef.current = null }, [workspace])
  useEffect(() => { setFallbackSubAgentSession(null) }, [activeSessionId])

  const handleAnalyzeContext = useCallback(async (message: string) => {
    setAnalysisState((s) => ({ ...s, loading: true, error: null, data: null }))
    try {
      const data = await onAnalyzeContext(message, generalAgent ? { pageContext: page?.context } : { writingSkill: page ? undefined : writingSkill, pageContext: page?.context, ideContext, imagePresetId, tellerId: ideTellerId })
      setAnalysisState((s) => ({ ...s, loading: false, data }))
    } catch (e) { setAnalysisState((s) => ({ ...s, loading: false, error: (e as Error).message, data: null })) }
  }, [generalAgent, ideContext, ideTellerId, imagePresetId, onAnalyzeContext, page, writingSkill])

  const openSubAgentSession = useCallback((message: AgentMessageView) => {
    const key = agentSubAgentSessionKey(message)
    if (!key || !activeSessionId) return
    const target: AgentSubAgentSessionTarget = { parentSessionId: activeSessionId, sessionKey: key, name: message.metadata.agent_name || message.metadata.subagent_type || t('chat.subagent.label') }
    if (onSubAgentSessionOpen) void onSubAgentSessionOpen(target)
    else setFallbackSubAgentSession(target)
  }, [activeSessionId, onSubAgentSessionOpen, t])

  const continuePlanDiscussion = useCallback((message: AgentMessageView) => {
    setView('chat'); onPlanModeChange(true); pushPrefill(formatPlanDiscussionMessage(agentViewContent(message)))
  }, [onPlanModeChange, pushPrefill, setView])

  const timelineAttachments = useMemo(() => (changeGroupsQuery.data ?? [])
    .filter((s) => Boolean(s.run_id) && s.run_id !== activeRunID)
    .map((summary, index) => ({
      id: summary.id, runId: summary.run_id || '',
      content: <AgentChangeSummaryCard projectId={projectId} summary={summary} disabled={isExecutionActive} eagerPreload={!isExecutionActive && index === 0} onReview={(tid, gid) => onOpenChangeReview?.(tid, gid)} onWorkspaceChanged={onWorkspaceChanged} />,
    })), [activeRunID, changeGroupsQuery.data, isExecutionActive, onOpenChangeReview, onWorkspaceChanged, projectId])

  const sendWithWritingSkill = useCallback(async (message: string, inputOptions?: InputAreaSendOptions) => {
    const snapshot = message.trim().match(/^\/snapshot(?:\s+([\s\S]*))?$/)
    if (snapshot) {
      const toastID = toast.loading(t('versions.saving'))
      try {
        const result = await createVersion(projectId, snapshot[1]?.trim())
        toast.success(t('versions.saved', { message: result.version?.message || result.message }), { id: toastID })
        console.info('[AgentPanel] Created workspace version', { projectId, versionId: result.version?.id })
        await queryClient.invalidateQueries({ queryKey: versionQueryKeys.all })
        return true
      } catch (error) {
        if (error instanceof APIError && error.code === 'api.versions.noChanges') { toast.info(t('versions.noChanges'), { id: toastID }); return true }
        console.error('[AgentPanel] Failed to create workspace version', { projectId, error })
        toast.error(error instanceof Error ? error.message : t('versions.createFailed'), { id: toastID })
        return false
      }
    }
    if (message.trim() === '/new') { if (sessionControlsDisabled) return false; await onCreateSession(); return true }
    if (persistedSettings.loading) return false
    const feedbackSelection = reviewFeedback?.filter((sel) => sel.comments.length) ?? []
    const feedbackCount = reviewFeedbackCommentCount(feedbackSelection)
    if (feedbackCount > MAX_REVIEW_FEEDBACK_COMMENT_COUNT) { toast.error(t('changes.feedback.tooMany', { maximum: MAX_REVIEW_FEEDBACK_COMMENT_COUNT })); return false }
    if (feedbackSelection.length && reviewFeedbackContextBytes(feedbackSelection) > MAX_REVIEW_FEEDBACK_CONTEXT_BYTES) { toast.error(t('changes.feedback.tooLarge')); return false }
    const feedback = feedbackSelection.length ? feedbackSelection.map((sel) => ({ source: sel.source || ('workspace_change' as const), reviewThreadId: sel.reviewThreadId, commentIds: sel.comments.map((c) => c.id) })) : undefined
    const effectiveMessage = message.trim() || (feedback ? t('changes.feedback.defaultMessage', { count: feedbackCount }) : message)
    let started = false, restored = false
    const onStart = () => { if (feedbackSelection.length && !started) { started = true; onReviewFeedbackSubmitted?.(feedbackSelection) } }
    const onError = () => { if (feedbackSelection.length && started && !restored) { restored = true; onReviewFeedbackSubmissionFailed?.(feedbackSelection) } }
    const accepted = await onSend(effectiveMessage, {
      attachments: inputOptions?.attachments,
      ...(generalAgent || page ? {} : { writingSkill, ideContext, imagePresetId, tellerId: ideTellerId }),
      pageContext: page?.context, reviewFeedback: feedback,
      reviewFeedbackDisplay: feedbackSelection.length ? { comments: feedbackSelection.flatMap((sel) => sel.comments) } : undefined,
      loreReferenceLabels, onSubmissionStart: onStart, onSubmissionAccepted: inputOptions?.onSubmissionAccepted, onSubmissionError: onError,
    })
    if (accepted) onStart(); else onError()
    return accepted
  }, [generalAgent, ideContext, ideTellerId, imagePresetId, loreReferenceLabels, onCreateSession, onReviewFeedbackSubmissionFailed, onReviewFeedbackSubmitted, onSend, page, persistedSettings.loading, projectId, queryClient, reviewFeedback, sessionControlsDisabled, t, writingSkill])

  const runGoalMutation = useCallback(async (mutate: () => Promise<unknown>, stopIfActive = true) => {
    if (!(await mutate())) { toast.error(t('chat.goal.updateFailed')); return false }
    if (stopIfActive && isExecutionActive) onStop()
    return true
  }, [isExecutionActive, onStop, t])

  const submitGoal = useCallback(async (objective: string, inputOptions?: InputAreaSendOptions) => {
    if (objective.trim() === '/new' || /^\/snapshot(?:\s|$)/.test(objective.trim())) return sendWithWritingSkill(objective, inputOptions)
    if (planMode) onPlanModeChange(false)
    if (!(await runGoalMutation(() => conversationGoal.set(objective), false))) return false
    return sendWithWritingSkill(objective, inputOptions)
  }, [conversationGoal.set, onPlanModeChange, planMode, runGoalMutation, sendWithWritingSkill])

  const handleGoalPause = useCallback(() => { void runGoalMutation(conversationGoal.pause) }, [conversationGoal.pause, runGoalMutation])
  const handleGoalClear = useCallback(() => { void runGoalMutation(conversationGoal.clear) }, [conversationGoal.clear, runGoalMutation])
  const handleInputPrefillConsumed = useCallback(() => setInputPrefill(null), [])
  const handleContextAnalyzeAction = useCallback(() => {
    setAnalysisState((s) => ({ ...s, open: true }))
    void handleAnalyzeContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE)
  }, [handleAnalyzeContext])

  const returnQueuedCommandToEditor = useCallback(async (item: AgentRuntimeQueuedCommand) => {
    const prompt = await onEditQueuedCommand?.(item)
    if (typeof prompt === 'string') pushPrefill(prompt)
  }, [onEditQueuedCommand, pushPrefill])

  const quickPrompts = useAgentQuickPromptControls({
    scope: configuredQuickPromptScope ?? (generalAgent || page ? undefined : 'writing'),
    disabled: persistedSettings.loading,
    onFill: useCallback((prompt: string) => pushPrefill(prompt, 'append'), [pushPrefill]),
    onSend: sendWithWritingSkill,
  })

  const resolveAsk = useCallback(async (viewItem: AgentMessageView, action: { status: 'answered'; answers: AgentAskAnswer[] } | { status: 'cancelled' }) => {
    const askID = agentViewAskID(viewItem)
    if (!activeSessionId || !askID || !onAnswerAsk || !onCancelAsk) throw new Error('Cannot resolve an Ask without its Session and interaction handlers')
    return resolveAgentAskAndRefresh(action, { answer: (a) => onAnswerAsk(activeSessionId, askID, a), cancel: (r) => onCancelAsk(activeSessionId, askID, r) }, () => onRefreshHistory(activeSessionId))
  }, [activeSessionId, onAnswerAsk, onCancelAsk, onRefreshHistory])

  const attachmentScope = useMemo(() => (activeSessionId ? { kind: 'session' as const, id: activeSessionId } : undefined), [activeSessionId])
  const contentClassName = dockedChrome ? undefined : 'mx-auto w-full max-w-[56rem]'
  const afterContent = useMemo(() => (recoveryFailed || runtimeProjection?.phase === 'suspended' || lastRuntimeFailure ? (
    <>
      {recoveryFailed && (
        <div role="alert" className="rounded-lg border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-xs text-[var(--nova-danger)]">
          <p>{t('chat.activity.recoveryFailed')}</p>
          <Button variant="outline" size="sm" className="mt-2" onClick={onRetryRecovery}>{t('chat.activity.retryRecovery')}</Button>
        </div>
      )}
      <AgentTaskControls suspended={runtimeProjection?.phase === 'suspended'} pending={commandSubmitting || abortPending} onResume={onResumeTask} onAbort={onStop} />
      {lastRuntimeFailure && <div role="alert" className="whitespace-pre-wrap break-words rounded-lg border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-xs leading-relaxed text-[var(--nova-danger)]">{t('chat.activity.requestFailed', { error: lastRuntimeFailure })}</div>}
    </>
  ) : null), [abortPending, commandSubmitting, lastRuntimeFailure, onResumeTask, onRetryRecovery, onStop, recoveryFailed, runtimeProjection?.phase, t])

  const composerSettingsControl = useMemo(() => (
    <>
      {quickPrompts.menuItem}
      {!generalAgent && !page && (
        <WritingComposerMenus
          enabled={Boolean(workspace) && !persistedSettings.loading} imagePresets={imagePresets} imagePresetID={imagePresetId}
          tellers={tellers} tellerID={ideTellerId} writingSkills={writingSkillOptions} writingSkill={writingSkill}
          persistedSettings={persistedSettings} projectId={projectId} streaming={isStreaming}
        />
      )}
    </>
  ), [generalAgent, ideTellerId, imagePresetId, imagePresets, isStreaming, page, persistedSettings, projectId, quickPrompts.menuItem, tellers, workspace, writingSkill, writingSkillOptions])

  const draftKey = useMemo(() => JSON.stringify(['chat', projectId, activeSessionId, composerDraftScope ?? '']), [activeSessionId, composerDraftScope, projectId])
  const queuedCommands = runtimeProjection?.queue ?? EMPTY_QUEUED_COMMANDS
  const effectiveLoreReferences = generalAgent && !page ? EMPTY_STRING_ARRAY : loreReferences
  const effectiveLoreSuggestions = generalAgent && !page ? EMPTY_LORE_SUGGESTIONS : loreSuggestions
  const effectiveStyleScenes = generalAgent ? EMPTY_STRING_ARRAY : styleScenes
  const effectiveStyleSceneSuggestions = generalAgent ? EMPTY_STRING_ARRAY : styleSceneSuggestions
  const stopHandler = runtimeRecovering || recoveryPaused || !supportsRuntimeOperation(agentSelectionConfig.snapshot, 'pause') ? onStop : onSuspend || onStop

  const chatPane = initializing ? (
    <LoadingState label={t('router.loading')} layout="conversation" className="h-full min-h-0" />
  ) : (
    <div className="relative flex h-full min-h-0 min-w-0 flex-1 flex-col">
      <motion.div data-nova-session-canvas data-state={sessionTransitionPending ? 'transitioning' : 'active'} aria-busy={sessionTransitionPending} className={cn('relative flex min-h-0 flex-1 flex-col', sessionTransitionPending && 'pointer-events-none select-none')} variants={sessionCanvas} initial={false} animate={sessionTransitionPending ? 'transitioning' : 'active'}>
        {dockedChrome && messages.length === 0 && !isStreaming && quickPrompts.cards}
        <StableMessageList
          projectId={projectId} attachmentScope={attachmentScope}
          messages={messages} isStreaming={isStreaming} visible={active} isExecutionActive={isExecutionActive}
          activityContent={recoveryFailed ? '' : runtimeRecovering ? t('chat.activity.recovering') : recoveryPaused ? t('chat.activity.recoveryPaused') : activityContent}
          scrollResetKey={`${workspace || 'none'}:${activeSessionId || 'current'}`} bottomPaddingClassName="pb-36"
          bottomPaddingPx={inputAreaHeight > 0 ? inputAreaHeight + 20 : undefined} contentClassName={contentClassName}
          collapseTraceGroups activeTraceDisplay="expanded" hasEarlierMessages={hasEarlierMessages} isLoadingEarlierMessages={isLoadingEarlierHistory}
          onLoadEarlierMessages={onLoadEarlierHistory} timelineAttachments={timelineAttachments} onCreateBranch={onCreateBranch}
          onOpenSubAgentSession={openSubAgentSession} onInsertIllustration={onInsertIllustration}
          activeSubAgentSessionKey={activeSubAgentSession?.parentSessionId === activeSessionId ? activeSubAgentSession.sessionKey : fallbackSubAgentSession?.sessionKey || ''}
          onApprovePlan={onApproveProposedPlan} onContinuePlan={continuePlanDiscussion} onExitPlanMode={onExitPlanMode}
          onResolveAsk={resolveAsk} activeRunId={runtimeProjection?.active_operation_id} afterContent={afterContent}
          afterContentKey={`${recoveryFailed}:${runtimeProjection?.phase || 'idle'}:${commandSubmitting}:${lastRuntimeFailure || ''}`}
        />
      </motion.div>
      <InputArea
        page={page} autoFocus={active && sessionDraft && chrome === 'workbench'} onSend={sendWithWritingSkill} attachmentsEnabled
        onStop={stopHandler}
        disabled={sessionTransitionPending} sendBlocked={persistedSettings.loading || sessionTransitionPending || recoveryFailed}
        generationActive={isStreaming} resumeAvailable={!isStreaming && Boolean(runtimeProjection?.pending_interruption_id?.trim())}
        queuedCommands={queuedCommands}
        activeOperationID={runtimeProjection?.active || runtimeProjection?.phase === 'suspended' ? runtimeProjection.active_operation_id : ''}
        queueActionPendingCommandID={queueActionPendingCommandID} onQueuedCommandSteer={onSteerQueuedCommand}
        onQueuedCommandDelete={onDeleteQueuedCommand} onQueuedCommandEdit={returnQueuedCommandToEditor}
        abortPending={abortPending} commandSubmitting={commandSubmitting} activeControlsDisabled={activeControlsDisabled}
        activeStopDisabled={activeControlsDisabled && !recoveryAbortAvailable} planMode={planMode} onTogglePlanMode={onPlanModeToggle}
        goal={conversationGoal.goal} goalPending={conversationGoal.saving} onGoalSubmit={submitGoal}
        onGoalPause={handleGoalPause} onGoalClear={handleGoalClear}
        draftKey={draftKey} persistDraft={Boolean(projectId && activeSessionId && !sessionDraft)}
        inputPrefill={inputPrefill} onInputPrefillConsumed={handleInputPrefillConsumed} referencedFiles={references} onReferenceRemove={onReferenceRemove}
        fileSuggestions={fileSuggestions} loreReferences={effectiveLoreReferences} loreReferenceLabels={loreReferenceLabels}
        onLoreReferenceAdd={onLoreReferenceAdd} onLoreReferenceRemove={onLoreReferenceRemove} loreSuggestions={effectiveLoreSuggestions}
        styleScenes={effectiveStyleScenes} onStyleSceneAdd={onStyleSceneAdd} onStyleSceneRemove={onStyleSceneRemove}
        styleSceneSuggestions={effectiveStyleSceneSuggestions} textSelections={textSelections} onTextSelectionRemove={onTextSelectionRemove}
        reviewFeedback={reviewFeedback} onReviewFeedbackOpen={onReviewFeedbackOpen} onReviewFeedbackRemove={onReviewFeedbackRemove}
        skills={skillCommands} quickPrompts={quickPrompts.commands}
        onContextAnalyze={sessionDraft ? undefined : handleContextAnalyzeAction}
        tokenUsageMessages={tokenUsageMessages} agentKey={generalAgent ? 'general' : 'ide'} workspace={workspace} conversationBinding={effectiveConversationBinding}
        composerSettingsControl={composerSettingsControl}
        onboardingAnchor="agent-input" floating onHeightChange={setInputAreaHeight} contentClassName={contentClassName}
      />
    </div>
  )

  return (
    <aside className={`nova-sidebar relative flex h-full min-h-0 flex-col overflow-hidden ${dockedChrome ? 'border-l border-[var(--nova-border)] bg-[var(--nova-surface)] shadow-[-14px_0_30px_-28px_rgba(0,0,0,0.64)]' : 'bg-[var(--nova-bg)]'}`}>
      {dockedChrome && (
        <div className="nova-writing-agent-toolbar flex h-9 shrink-0 items-center gap-1.5 border-b border-[var(--nova-border)] px-2 max-lg:h-11">
          <div className="flex h-7 shrink-0 items-center rounded-[var(--nova-radius)] bg-[var(--nova-surface-2)] p-0.5 max-lg:h-11 max-lg:p-0" role="group" aria-label={t('chat.sessionControls')}>
            <button type="button" onClick={() => setView('chat')} className={`flex h-6 items-center rounded-[6px] px-2 text-[11px] transition-colors ${view === 'chat' ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text-muted)]'}`}>{t('chat.view.chat')}</button>
            <span aria-hidden="true" className="mx-1 h-3.5 w-px bg-[var(--nova-border)]" />
            <SessionHistoryPopover sessions={sessions} activeSessionId={activeSessionId} active={view === 'sessions'} disabled={sessionControlsDisabled} onSwitch={onSwitchSession} onManage={() => setView('sessions')} />
            <button type="button" disabled={sessionControlsDisabled} onClick={() => void onCreateSession()} className="nova-nav-item flex size-6 shrink-0 items-center justify-center rounded-[6px] disabled:cursor-not-allowed disabled:opacity-45" aria-label={t('chat.newSession')}>
              <motion.span className="flex" animate={sessionTransitionPending ? { rotate: 90, scale: 0.78 } : { rotate: 0, scale: 1 }} transition={{ duration: sessionTransitionPending ? 0.1 : 0.16, ease: novaEase }}><Plus className="size-3.5" /></motion.span>
            </button>
          </div>
          <CustomAgentSelect
            projectId={projectId} runtimeKind={generalAgent ? 'general' : 'ide'} value={agentSelectionConfig.snapshot?.custom_agent_id ?? ''}
            disabled={sessionControlsDisabled || agentSelectionConfig.loading} size="sm"
            className="min-w-0 max-w-48 border-transparent bg-[var(--nova-surface-2)] py-0 *:data-[slot=select-value]:block *:data-[slot=select-value]:truncate"
            onValueChange={(id) => {
              if (id === undefined || id === (agentSelectionConfig.snapshot?.custom_agent_id ?? '')) return
              void Promise.resolve(onCreateSession(undefined, id)).catch((c) => toast.error(t('chat.sessionRail.createFailed'), { description: c instanceof Error ? c.message : String(c) }))
            }}
          />
          <div className="min-w-0 flex-1" />
          {onSessionRailVisibleChange && !sessionRailVisible && <SessionRailToggle visible={sessionRailVisible} onVisibleChange={onSessionRailVisibleChange} />}
        </div>
      )}

      {view === 'chat' ? (
        <>
          <div className="relative flex min-h-0 flex-1">
            {!fallbackSubAgentSession ? (
              <StablePortalSlot host={chatPaneHost} fallback={chatPane} wrapFallback={false} className="relative flex min-h-0 min-w-0 flex-1 flex-col" />
            ) : (
              <div className="absolute inset-0 z-30">
                <AgentSubAgentSessionPanel projectId={projectId} messages={messages} sessionKey={fallbackSubAgentSession.sessionKey} onClose={() => setFallbackSubAgentSession(null)} onResolveAsk={resolveAsk} />
              </div>
            )}
          </div>
          <ContextAnalysisDialog
            open={analysisState.open} loading={analysisState.loading} error={analysisState.error} analysis={analysisState.data}
            onOpenChange={(open) => setAnalysisState((s) => ({ ...s, open }))}
            onRemoveCompaction={onRemoveContextCompaction ? async () => { await onRemoveContextCompaction(); await handleAnalyzeContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE) } : undefined}
          />
        </>
      ) : (
        <SessionManagementPanel sessions={sessions} activeSessionId={activeSessionId} disabled={sessionControlsDisabled} onCreate={onCreateSession} onSwitch={onSwitchSession} onRename={onRenameSession} onDelete={onDeleteSession} onEnterChat={() => setView('chat')} />
      )}
      {view === 'chat' && chatPaneHost ? createPortal(chatPane, chatPaneHost, 'agent-chat-pane') : null}
      {quickPrompts.dialog}
    </aside>
  )
}

export const AgentPanel = memo(AgentPanelComponent)

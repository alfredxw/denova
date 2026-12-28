import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { BarChart3, ChevronDown, ChevronUp, ClipboardList, ImageIcon, List, Loader2, Paperclip, Pause, PenLine, ScrollText, Target, Trash2, X, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { AgentApprovalModeMenu } from '@/features/agent-approval/AgentApprovalModeMenu'
import { useAgentApprovalMode } from '@/features/agent-approval/AgentApprovalProvider'
import type { ConversationGoal } from '@/features/agent-goal/use-conversation-goal'
import type { VisibleAgentKey } from '@/features/agents/agent-registry'
import { ReviewFeedbackTray, reviewFeedbackCommentCount, type ReviewFeedbackBatch, type ReviewFeedbackComment, type ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import { ConversationConfigError } from '@/features/conversation-config/ConversationConfigError'
import { supportsRuntimeOperation, type ConversationConfigBinding } from '@/features/conversation-config/types'
import { useConversationConfig } from '@/features/conversation-config/use-conversation-config'
import type { AgentQuickPromptSettings } from '@/features/settings/types'
import { useIsMobile } from '@/hooks/useIsMobile'
import type { AgentRuntimeQueuedCommand, TextSelection } from '@/lib/api'
import type { AgentPageContext } from '@/lib/api-client/types'
import { cn } from '@/lib/utils'
import { workspaceFileName } from '@/lib/workspace-path'
import { AgentComposerControls } from './AgentComposerControls'
import { AgentComposerShell } from './AgentComposerShell'
import { AgentQueuedCommandList } from './AgentQueuedCommandList'
import { ComposerAttachmentTray, useComposerAttachments } from './ComposerAttachments'
import { ComposerMenuCheckboxItem, ComposerMenuItem, ComposerMenuShortcut } from './ComposerMenuRow'
import { FileReferencePicker, type FileReferencePickerHandle, type ReferencePickerItem } from './FileReferencePicker'
import { InputCommandMenu, useInputCommands, type BuiltinCommand, type CommandScope, type InputCommandOption, type SkillCommand } from './InputCommandMenu'
import { ModelProfileSwitcher } from './ModelProfileSwitcher'
import { TokenUsageDialog, type TokenUsageRecord } from './TokenUsagePanel'
import { ComposerTokenInput, type ComposerTokenInputHandle, type ComposerTokenSpec, type ComposerTrigger } from './composer-token-input'
import { useComposerDraft } from './use-composer-draft'

const MAX_TOKEN_USAGE_MENU_COUNT = 10

/** Host-owned page accessories for the shared composer; suggestions fill without submitting. */
export interface AgentPage {
  context: AgentPageContext
  label?: string
  icon?: LucideIcon
  referenceCount?: number
  suggestions?: { label: string; prompt: string }[]
  actions?: { id: string; label: string }[]
  onAction: (id: string) => void
}

export interface InputAreaSendOptions { attachments?: File[]; onSubmissionAccepted?: () => void }
export interface InputAreaPrefill { prompt: string; nonce: number; mode?: 'replace' | 'append' }

export function applyInputPrefill(current: string, prefill: InputAreaPrefill): string {
  return prefill.mode !== 'append' || !current.trim() ? prefill.prompt : `${current.trimEnd()}\n\n${prefill.prompt}`
}

interface InputAreaProps {
  page?: AgentPage; autoFocus?: boolean; onSend: (message: string, options?: InputAreaSendOptions) => boolean | void | Promise<boolean | void>
  onStop?: () => void; disabled: boolean; generationActive: boolean; resumeAvailable?: boolean
  queuedCommands?: AgentRuntimeQueuedCommand[]; activeOperationID?: string; queueActionPendingCommandID?: string
  onQueuedCommandSteer?: (item: AgentRuntimeQueuedCommand) => boolean | void | Promise<boolean | void>
  onQueuedCommandDelete?: (item: AgentRuntimeQueuedCommand) => boolean | void | Promise<boolean | void>
  onQueuedCommandEdit?: (item: AgentRuntimeQueuedCommand) => boolean | void | Promise<boolean | void>
  abortPending?: boolean; commandSubmitting?: boolean; activeControlsDisabled?: boolean; activeStopDisabled?: boolean
  sendBlocked?: boolean; planMode?: boolean; onTogglePlanMode?: () => void
  goal?: ConversationGoal | null; goalPending?: boolean
  onGoalSubmit?: (objective: string, options?: InputAreaSendOptions) => boolean | void | Promise<boolean | void>
  onGoalPause?: () => void | Promise<void>; onGoalClear?: () => void | Promise<void>
  draftKey?: string; persistDraft?: boolean; inputPrefill?: InputAreaPrefill | null; onInputPrefillConsumed?: () => void
  referencedFiles?: string[]; onReferenceRemove?: (path: string) => void; fileSuggestions?: string[]
  loreReferences?: string[]; loreReferenceLabels?: Record<string, string>; onLoreReferenceAdd?: (id: string) => void; onLoreReferenceRemove?: (id: string) => void; loreSuggestions?: ReferencePickerItem[]
  styleScenes?: string[]; onStyleSceneAdd?: (scene: string) => void; onStyleSceneRemove?: (scene: string) => void; styleSceneSuggestions?: string[]
  textSelections?: TextSelection[]; onTextSelectionRemove?: (index: number) => void
  reviewFeedback?: ReviewFeedbackBatch | null; onReviewFeedbackOpen?: (selection: ReviewFeedbackSelection, comment: ReviewFeedbackComment) => void; onReviewFeedbackRemove?: (selection: ReviewFeedbackSelection, commentID: string) => void
  skills?: SkillCommand[]; quickPrompts?: AgentQuickPromptSettings[]; commandsEnabled?: boolean; commandScope?: CommandScope; builtinCommands?: BuiltinCommand[]
  placeholder?: string; disabledPlaceholder?: string; onContextAnalyze?: (message: string) => void | Promise<void>; tokenUsageMessages?: TokenUsageRecord[]
  agentKey?: VisibleAgentKey; workspace?: string; conversationBinding?: ConversationConfigBinding; composerSettingsControl?: ReactNode
  attachmentsEnabled?: boolean; onboardingAnchor?: string; floating?: boolean; onHeightChange?: (height: number) => void; contentClassName?: string
}

function ComposerModeChip({ icon: Icon, label, ariaLabel, disabled, onClose }: { icon: LucideIcon; label: string; ariaLabel: string; disabled: boolean; onClose: () => void }) {
  return (
    <button type="button" disabled={disabled} onClick={onClose} aria-pressed aria-label={ariaLabel} className="group inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full bg-transparent px-2 text-sm text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-active)] hover:text-[var(--nova-text)] focus-visible:bg-[var(--nova-active)] focus-visible:text-[var(--nova-text)] active:bg-[var(--nova-active)] active:text-[var(--nova-text)] disabled:pointer-events-none disabled:opacity-45">
      <span className="relative size-3.5 shrink-0" aria-hidden="true">
        <Icon data-slot="composer-mode-icon" className="absolute inset-0 size-3.5 opacity-100 transition-opacity group-hover:opacity-0 group-focus-visible:opacity-0 group-active:opacity-0" />
        <X data-slot="composer-mode-close" className="absolute inset-0 size-3.5 opacity-0 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100 group-active:opacity-100" />
      </span>
      {label}
    </button>
  )
}

function AgentGoalCard({ goal, disabled = false, pending = false, onEdit, onPause, onClear }: {
  goal: ConversationGoal; disabled?: boolean; pending?: boolean; onEdit: () => void; onPause: () => void | Promise<void>; onClear: () => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [collapsed, setCollapsed] = useState(false)
  const [, setClock] = useState(0)
  useEffect(() => {
    if (goal.status !== 'active') return
    const timer = window.setInterval(() => setClock((v) => v + 1), 1000)
    return () => window.clearInterval(timer)
  }, [goal.status])
  const ms = (goal.active_duration_millis || 0) + (goal.status === 'active' && goal.active_since ? Math.max(0, Date.now() - new Date(goal.active_since).getTime()) : 0)
  const secs = Math.floor(ms / 1000), mins = Math.floor(secs / 60)
  const elapsed = secs < 60 ? `${secs}s` : mins < 60 ? `${mins}m` : `${Math.floor(mins / 60)}h ${mins % 60}m`
  const controlsDisabled = disabled || pending
  const iconBtn = 'h-8 w-8 rounded-[9px] text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
  return (
    <section className="pointer-events-auto mb-2 rounded-[16px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 shadow-[0_10px_28px_-24px_rgba(0,0,0,0.78)]" aria-label={t('chat.goal.cardLabel')}>
      <div className="flex min-w-0 items-center gap-2">
        <Target className="h-4 w-4 shrink-0 text-[var(--nova-text-faint)]" aria-hidden="true" />
        <span className="truncate text-sm font-medium text-[var(--nova-text)]">{t(`chat.goal.status.${goal.status}`)}</span>
        <span className="shrink-0 text-sm text-[var(--nova-text-faint)]">{elapsed}</span>
        <div className="ml-auto flex shrink-0 items-center gap-0.5">
          <Button type="button" variant="ghost" size="icon-sm" disabled={controlsDisabled} onClick={onEdit} className={iconBtn} aria-label={t('chat.goal.edit')}><PenLine /></Button>
          {goal.status === 'active' && <Button type="button" variant="ghost" size="icon-sm" disabled={controlsDisabled} onClick={() => void onPause()} className={iconBtn} aria-label={t('chat.goal.pause')}>{pending ? <Loader2 className="animate-spin" /> : <Pause />}</Button>}
          <Button type="button" variant="ghost" size="icon-sm" disabled={controlsDisabled} onClick={() => void onClear()} className="h-8 w-8 rounded-[9px] text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" aria-label={t('chat.goal.clear')}><Trash2 /></Button>
          <Button type="button" variant="ghost" size="icon-sm" onClick={() => setCollapsed((v) => !v)} className={iconBtn} aria-label={t(collapsed ? 'chat.goal.expand' : 'chat.goal.collapse')}>{collapsed ? <ChevronDown /> : <ChevronUp />}</Button>
        </div>
      </div>
      {!collapsed && (
        <div className="mt-1 text-sm leading-5 text-[var(--nova-text-muted)]">
          <div className="line-clamp-3 whitespace-pre-wrap">{goal.objective}</div>
          {goal.report && <div className="mt-1 line-clamp-2 text-xs text-[var(--nova-text-faint)]">{goal.report}</div>}
        </div>
      )}
    </section>
  )
}

export const InputArea = memo(function InputArea({
  page, autoFocus = false, onSend, onStop, disabled, generationActive, resumeAvailable = false,
  queuedCommands = [], activeOperationID = '', queueActionPendingCommandID = '',
  onQueuedCommandSteer, onQueuedCommandDelete, onQueuedCommandEdit, abortPending = false,
  commandSubmitting = false, activeControlsDisabled = false, activeStopDisabled,
  sendBlocked: configuredSendBlocked = false, planMode: configuredPlanMode = false,
  onTogglePlanMode: configuredOnTogglePlanMode, goal: configuredGoal, goalPending = false,
  onGoalSubmit: configuredOnGoalSubmit, onGoalPause, onGoalClear, draftKey, persistDraft = false,
  inputPrefill, onInputPrefillConsumed, referencedFiles = [], onReferenceRemove,
  fileSuggestions = [], loreReferences = [], loreReferenceLabels = {}, onLoreReferenceAdd,
  onLoreReferenceRemove, loreSuggestions = [], styleScenes = [], onStyleSceneAdd,
  onStyleSceneRemove, styleSceneSuggestions = [], textSelections = [], onTextSelectionRemove,
  reviewFeedback, onReviewFeedbackOpen, onReviewFeedbackRemove, skills = [], quickPrompts = [],
  commandsEnabled = true, commandScope = 'all', builtinCommands, placeholder, disabledPlaceholder,
  onContextAnalyze: configuredOnContextAnalyze, tokenUsageMessages = [], agentKey, workspace,
  conversationBinding, composerSettingsControl, attachmentsEnabled = false, onboardingAnchor,
  floating = false, onHeightChange, contentClassName,
}: InputAreaProps) {
  const { t } = useTranslation()
  const defaultApproval = useAgentApprovalMode()
  const conversationConfig = useConversationConfig(conversationBinding)
  const externalEngine = Boolean(conversationConfig.snapshot?.runtime && conversationConfig.snapshot.runtime.kind !== 'native')
  const planMode = externalEngine ? false : configuredPlanMode
  const onTogglePlanMode = externalEngine ? undefined : configuredOnTogglePlanMode
  useEffect(() => { if (externalEngine && configuredPlanMode) configuredOnTogglePlanMode?.() }, [externalEngine, configuredPlanMode, configuredOnTogglePlanMode])

  const supportsGoal = supportsRuntimeOperation(conversationConfig.snapshot, 'goal')
  const onGoalSubmit = supportsGoal ? configuredOnGoalSubmit : undefined
  const goal = supportsGoal ? configuredGoal : undefined
  const onContextAnalyze = externalEngine ? undefined : configuredOnContextAnalyze
  const sendBlocked = configuredSendBlocked || (!supportsRuntimeOperation(conversationConfig.snapshot, 'queue') && generationActive)
  const approvalReady = conversationBinding ? conversationConfig.initialized && !conversationConfig.saving : defaultApproval.initialized && !defaultApproval.saving
  const isMobile = useIsMobile()
  const draft = useComposerDraft(draftKey, persistDraft)
  const { text: value, setText: setValue } = draft
  const [tokenUsageOpen, setTokenUsageOpen] = useState(false)
  const [actionsOpen, setActionsOpen] = useState(false)
  const [referenceQuery, setReferenceQuery] = useState<string | null>(null)
  const [styleSceneQuery, setStyleSceneQuery] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const [goalMode, setGoalMode] = useState(false)
  const inputRef = useRef<ComposerTokenInputHandle>(null)
  const referencePickerRef = useRef<FileReferencePickerHandle>(null)
  const stylePickerRef = useRef<FileReferencePickerHandle>(null)
  const rootRef = useRef<HTMLDivElement>(null)
  const submittingRef = useRef<symbol | null>(null)
  const attachments = useComposerAttachments(attachmentsEnabled && !disabled, draftKey ? `chat:${draftKey}` : undefined)
  const effectiveCommandScope: CommandScope = commandsEnabled ? commandScope : 'none'
  const defaultPlaceholder = (skills.length > 0 || quickPrompts.some((p) => p.enabled)) && effectiveCommandScope !== 'none' ? t('chat.input.placeholderWithSkills') : t('chat.input.placeholder')
  const {
    filteredCommands, filteredBuiltinCommands, filteredQuickPromptCommands, filteredSkillCommands,
    showCommands, setShowCommands, setCommandQuery, activeCommandIndex, setActiveCommandIndex,
  } = useInputCommands({ scope: effectiveCommandScope, builtinCommands, skills, quickPrompts, goalEnabled: Boolean(onGoalSubmit), draftKey })

  const clearPopups = useCallback(() => {
    setShowCommands(false); setCommandQuery(null); setActiveCommandIndex(0); setReferenceQuery(null); setStyleSceneQuery(null)
  }, [setActiveCommandIndex, setCommandQuery, setShowCommands])

  const hasReviewFeedback = Boolean(reviewFeedback && reviewFeedbackCommentCount(reviewFeedback) > 0)
  const canResume = resumeAvailable && !goalMode
  const hasReferences = textSelections.length > 0 || hasReviewFeedback || attachments.items.length > 0
  const knownSkillNames = useMemo(() => skills.map((s) => s.name), [skills])
  const knownFileTokens = useMemo(() => Array.from(new Set([...fileSuggestions, ...referencedFiles])), [fileSuggestions, referencedFiles])
  const knownLoreTokens = useMemo(() => {
    const byID = new Map(loreSuggestions.map((i) => [i.value, i.label]))
    for (const id of loreReferences) byID.set(id, loreReferenceLabels[id] || byID.get(id) || id)
    return Array.from(byID.entries()).map(([id, label]) => ({ id, label }))
  }, [loreReferenceLabels, loreReferences, loreSuggestions])
  const referencePickerItems = useMemo<ReferencePickerItem[]>(() => [
    ...loreSuggestions.map((item) => ({ ...item, kind: 'lore' as const })),
    ...fileSuggestions.map((path) => { const label = workspaceFileName(path); return { value: path, label, description: label === path ? undefined : path, kind: 'file' as const } }),
  ], [fileSuggestions, loreSuggestions])
  const externalTokens = useMemo<ComposerTokenSpec[]>(() => [
    ...referencedFiles.map((path) => ({ kind: 'file' as const, value: path, label: workspaceFileName(path) })),
    ...loreReferences.map((id) => ({ kind: 'lore' as const, value: id, label: loreReferenceLabels[id] || knownLoreTokens.find((i) => i.id === id)?.label || id })),
    ...styleScenes.map((scene) => ({ kind: 'style' as const, value: scene, label: scene })),
  ], [knownLoreTokens, loreReferenceLabels, loreReferences, referencedFiles, styleScenes])
  const tokenUsageCount = useMemo(
    () => Math.min(MAX_TOKEN_USAGE_MENU_COUNT, tokenUsageMessages.filter((m) => (!m.role || m.role === 'token_usage') && (Number(m.model_calls || 0) > 0 || Number(m.total_tokens || 0) > 0)).length),
    [tokenUsageMessages],
  )

  useEffect(() => { setReferenceQuery(null); setStyleSceneQuery(null); setGoalMode(false); submittingRef.current = null; setSubmitting(false) }, [draftKey])
  useEffect(() => { if (planMode) setGoalMode(false) }, [planMode])
  useEffect(() => {
    if (!autoFocus || isMobile || disabled) return
    const frame = window.requestAnimationFrame(() => inputRef.current?.focus())
    return () => window.cancelAnimationFrame(frame)
  }, [autoFocus, disabled, isMobile])
  useEffect(() => {
    if (!inputPrefill) return
    setValue((current) => applyInputPrefill(current, inputPrefill))
    clearPopups()
    window.requestAnimationFrame(() => inputRef.current?.focus())
    onInputPrefillConsumed?.()
  }, [clearPopups, inputPrefill, onInputPrefillConsumed, setValue])

  const syncHeight = useCallback(() => { if (rootRef.current) onHeightChange?.(Math.ceil(rootRef.current.getBoundingClientRect().height)) }, [onHeightChange])
  useLayoutEffect(syncHeight, [value, hasReferences, showCommands, referenceQuery, styleSceneQuery, externalTokens, attachments.items.length, syncHeight])
  useEffect(() => {
    if (!onHeightChange) return
    const el = rootRef.current
    if (!el || typeof ResizeObserver === 'undefined') { syncHeight(); return }
    const observer = new ResizeObserver(syncHeight)
    observer.observe(el)
    return () => observer.disconnect()
  }, [onHeightChange, syncHeight])

  const handleTriggerChange = (trigger: ComposerTrigger | null) => {
    const slash = effectiveCommandScope !== 'none' && trigger?.kind === 'slash'
    setCommandQuery(slash ? trigger.query : null); setShowCommands(slash); setActiveCommandIndex(0)
    setReferenceQuery(trigger?.kind === 'reference' ? trigger.query : null)
    setStyleSceneQuery(trigger?.kind === 'style' ? trigger.query : null)
  }

  const setGoalModeExclusive = (next: boolean) => { setGoalMode(next); if (next && planMode) onTogglePlanMode?.() }
  const togglePlanModeExclusive = () => { if (!planMode) setGoalMode(false); onTogglePlanMode?.() }

  const selectCommand = (command: InputCommandOption) => {
    if (command.source === 'quick-prompt') inputRef.current?.replaceActiveTriggerText(command.prompt)
    else if (command.cmd === '/goal' && onGoalSubmit) { inputRef.current?.replaceActiveTriggerText(''); setGoalModeExclusive(true) }
    else if (command.source === 'skill') { const name = command.cmd.replace(/^\//, ''); inputRef.current?.replaceActiveTriggerWithToken({ kind: 'skill', value: name, label: name }) }
    else inputRef.current?.replaceActiveTriggerText(`${command.cmd} `)
    setShowCommands(false); setCommandQuery(null); setActiveCommandIndex(0); inputRef.current?.focus()
  }

  const handleSend = async () => {
    const trimmed = value.trim()
    if ((!trimmed && !hasReviewFeedback && !attachments.files.length && !canResume) || disabled || sendBlocked || !approvalReady || submittingRef.current) return
    const submittedAttachments = attachments.files
    const submission = Symbol()
    submittingRef.current = submission; setSubmitting(true)
    let accepted = false
    const unlock = () => { if (submittingRef.current === submission) { submittingRef.current = null; setSubmitting(false) } }
    const onSubmissionAccepted = () => {
      if (accepted) return
      accepted = true; draft.accept()
      if (submittingRef.current === submission) { if (goalMode) setGoalMode(false); clearPopups() }
      unlock()
    }
    attachments.clear()
    try {
      const result = await (goalMode && onGoalSubmit ? onGoalSubmit : onSend)(trimmed, { attachments: submittedAttachments.length ? submittedAttachments : undefined, onSubmissionAccepted })
      if (result !== false) onSubmissionAccepted()
    } catch { /* displayed by owning conversation */ } finally {
      if (!accepted && submittingRef.current === submission) attachments.addFiles(submittedAttachments)
      unlock()
    }
  }

  const handleKeyDown = (e: KeyboardEvent) => {
    const isMod = e.metaKey || e.ctrlKey
    const canPickCommand = effectiveCommandScope !== 'none' && showCommands && filteredCommands.length > 0
    const activePicker = referenceQuery !== null ? referencePickerRef.current : styleSceneQuery !== null ? stylePickerRef.current : null
    if (e.key === 'Tab' && e.shiftKey && onTogglePlanMode && !disabled) { e.preventDefault(); togglePlanModeExclusive(); return true }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const dir = e.key === 'ArrowDown' ? 1 : -1
      if (canPickCommand) { e.preventDefault(); setActiveCommandIndex((c) => (c + dir + filteredCommands.length) % filteredCommands.length); return true }
      if (activePicker?.moveActive(dir)) { e.preventDefault(); return true }
    }
    if (e.key === 'Enter' && !e.shiftKey && (!isMobile || isMod)) {
      if (e.isComposing || e.keyCode === 229) return false
      e.preventDefault()
      if (canPickCommand) { selectCommand(filteredCommands[activeCommandIndex] ?? filteredCommands[0]); return true }
      if (activePicker?.selectActive()) return true
      void handleSend(); return true
    }
    if (e.key === 'Tab' && !e.shiftKey) {
      if (canPickCommand) { e.preventDefault(); selectCommand(filteredCommands[activeCommandIndex] ?? filteredCommands[0]); return true }
      if (activePicker?.selectActive()) return true
    }
    if (e.key === 'Escape') { clearPopups(); return true }
    if (isMod && e.key === 'a') { e.stopPropagation(); inputRef.current?.select(); return true }
    if (isMod && e.key === 'Backspace') { e.preventDefault(); inputRef.current?.deleteToLineStart(); return true }
    if (isMod && e.shiftKey && e.key.toLowerCase() === 'k') { e.preventDefault(); inputRef.current?.deleteCurrentLine(); return true }
    if (isMod && e.key.toLowerCase() === 'd') { e.preventDefault(); inputRef.current?.selectCurrentWord(); return true }
    return false
  }

  const PageIcon = page?.icon ?? ImageIcon
  const hasSendableContent = Boolean(value.trim() || hasReviewFeedback || attachments.files.length)

  return (
    <div ref={rootRef} {...attachments.dropProps} data-onboarding-anchor={onboardingAnchor} className={cn(floating ? 'nova-chat-input-area nova-chat-input-area-floating' : 'nova-chat-input-area relative border-t border-[var(--nova-border)] p-3', floating && contentClassName && 'nova-chat-input-area-content-aligned')}>
      <div className={cn('relative', contentClassName, contentClassName && 'px-6')}>
        <InputCommandMenu open={showCommands && filteredCommands.length > 0} skillsOnly={effectiveCommandScope === 'skills'} builtinCommands={filteredBuiltinCommands} skillCommands={filteredSkillCommands} quickPromptCommands={filteredQuickPromptCommands} activeIndex={activeCommandIndex} onActiveIndexChange={setActiveCommandIndex} onSelect={selectCommand} />
        <FileReferencePicker ref={referencePickerRef} open={referenceQuery !== null && referencePickerItems.length > 0} query={referenceQuery || ''} items={referencePickerItems} onSelect={(item) => {
          inputRef.current?.replaceActiveTriggerWithToken({ kind: item.kind === 'lore' ? 'lore' : 'file', value: item.value, label: item.label })
          if (item.kind === 'lore') onLoreReferenceAdd?.(item.value)
          setReferenceQuery(null); inputRef.current?.focus()
        }} />
        <FileReferencePicker ref={stylePickerRef} open={styleSceneQuery !== null && styleSceneSuggestions.length > 0} query={styleSceneQuery || ''} items={styleSceneSuggestions} onSelect={({ value: scene }) => {
          inputRef.current?.replaceActiveTriggerWithToken({ kind: 'style', value: scene, label: scene })
          onStyleSceneAdd?.(scene); setStyleSceneQuery(null); inputRef.current?.focus()
        }} trigger="#" placeholder={t('chat.styleReference.placeholder')} emptyText={t('chat.styleReference.empty')} heading={t('chat.styleReference.heading')} />

        {page && (
          <div className="pointer-events-auto mb-2 flex min-w-0 flex-col gap-2" data-agent-page={page.context.page_id}>
            {page.label && <Badge variant="secondary" className="max-w-full self-start"><PageIcon /><span className="truncate">{page.label}</span></Badge>}
            <div className="flex flex-wrap gap-1">
              {page.actions?.map((a) => <Button key={a.id} type="button" size="xs" variant="outline" onClick={() => page.onAction(a.id)}><Paperclip />{a.label}{page.referenceCount ? ` ${page.referenceCount}` : ''}</Button>)}
              {page.suggestions?.map((s) => <Button key={s.label} type="button" size="xs" variant="ghost" onClick={() => { setValue(s.prompt); inputRef.current?.focus() }}>{s.label}</Button>)}
            </div>
          </div>
        )}
        <AgentQueuedCommandList items={queuedCommands} pendingCommandID={queueActionPendingCommandID} disabled={disabled || abortPending || commandSubmitting} activeOperationID={activeOperationID} steerDisabled={activeControlsDisabled} onSteer={onQueuedCommandSteer} onDelete={onQueuedCommandDelete} onEdit={onQueuedCommandEdit} />
        {goal && onGoalPause && onGoalClear && <AgentGoalCard goal={goal} pending={goalPending} disabled={disabled || activeControlsDisabled} onEdit={() => { setValue(goal.objective); setGoalModeExclusive(true); window.requestAnimationFrame(() => inputRef.current?.focus()) }} onPause={onGoalPause} onClear={onGoalClear} />}

        <ConversationConfigError controller={conversationConfig} agentKey={agentKey} />
        <AgentComposerShell
          draftStatus={draft.status}
          references={hasReferences ? (
            <>
              <ComposerAttachmentTray items={attachments.items} onRemove={attachments.remove} />
              {reviewFeedback && onReviewFeedbackRemove && <ReviewFeedbackTray feedback={reviewFeedback} onOpen={onReviewFeedbackOpen} onRemove={onReviewFeedbackRemove} />}
              {textSelections.length > 0 && (
                <div className="mb-2 flex flex-wrap gap-1.5">
                  {textSelections.map((sel, idx) => (
                    <span key={idx} className="inline-flex max-w-full items-center gap-1 rounded-md bg-[var(--nova-success-bg)] px-2 py-0.5 text-xs text-[var(--nova-success)]">
                      <span className="truncate">{sel.fileName}:L{sel.startLine}{sel.endLine !== sel.startLine && `-L${sel.endLine}`} <span className="text-[var(--nova-success-muted)]">{sel.content.length > 30 ? `${sel.content.slice(0, 30)}…` : sel.content}</span></span>
                      {onTextSelectionRemove && <button type="button" className="rounded text-[var(--nova-success-muted)] hover:text-[var(--nova-text)]" onClick={() => onTextSelectionRemove(idx)}>×</button>}
                    </span>
                  ))}
                </div>
              )}
            </>
          ) : undefined}
          input={(
            <ComposerTokenInput
              ref={inputRef} value={value} onChange={setValue} onTriggerChange={handleTriggerChange}
              onTokenRemove={(token) => {
                if (token.kind === 'file' && referencedFiles.includes(token.value)) onReferenceRemove?.(token.value)
                if (token.kind === 'lore' && loreReferences.includes(token.value)) onLoreReferenceRemove?.(token.value)
                if (token.kind === 'style' && styleScenes.includes(token.value)) onStyleSceneRemove?.(token.value)
              }}
              onEditorKeyDown={handleKeyDown} knownSkills={knownSkillNames} knownFiles={knownFileTokens} knownLore={knownLoreTokens}
              knownStyleScenes={styleSceneSuggestions} externalTokens={externalTokens}
              placeholder={disabled ? (disabledPlaceholder ?? t('chat.input.disabledPlaceholder')) : goalMode ? t('chat.goal.placeholder') : (placeholder ?? defaultPlaceholder)}
              disabled={disabled} rows={1} minRows={1} maxRows={isMobile ? 5 : 10} multilineMode="always" enterKeyHint={isMobile ? 'enter' : 'send'}
              className="nova-agent-composer-textarea nova-agent-token-input min-h-[42px] resize-none border-0 bg-transparent px-1 py-[9px] text-sm leading-6 text-[var(--nova-text)] shadow-none placeholder:text-[var(--nova-text-faint)] focus-visible:border-transparent focus-visible:ring-0 disabled:opacity-50"
            />
          )}
          toolbarStart={(
            <>
              <DropdownMenu open={actionsOpen} onOpenChange={setActionsOpen}>
                <DropdownMenuTrigger asChild>
                  <Button type="button" size="icon-sm" className="nova-agent-composer-icon h-8 w-8 shrink-0 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-45" disabled={!attachmentsEnabled && !onGoalSubmit && !onTogglePlanMode && !composerSettingsControl && !onContextAnalyze && !tokenUsageMessages.length} aria-label={t('chat.input.actions')}>
                    <List className="h-3.5 w-3.5" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="start" side="top" className="w-80 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[var(--nova-text)]">
                  {generationActive && (<><div role="note" className="px-2 py-1.5 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('chat.input.changesApplyNextTurn')}</div><DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" /></>)}
                  {(attachmentsEnabled || onGoalSubmit || onTogglePlanMode) && (
                    <DropdownMenuGroup>
                      {attachmentsEnabled && <ComposerMenuItem icon={Paperclip} label={t('chat.attachment.add')} disabled={disabled} onSelect={attachments.openPicker} />}
                      {onGoalSubmit && <ComposerMenuCheckboxItem icon={Target} label={t('chat.goal.short')} checked={goalMode} disabled={disabled} onCheckedChange={(c) => setGoalModeExclusive(c === true)} />}
                      {onTogglePlanMode && <ComposerMenuCheckboxItem icon={ClipboardList} label={t('chat.plan.short')} detail={<ComposerMenuShortcut>Shift+Tab</ComposerMenuShortcut>} checked={planMode} disabled={disabled} onCheckedChange={togglePlanModeExclusive} />}
                    </DropdownMenuGroup>
                  )}
                  {composerSettingsControl}
                  <DropdownMenuGroup>
                    <ComposerMenuItem icon={BarChart3} label={t('chat.tokenUsage.action')} detail={t('chat.tokenUsage.subtitle', { count: tokenUsageCount })} detailTone="faint" onSelect={() => setTokenUsageOpen(true)} />
                    {!externalEngine && <ComposerMenuItem icon={ScrollText} label={t('chat.contextAnalysis.action')} disabled={disabled || generationActive || !onContextAnalyze} onSelect={() => { if (!disabled) void onContextAnalyze?.(value) }} />}
                  </DropdownMenuGroup>
                </DropdownMenuContent>
              </DropdownMenu>
              <AgentApprovalModeMenu runActive={generationActive} conversationConfig={conversationBinding ? conversationConfig : undefined} />
              {planMode && onTogglePlanMode
                ? <ComposerModeChip icon={ClipboardList} label={t('chat.plan.short')} ariaLabel={t('chat.plan.exit')} disabled={disabled} onClose={() => { togglePlanModeExclusive(); window.requestAnimationFrame(() => inputRef.current?.focus()) }} />
                : goalMode && onGoalSubmit
                  ? <ComposerModeChip icon={Target} label={t('chat.goal.short')} ariaLabel={t('chat.goal.exitMode')} disabled={disabled} onClose={() => { setGoalMode(false); window.requestAnimationFrame(() => inputRef.current?.focus()) }} />
                  : null}
              <TokenUsageDialog projectId={conversationBinding?.project_id} open={tokenUsageOpen} messages={tokenUsageMessages} onOpenChange={setTokenUsageOpen} />
              {attachments.input}
            </>
          )}
          toolbarEnd={<ModelProfileSwitcher agentKey={agentKey} workspace={workspace} conversationConfig={conversationBinding ? conversationConfig : undefined} disabled={disabled} runActive={generationActive} />}
          submitControl={(
            <AgentComposerControls
              generationActive={generationActive} hasSendableContent={hasSendableContent} resumeAvailable={canResume} onStop={onStop} onSend={handleSend}
              sendDisabled={sendBlocked || !approvalReady || submitting || (!hasSendableContent && !canResume)}
              disabled={disabled} abortPending={abortPending} actionPending={commandSubmitting} activeControlsDisabled={activeControlsDisabled} stopDisabled={activeStopDisabled}
            />
          )}
        />
      </div>
    </div>
  )
})

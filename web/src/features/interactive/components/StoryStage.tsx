import { memo, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { Archive, BarChart3, BookOpen, ChevronDown, Compass, Eye, EyeOff, List, Maximize2, Paperclip, Pencil, RefreshCw, ScrollText, SlidersHorizontal, Sparkles, Square, X } from 'lucide-react'
import { motion, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { AgentComposerControls } from '@/components/Chat/AgentComposerControls'
import { AgentComposerShell } from '@/components/Chat/AgentComposerShell'
import { AgentQueuedCommandList } from '@/components/Chat/AgentQueuedCommandList'
import { AgentSubAgentSessionPanel } from '@/components/Chat/AgentSubAgentSessionPanel'
import { AgentTaskControls } from '@/components/Chat/AgentTaskControls'
import { ComposerAttachmentTray, useComposerAttachments } from '@/components/Chat/ComposerAttachments'
import { ComposerMenuItem } from '@/components/Chat/ComposerMenuRow'
import { ComposerTokenInput, type ComposerTokenInputHandle, type ComposerTokenSpec, type ComposerTrigger } from '@/components/Chat/composer-token-input'
import { CONTEXT_ANALYSIS_SIMULATED_MESSAGE, ContextAnalysisDialog } from '@/components/Chat/ContextAnalysisDialog'
import { FileReferencePicker, type FileReferencePickerHandle } from '@/components/Chat/FileReferencePicker'
import { ImageGenerationSettingsMenu } from '@/components/Chat/ImageGenerationSettingsMenu'
import { InputCommandMenu, type IndexedInputCommandOption } from '@/components/Chat/InputCommandMenu'
import { MessageList, type TurnScrollRequest } from '@/components/Chat/MessageList'
import { ModelProfileSwitcher } from '@/components/Chat/ModelProfileSwitcher'
import { TokenUsageDialog } from '@/components/Chat/TokenUsagePanel'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import { useComposerDraft } from '@/components/Chat/use-composer-draft'
import { LoadingState } from '@/components/common/LoadingState'
import { MobileWorkspaceHeader } from '@/components/layout/mobile-workspace-header'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { ThemeOverrideContext } from '@/components/ui/theme-override'
import { AgentApprovalModeMenu } from '@/features/agent-approval/AgentApprovalModeMenu'
import { ConversationConfigError } from '@/features/conversation-config/ConversationConfigError'
import { supportsRuntimeOperation, type ConversationConfigBinding, type ConversationConfigChanges } from '@/features/conversation-config/types'
import { useConversationConfig } from '@/features/conversation-config/use-conversation-config'
import { createLoreEntityMatcher, LoreLensContext } from '@/features/lore/lore-entity-matcher'
import { useLoreLensPreferences } from '@/features/lore/lore-lens-preferences'
import { LoreLensOverlay } from '@/features/lore/LoreLensOverlay'
import { novaEase } from '@/features/motion/motion-tokens'
import { useGameStories } from '@/features/platform/game-story-context'
import { GameStorySetup } from '@/features/platform/GameStorySetup'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { SpeechPlayback } from '@/features/speech/SpeechPlayback'
import { useIsMobile } from '@/hooks/useIsMobile'
import { useSkillCommands } from '@/hooks/useSkillCommands'
import { agentSubAgentSessionKey, agentViewAskID, agentViewAskInteraction, agentViewContent, type AgentMessageView } from '@/lib/agent-message-view'
import { agentMessageDisplayText, createAgentDataMessage } from '@/lib/agent-ui-message'
import type { ContextAnalysis, LoreItem } from '@/lib/api'
import { analyzeInteractiveContext, getActiveInteractiveChat, getInteractiveHistoryPage, removeInteractiveContextCompaction, resolveInteractiveAsk, switchInteractiveTurnVersion, updateInteractiveTurnNarrative } from '../api'
import { buildStoryStageCommandMenu, normalizeStoryImageSettings, sanitizeStoredNarrative, uniqueStrings, visibleStoryPresentation, type BookOpeningPreset, type StoryCreateInput, type StoryStageCommandItem } from '../story-helpers'
import { emptyStoryStageRun, useInteractiveStore } from '../stores/interactive-store'
import type { GamePlanningTemplate, ImagePreset, InteractiveTurnPersistedEvent, Snapshot, StorySummary, Teller } from '../types'
import { useStorySpeech } from '../use-story-speech'
import { branchCreationSourceFromMessage, branchCreationSourceFromTurn, type BranchCreationSource } from './branching/CreateBranchDialog'
import { EditInteractiveReplyDialog } from './EditInteractiveReplyDialog'
import { NewStorySetupPanel } from './NewStorySetupPanel'
import { StoryPicker } from './StoryPicker'
import { TurnNavigator } from './TurnNavigator'
import { useStoryHistoryWindow } from './story-stage/story-history-window'
import { useLiveTurnIdentity } from './story-stage/story-stage-timeline-consumer'
import { StoryAmbientPlayback, StoryStageArtwork } from './story-stage/StoryStageArtwork'
import { useStagePreferences } from './story-stage/use-stage-preferences'
import { useStoryStageMessages } from './story-stage/use-story-stage-messages'
import { parseInlineStyleScenes, useStoryStageRuntime } from './story-stage/use-story-stage-runtime'
import { actorFieldEntries, actorName, actorTemplate, buildStoryStateModel, humanizeStateKey } from './story-state/model'
import { DEFAULT_STORY_STATE_DISPLAY, StateDetailsDialog, StoryStateLedger, type StoryStateDisplayPreference } from './story-state/StoryStateLedger'

const EMPTY_STAGE_RUN = emptyStoryStageRun(), EMPTY_SCENES: string[] = []
const StableMessageList = memo(MessageList)
const INPUT_TEXT_STYLE: CSSProperties = { fontSize: 'min(var(--nova-reading-font-size, 18px), 16px)', lineHeight: 1.35, fontFamily: 'var(--nova-reading-font-family)' }
const noop = () => undefined
const errorMessage = (content: string) => createAgentDataMessage({ type: 'agent-error', data: { role: 'error', content } })
const toCommandOptions = (items: Array<{ command: StoryStageCommandItem; index: number }>, source: 'builtin' | 'skill'): IndexedInputCommandOption[] =>
  items.map(({ command, index }) => ({ index, command: { cmd: `/${command.name}`, description: command.description || command.name, hint: command.hint, icon: source === 'builtin' ? Archive : Sparkles, source } }))

export function StoryStage({
  active = true, projectId, workspace, styleSceneSuggestions = [], stories = [], story, tellers = [],
  planningTemplates = [], imagePresets = [], storyId, branchId, snapshot, snapshotLoading = false,
  loreItems = [], bookOpeningPresets = [], directorPanelVisible = true,
  stateDisplayPreference = DEFAULT_STORY_STATE_DISPLAY, onStorySelect = noop, onStoryCreate = noop,
  onStorySetupUpdate = noop, onStoryDelete = noop, onStoryRename, onRequestLoreInit, onOpenDirectorConfig,
  onToggleDirectorPanel, onRequestCreateBranch, onStateDisplayPreferenceChange = noop, onTurnPersisted = noop, onDone,
}: {
  active?: boolean; projectId: string; workspace?: string; styleSceneSuggestions?: string[]; stories?: StorySummary[]
  story?: StorySummary; tellers?: Teller[]; planningTemplates?: GamePlanningTemplate[]; imagePresets?: ImagePreset[]
  storyId: string; branchId: string; snapshot: Snapshot | null; snapshotLoading?: boolean; loreEmpty?: boolean
  loreItems?: LoreItem[]; bookOpeningPresets?: BookOpeningPreset[]; directorPanelVisible?: boolean
  stateDisplayPreference?: StoryStateDisplayPreference; onStorySelect?: (storyId: string) => void
  onStoryCreate?: (input: StoryCreateInput) => StorySummary | void | Promise<StorySummary | void>
  onStorySetupUpdate?: (input: StoryCreateInput) => void | Promise<void>
  onStoryDelete?: (storyIds: string[]) => void | Promise<void>; onStoryRename?: (storyId: string, title: string) => void | Promise<void>
  onRequestLoreInit?: () => void; onOpenDirectorConfig?: () => void; onToggleDirectorPanel?: () => void
  onRequestCreateBranch?: (source: BranchCreationSource) => void; onStateDisplayPreferenceChange?: (value: StoryStateDisplayPreference) => void
  onTurnPersisted?: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  onDone: (options?: { silent?: boolean; includeBranches?: boolean }) => void | Promise<Snapshot | void>
}) {
  const navigation = useToolNavigation(), { t } = useTranslation(), gameStories = useGameStories()
  const [localCreating, setLocalCreating] = useState(false)
  const creatingStory = gameStories?.creating ?? localCreating, setCreatingStory = gameStories?.setCreating ?? setLocalCreating
  const imageConfigured = useImageModelConfigured(projectId), isMobile = useIsMobile(), choicesId = useId(), reducedMotion = useReducedMotionConfig()
  const choicesTransition = { type: 'tween' as const, duration: reducedMotion ? 0 : 0.2, ease: novaEase }

  const resolvedBranchId = branchId || snapshot?.branch_id || 'main'
  const convBinding = useMemo<ConversationConfigBinding | undefined>(() => (storyId ? { mode: 'interactive', project_id: projectId, story_id: storyId, branch_id: resolvedBranchId } : undefined), [projectId, resolvedBranchId, storyId])
  const setupBinding = useMemo<ConversationConfigBinding | undefined>(() => (creatingStory ? { mode: 'interactive', project_id: projectId } : convBinding), [convBinding, creatingStory, projectId])
  const conversationConfig = useConversationConfig(setupBinding)
  const approvalReady = conversationConfig.initialized && !conversationConfig.saving

  const storyStateModel = useMemo(() => buildStoryStateModel(snapshot), [snapshot])
  const stageNarrativeRef = useRef<HTMLElement>(null), inputRef = useRef<ComposerTokenInputHandle | null>(null)
  const inputFloatRef = useRef<HTMLDivElement | null>(null), stylePickerRef = useRef<FileReferencePickerHandle>(null)
  const { preferences: loreLensPrefs } = useLoreLensPreferences()
  const loreMatcher = useMemo(() => createLoreEntityMatcher(loreItems, { enabled: loreLensPrefs.loreLensEnabled, matchKeywords: loreLensPrefs.loreLensMatchKeywords }), [loreItems, loreLensPrefs.loreLensEnabled, loreLensPrefs.loreLensMatchKeywords])

  const getLoreActorSummary = useCallback((item: LoreItem): string | null => {
    if (item.type !== 'character' || !storyStateModel.actors.length) return null
    const target = item.name.trim().toLowerCase(), protagLoreId = story?.protagonist?.mode === 'lore' ? story.protagonist.source_lore_item_id : undefined
    const matched = storyStateModel.actors.find(([actorId, actor]) => actorId === 'protagonist' && protagLoreId ? protagLoreId === item.id : actorName(actorId, actor).trim().toLowerCase() === target)
    if (!matched) return null
    const entries = actorFieldEntries(matched[1], actorTemplate(matched[1], snapshot?.actor_state_schema)?.fields)
      .filter(({ value }) => typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean')
      .map(({ field, value }) => `${humanizeStateKey(field.name)}: ${String(value).trim()}`).filter((p) => !p.endsWith(': ')).slice(0, 3)
    return entries.length ? entries.join(' · ') : null
  }, [snapshot?.actor_state_schema, story?.protagonist, storyStateModel.actors])

  const draftKey = projectId && convBinding ? JSON.stringify(['game', projectId, storyId, resolvedBranchId]) : undefined
  const draft = useComposerDraft(draftKey, Boolean(draftKey))
  const [styleSel, setStyleSel] = useState<{ stageKey: string; scenes: string[] }>()
  const [menuState, setMenuState] = useState<{ styleQuery: string | null; skillQuery: string | null; showSkills: boolean; activeIdx: number }>({ styleQuery: null, skillQuery: null, showSkills: false, activeIdx: 0 })
  const [actionsOpen, setActionsOpen] = useState(false), [inputFloatHeight, setInputFloatHeight] = useState(0)
  const [messageScroller, setMessageScroller] = useState<HTMLElement | null>(null), [scrollbarWidth, setScrollbarWidth] = useState(0)
  const skillCommands = useSkillCommands({ agentKey: 'interactive_story', projectId })

  const turns = snapshot?.turns || []
  const snapshotKey = `${storyId || snapshot?.story_id || 'none'}:${snapshot?.branch_id || branchId || 'main'}:${turns[turns.length - 1]?.id || 'empty'}`
  const stageKey = `${workspace || 'current'}:${storyId || 'none'}:${resolvedBranchId}`
  const styleScenes = styleSel?.stageKey === stageKey ? styleSel.scenes : EMPTY_SCENES
  const { displaySnapshot, historyWindow, prependPage, resetToLatest, loadExecutionDetails } = useStoryHistoryWindow(stageKey, snapshot)
  const speech = useStorySpeech({ owner: stageKey, story, snapshot: displaySnapshot, active })
  const [historyLoading, setHistoryLoading] = useState(false)
  const historyStageRef = useRef(stageKey), followLatestRef = useRef(historyWindow.followLatest)
  followLatestRef.current = historyWindow.followLatest
  useLayoutEffect(() => { historyStageRef.current = stageKey; setHistoryLoading(false) }, [stageKey])

  const stageRun = useInteractiveStore((s) => s.storyStageRuns[stageKey] || EMPTY_STAGE_RUN)
  const clearStoryStageRun = useInteractiveStore((s) => s.clearStoryStageRun), setStoryStageRun = useInteractiveStore((s) => s.setStoryStageRun)
  const { streaming, activityContent, liveMessages, rewindTurnId, runtime: rt } = stageRun
  const branchTerminal = snapshot?.current_turn?.terminal_outcome?.terminal === true

  const [replyEditTarget, setReplyEditTarget] = useState<{ turnId: string; branchId: string; initialContent: string; expectedNarrative: string } | null>(null)
  const [turnEdit, setTurnEdit] = useState<{ stageKey: string; id: string; content: string } | null>(null)
  const editingTurn = turnEdit?.stageKey === stageKey ? turnEdit : null, input = editingTurn?.content ?? draft.text
  const [switchingVersionTurnId, setSwitchingVersionTurnId] = useState<string | null>(null), [hotChoicesExpanded, setHotChoicesExpanded] = useState(false)
  const [pendingOpeningStoryId, setPendingOpeningStoryId] = useState(''), [contextAnalysisOpen, setContextAnalysisOpen] = useState(false), [tokenUsageOpen, setTokenUsageOpen] = useState(false)
  const [ctxAnalysis, setCtxAnalysis] = useState<{ loading: boolean; error: string | null; analysis: ContextAnalysis | null }>({ loading: false, error: null, analysis: null })
  const [activeSubAgentKey, setActiveSubAgentKey] = useState(''), [activeTurnAnchorId, setActiveTurnAnchorId] = useState('')
  const [textHidden, setTextHidden] = useState(false), [turnScrollRequest, setTurnScrollRequest] = useState<TurnScrollRequest>()

  const clearMenus = () => setMenuState({ styleQuery: null, skillQuery: null, showSkills: false, activeIdx: 0 })
  useEffect(() => { setTextHidden(false); setReplyEditTarget(null); setTurnEdit(null); setStyleSel(undefined); clearMenus() }, [stageKey])
  useEffect(() => {
    if (!textHidden) return
    const restore = (e: KeyboardEvent) => { if (e.key === 'Escape') setTextHidden(false) }
    window.addEventListener('keydown', restore); return () => window.removeEventListener('keydown', restore)
  }, [textHidden])

  const prevSnapshotKeyRef = useRef(snapshotKey), stagePreferences = useStagePreferences(projectId)
  const stageTextStyle = useMemo<CSSProperties>(() => ({ fontSize: 'var(--nova-reading-font-size, 18px)', lineHeight: stagePreferences.lineHeight, fontFamily: 'var(--nova-reading-font-family)' }), [stagePreferences.lineHeight])
  const setStageLiveMessages = useCallback((u: typeof liveMessages | ((c: typeof liveMessages) => typeof liveMessages)) =>
    setStoryStageRun(stageKey, (c) => ({ ...c, liveMessages: typeof u === 'function' ? u(c.liveMessages) : u })), [setStoryStageRun, stageKey])
  const liveTurn = useLiveTurnIdentity(setStageLiveMessages), liveTurnNavigationAnchorId = `live:${stageKey}`

  const imageSettings = useMemo(() => normalizeStoryImageSettings(story?.image_settings), [story?.image_settings])
  const runtime = useStoryStageRuntime({
    stageKey, storyId, branchId, input, editingTurnId: editingTurn?.id, styleScenes, streaming, branchTerminal,
    blocked: !approvalReady || (streaming && !supportsRuntimeOperation(conversationConfig.snapshot, 'queue')),
    autoImageEnabled: imageConfigured && imageSettings.mode === 'interval',
    autoImageIntervalTurns: imageConfigured && imageSettings.mode === 'interval' ? imageSettings.interval_turns : 0,
    stageRun, snapshot, liveTurnNavigationAnchorId, t, liveTurn, onSubmissionAccepted: speech.stop,
    onTurnPersisted: (ev, opts) => { speech.onPersisted(ev, opts); const applied = onTurnPersisted(ev, opts); return followLatestRef.current ? applied : undefined },
    onDone,
  })
  const { agentMessages, tokenUsageMessages, turnNavigationItems, turnsById } = useStoryStageMessages({
    pendingAsk: rt.pendingAsk, snapshot: displaySnapshot, rewindTurnId, liveMessages, streaming, stageKey, liveTurnNavigationAnchorId,
    optimisticInteractiveImages: runtime.optimisticImages,
    generatingInteractiveImageTurnId: runtime.generatingTurnId,
    interactiveImageErrors: runtime.imageErrors,
    belongsToStage: liveTurn.belongsToStage, renderKeyFor: liveTurn.renderKeyFor,
  })
  const cmdMenu = useMemo(() => buildStoryStageCommandMenu(menuState.skillQuery, skillCommands, { compactDescription: t('chat.command.compact.desc'), compactHint: t('chat.command.compact.hint') }), [menuState.skillQuery, skillCommands, t])

  useEffect(() => {
    if (prevSnapshotKeyRef.current === snapshotKey || streaming) return
    prevSnapshotKeyRef.current = snapshotKey; runtime.setActivity('')
    if (liveMessages.length > 0) clearStoryStageRun(stageKey)
  }, [clearStoryStageRun, liveMessages.length, runtime, snapshotKey, stageKey, streaming])
  useEffect(() => { if (menuState.activeIdx >= cmdMenu.commands.length) setMenuState((m) => ({ ...m, activeIdx: 0 })) }, [cmdMenu.commands.length, menuState.activeIdx])
  useEffect(() => setHotChoicesExpanded(false), [snapshotKey])
  useEffect(() => {
    const fallback = turnNavigationItems[turnNavigationItems.length - 1]?.anchorId || ''
    setActiveTurnAnchorId((cur) => (cur && turnNavigationItems.some((i) => i.anchorId === cur) ? cur : fallback))
  }, [turnNavigationItems])

  const hotChoices = useMemo(() => (snapshot?.current_turn?.turn_result?.choices || snapshot?.current_turn?.hot_state?.choices || []).map((c) => c.trim()).filter(Boolean), [snapshot?.current_turn?.hot_state?.choices, snapshot?.current_turn?.turn_result?.choices])
  const canUseHotChoices = hotChoices.length > 0 && !branchTerminal && !streaming && !editingTurn && Boolean(storyId)
  const showHotChoices = canUseHotChoices && hotChoicesExpanded
  const selectTurnAnchor = (anchorId: string) => { setActiveTurnAnchorId(anchorId); setTurnScrollRequest((c) => ({ anchorId, requestId: (c?.requestId || 0) + 1 })) }

  const loadHistoryThroughTurn = async (targetIndex?: number) => {
    if (!storyId || !historyWindow.beforeCursor || historyLoading) return
    setHistoryLoading(true)
    try {
      let cursor = historyWindow.beforeCursor, turnStart = historyWindow.turnStart
      do {
        const page = await getInteractiveHistoryPage(storyId, resolvedBranchId, cursor)
        if (historyStageRef.current !== stageKey) return
        prependPage(page); turnStart -= page.turns.length
        if (targetIndex !== undefined && targetIndex >= turnStart) { const turn = page.turns[targetIndex - turnStart]; if (turn) selectTurnAnchor(turn.id); break }
        cursor = page.before_cursor || ''
      } while (targetIndex !== undefined && cursor)
    } catch (error) {
      console.error('[interactive-stage] load earlier story history failed', error)
      setStageLiveMessages((c) => [...c, errorMessage(error instanceof Error ? error.message : t('chat.history.loadEarlierFailed'))])
    } finally { if (historyStageRef.current === stageKey) setHistoryLoading(false) }
  }

  useLayoutEffect(() => {
    const sync = () => setScrollbarWidth(messageScroller ? messageScroller.offsetWidth - messageScroller.clientWidth : 0)
    sync()
    if (!messageScroller || typeof ResizeObserver === 'undefined') return
    const obs = new ResizeObserver(sync); obs.observe(messageScroller); return () => obs.disconnect()
  }, [messageScroller])

  useEffect(() => {
    if (!pendingOpeningStoryId || pendingOpeningStoryId !== storyId || snapshot?.story_id !== storyId || snapshotLoading || streaming || !approvalReady) return
    if ((snapshot.turn_count || 0) > 0 || agentMessages.length > 0) { setPendingOpeningStoryId(''); return }
    void runtime.send({ startOpening: true }).then((started) => { if (!started) console.warn('[story-setup] Opening generation did not start', { storyId }); setPendingOpeningStoryId('') })
  }, [agentMessages.length, approvalReady, pendingOpeningStoryId, runtime, snapshot?.story_id, snapshot?.turn_count, snapshotLoading, storyId, streaming])

  const attachments = useComposerAttachments(!branchTerminal, `game:${stageKey}`)
  const submitComposer = async () => {
    const files = attachments.files; let admitted = false; attachments.clear()
    const accepted = await runtime.send({
      attachments: files,
      onSubmissionAccepted: () => {
        admitted = true
        if (editingTurn) setTurnEdit((c) => (c === editingTurn ? null : c))
        else if (!draft.accept()) return
        if (historyStageRef.current !== stageKey) return
        setStyleSel((c) => (c === styleSel ? undefined : c)); clearMenus()
      },
    })
    if (!admitted && !accepted) attachments.addFiles(files)
    return accepted
  }

  const analyzeContext = async (rawMessage: string) => {
    const message = rawMessage.trim()
    if (!message || !storyId || streaming) return
    setCtxAnalysis({ loading: true, error: null, analysis: null })
    try { setCtxAnalysis({ loading: false, error: null, analysis: await analyzeInteractiveContext({ mode: 'story', story_id: storyId, branch: branchId, message, style_scenes: uniqueStrings([...styleScenes, ...parseInlineStyleScenes(message)]) }) }) }
    catch (e) { setCtxAnalysis({ loading: false, error: (e as Error).message, analysis: null }) }
  }

  const switchMessageVersion = async (view: AgentMessageView, dir: -1 | 1) => {
    const turnId = view.metadata.turn_id, versions = view.metadata.turn_versions || []
    const next = versions[(view.metadata.turn_version_index ?? versions.findIndex((v) => v.current)) + dir]
    if (!turnId || !storyId || streaming || switchingVersionTurnId || !next) return
    speech.stop(); setSwitchingVersionTurnId(turnId); runtime.setActivity(t(dir > 0 ? 'storyStage.activity.switchNewer' : 'storyStage.activity.switchOlder'))
    try { await switchInteractiveTurnVersion(storyId, { branch_id: branchId, turn_id: turnId, version_turn_id: next.turn_id }); clearStoryStageRun(stageKey); await onDone() }
    catch (error) { setStageLiveMessages((p) => [...p, errorMessage(error instanceof Error ? error.message : t('storyStage.activity.switchFailed'))]) }
    finally { setSwitchingVersionTurnId(null); runtime.setActivity('') }
  }

  const committedTurnCount = Math.max(story?.turn_count || 0, snapshot?.turn_count || 0, snapshot?.turns?.length || 0)
  const latestTurnID = snapshot?.current_turn?.id || snapshot?.turns?.at(-1)?.id || ''
  const waitingToStartOpening = Boolean(pendingOpeningStoryId) && pendingOpeningStoryId === storyId
  const openingRuntimeActive = streaming || Boolean(rt.operationId || rt.pendingInterruptionId || rt.recoveryPaused || rt.queue.length || stageRun.retryMessage || liveMessages.length)
  const storySetupVisible = creatingStory || (!waitingToStartOpening && !snapshotLoading && committedTurnCount === 0 && !openingRuntimeActive)
  useLayoutEffect(() => {
    const el = inputFloatRef.current
    if (!el) return
    const sync = () => setInputFloatHeight((c) => { const n = Math.ceil(el.getBoundingClientRect().height); return c === n ? c : n })
    sync()
    if (typeof ResizeObserver === 'undefined') return
    const obs = new ResizeObserver(sync); obs.observe(el); return () => obs.disconnect()
  }, [storySetupVisible])
  const presentationTurn = streaming ? snapshot?.current_turn : turnsById.get(activeTurnAnchorId) ?? displaySnapshot?.current_turn
  const presentation = visibleStoryPresentation(presentationTurn?.turn_result?.presentation, story?.presentation_settings)
  const hasStageArtwork = !storySetupVisible && Boolean(presentation.background || presentation.characters?.length)
  useEffect(() => { if (!hasStageArtwork) setTextHidden(false) }, [hasStageArtwork])
  const presentationTurnIdx = displaySnapshot?.turns.findIndex((turn) => turn.id === presentationTurn?.id) ?? -1
  const artworkOnly = textHidden && hasStageArtwork

  const selectSkillCommand = (name: string) => {
    const cmd = cmdMenu.commands.find((i) => i.name === name)
    if (cmd?.builtIn) inputRef.current?.replaceActiveTriggerText(`/${name} `)
    else inputRef.current?.replaceActiveTriggerWithToken({ kind: 'skill', value: name, label: name })
    clearMenus(); inputRef.current?.focus()
  }
  const selectStyleScene = (scene: string) => {
    inputRef.current?.replaceActiveTriggerWithToken({ kind: 'style', value: scene, label: scene })
    setStyleSel((c) => ({ stageKey, scenes: uniqueStrings([...(c?.stageKey === stageKey ? c.scenes : []), scene]) }))
    setMenuState((m) => ({ ...m, styleQuery: null })); inputRef.current?.focus()
  }

  const pickerProps = gameStories?.picker ?? { stories, currentStoryId: storyId, onSelect: (id: string) => { setCreatingStory(false); setPendingOpeningStoryId(''); onStorySelect(id) }, onCreate: () => { setPendingOpeningStoryId(''); setCreatingStory(true) }, onDeleteStories: onStoryDelete, onRenameStory: onStoryRename }
  const historyNavProps = { items: turnNavigationItems, activeAnchorId: activeTurnAnchorId, onSelect: selectTurnAnchor, earlierCount: displaySnapshot?.turn_start || 0, loadingEarlier: historyLoading, onSelectEarlier: loadHistoryThroughTurn }
  const stageControls = (
    <>
      {isMobile ? <TurnNavigator {...historyNavProps} renderTrigger={(openHistory) => <StoryPicker {...pickerProps} onOpenHistory={turnNavigationItems.length ? openHistory : undefined} />} /> : <StoryPicker {...pickerProps} variant="compact" />}
      {isMobile && onToggleDirectorPanel && <Button type="button" variant="ghost" size="icon" onClick={onToggleDirectorPanel} aria-label={t(directorPanelVisible ? 'storyStage.hideDirectorPanel' : 'storyStage.showDirectorPanel')} aria-expanded={directorPanelVisible} title={t('storyStage.directorPanel')}><SlidersHorizontal /></Button>}
      {hasStageArtwork && <Button type="button" variant="ghost" size="icon-sm" aria-label={t(artworkOnly ? 'storyStage.presentation.showText' : 'storyStage.presentation.hideText')} title={t(artworkOnly ? 'storyStage.presentation.showText' : 'storyStage.presentation.hideText')} aria-pressed={artworkOnly} onClick={() => setTextHidden(!artworkOnly)}>{artworkOnly ? <EyeOff className="size-4" /> : <Eye className="size-4" />}</Button>}
      {artworkOnly && streaming && <Button type="button" variant="ghost" size="icon-sm" aria-label={t('chat.runtime.abort')} disabled={runtime.commandSubmitting || rt.abortPending} onClick={() => void runtime.stop()}><Square className="size-4" /></Button>}
    </>
  )

  const nativeRuntime = !conversationConfig.snapshot?.runtime || conversationConfig.snapshot.runtime.kind === 'native'
  const sendBlocked = streaming && !supportsRuntimeOperation(conversationConfig.snapshot, 'queue')
  const resumeAvailable = Boolean(rt.pendingInterruptionId) && !editingTurn
  const stopAction = rt.recoveryPaused || rt.connection !== 'connected' || !supportsRuntimeOperation(conversationConfig.snapshot, 'pause') ? runtime.stop : runtime.suspend
  const loadHistoryThroughTurnRef = useRef(loadHistoryThroughTurn)
  loadHistoryThroughTurnRef.current = loadHistoryThroughTurn
  const handleLoadEarlierMessages = useCallback(() => loadHistoryThroughTurnRef.current(), [])

  const knownSkills = useMemo(() => skillCommands.map((s) => s.name), [skillCommands])
  const knownStyleScenes = useMemo(() => uniqueStrings([...styleSceneSuggestions, ...styleScenes]), [styleSceneSuggestions, styleScenes])
  const externalStyleTokens = useMemo<ComposerTokenSpec[]>(() => styleScenes.map((scene) => ({ kind: 'style', value: scene, label: scene })), [styleScenes])
  const builtinCommandOptions = useMemo(() => toCommandOptions(cmdMenu.builtInItems, 'builtin'), [cmdMenu.builtInItems])
  const skillCommandOptions = useMemo(() => toCommandOptions(cmdMenu.skillItems, 'skill'), [cmdMenu.skillItems])
  const canMutateMessage = useCallback((view: AgentMessageView) => !view.metadata.turn_id || !latestTurnID || view.metadata.turn_id === latestTurnID, [latestTurnID])
  const handleOpenSubAgent = useCallback((view: AgentMessageView) => { const key = agentSubAgentSessionKey(view); if (key) setActiveSubAgentKey(key) }, [])
  const handleOpenLore = useMemo(() => (navigation ? (id: string) => navigation.open({ kind: 'lore_item', id }) : undefined), [navigation])
  const attachmentScope = useMemo(() => (storyId ? { kind: 'story' as const, id: storyId } : undefined), [storyId])
  const beforeContent = useMemo(() => (story ? <StoryOpeningSummary key={story.id} story={story} /> : undefined), [story])
  const actorLore = useMemo(() => ({ projectId, items: loreItems, protagonist: story?.protagonist, onOpenItem: handleOpenLore }), [handleOpenLore, loreItems, projectId, story?.protagonist])
  const stateDetailsAction = useMemo(() => (
    <StateDetailsDialog
      projectId={projectId} loreItems={loreItems} protagonist={story?.protagonist} snapshot={snapshot}
      trigger={<Button type="button" variant="ghost" size="sm" aria-label={t('storyStage.state.viewAll')}><Maximize2 data-icon="inline-start" /><span className="story-state-ledger__details-label">{t('storyStage.state.viewAll')}</span></Button>}
    />
  ), [loreItems, projectId, snapshot, story?.protagonist, t])
  const currentTurnId = snapshot?.current_turn?.id || ''
  const showStateLedger = historyWindow.followLatest && (!streaming || liveTurn.isCurrentTurnPersisted(currentTurnId)) && storyStateModel.hasState && stateDisplayPreference !== 'director-only'
  const animateStateLedger = Boolean(liveTurn.renderKeyFor(currentTurnId, 'assistant'))
  const afterContent = useMemo(() => (showStateLedger ? (
    <StoryStateLedger
      animateEntrance={animateStateLedger} snapshot={snapshot} actorLore={actorLore}
      displayPreference={stateDisplayPreference} onDisplayPreferenceChange={onStateDisplayPreferenceChange}
      detailsAction={stateDetailsAction}
    />
  ) : undefined), [actorLore, animateStateLedger, onStateDisplayPreferenceChange, showStateLedger, snapshot, stateDetailsAction, stateDisplayPreference])

  return (
    <ThemeOverrideContext value={stagePreferences.theme}>
      <main data-theme={stagePreferences.theme} className="relative flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-[var(--nova-surface-2)]" style={{ '--nova-story-text-max-width': `${stagePreferences.textMaxWidth}px`, '--nova-story-scrollbar-width': `${scrollbarWidth}px` } as CSSProperties}>
        {!storySetupVisible && <StoryStageArtwork key={`${projectId}:${stageKey}`} previousTurnId={presentationTurnIdx > 0 ? displaySnapshot?.turns[presentationTurnIdx - 1]?.id : undefined} projectId={projectId} turn={presentationTurn} latest={historyWindow.followLatest && presentationTurn?.id === snapshot?.current_turn?.id} settings={story?.presentation_settings} textHidden={artworkOnly} scrimOpacity={stagePreferences.scrimOpacity} characterLayout={stagePreferences.characterLayout} characterSize={stagePreferences.characterSize} />}
        <div data-testid="story-stage-card" className="nova-story-stage-card relative flex min-h-0 flex-1 flex-col overflow-hidden">
          {isMobile ? <MobileWorkspaceHeader route="interactive">{stageControls}</MobileWorkspaceHeader> : (
            <div className="nova-story-stage-header pointer-events-none absolute inset-x-0 top-2 z-[1] flex pl-3 pr-12"><div className="nova-story-stage-controls pointer-events-auto flex min-w-0 items-center gap-1 p-1">{stageControls}</div></div>
          )}
          <div className="nova-story-speech-playback flex shrink-0 flex-col gap-2 px-3">
            <StoryAmbientPlayback key={stageKey} projectId={projectId} material={visibleStoryPresentation(snapshot?.current_turn?.turn_result?.presentation, story?.presentation_settings).ambient} turnId={snapshot?.current_turn?.id} previousTurnId={snapshot?.turns?.at(-2)?.id} active={active && !storySetupVisible} />
            <SpeechPlayback owner={stageKey} />
          </div>
          <div className="nova-story-stage-content flex min-h-0 flex-1 overflow-hidden" data-setup={storySetupVisible || undefined} data-artwork={hasStageArtwork ? 'true' : undefined} data-text-outline={stagePreferences.textOutline || undefined} style={{ visibility: artworkOnly ? 'hidden' : undefined }} inert={artworkOnly} aria-hidden={artworkOnly || undefined}>
            {!isMobile && <TurnNavigator {...historyNavProps} />}
            <section ref={stageNarrativeRef} className="relative flex min-h-0 min-w-0 flex-1 flex-col">
              {historyWindow.stageKey === stageKey && !historyWindow.followLatest && <Button type="button" variant="secondary" size="sm" className="absolute right-4 top-3 z-30 shadow-md lg:top-12" onClick={resetToLatest}>{t('storyStage.history.backToLatest')}</Button>}
              {storySetupVisible ? (
                <GameStorySetup enabled={creatingStory || !story || (story.title_source === 'pending' && committedTurnCount === 0 && !openingRuntimeActive)}>
                  <NewStorySetupPanel
                    key={`${projectId}:${creatingStory ? 'new-story' : story?.id || 'new-story'}`}
                    projectId={projectId} tellers={tellers} planningTemplates={planningTemplates} imagePresets={imagePresets}
                    loreItems={loreItems} bookOpeningPresets={bookOpeningPresets} conversationConfig={conversationConfig}
                    story={creatingStory ? undefined : story} onRequestLoreInit={onRequestLoreInit} onOpenPresets={onOpenDirectorConfig} onCancel={() => setCreatingStory(false)}
                    onCreate={async (setupInput) => {
                      if (story && !creatingStory) {
                        await onStorySetupUpdate(setupInput)
                        const changes: ConversationConfigChanges = {}
                        if (conversationConfig.snapshot?.profile_id !== setupInput.profile_id) changes.profile_id = setupInput.profile_id
                        if (conversationConfig.snapshot?.thinking_level !== setupInput.thinking_level) changes.thinking_level = setupInput.thinking_level
                        if (Object.keys(changes).length && !(await conversationConfig.patch(changes))) throw new Error(t('storyPicker.setup.model.saveFailed'))
                        if (!(await runtime.send({ startOpening: true }))) throw new Error(t('storyPicker.setup.startFailed'))
                      } else {
                        const created = await onStoryCreate(setupInput)
                        if (!created?.id) throw new Error(t('storyPicker.setup.startFailed'))
                        setPendingOpeningStoryId(created.id)
                      }
                      setCreatingStory(false)
                    }}
                  />
                </GameStorySetup>
              ) : (snapshotLoading || waitingToStartOpening) && !agentMessages.length && !streaming ? (
                <LoadingState label={t('common.loading')} layout="conversation" className="h-full min-h-0 flex-1 bg-[var(--nova-surface-2)]" />
              ) : (
                <LoreLensContext.Provider value={loreMatcher}>
                  <StableMessageList
                    visible={active}
                    projectId={projectId} attachmentScope={attachmentScope} messages={agentMessages}
                    onResolveAsk={async (view, action) => {
                      const askID = agentViewAskID(view), res = await resolveInteractiveAsk(storyId, branchId, askID, action), prev = agentViewAskInteraction(view)
                      if (prev && res.status !== 'pending') setStageLiveMessages((c) => [...c, createAgentDataMessage({ id: `ask:${askID}`, type: 'agent-ask', data: { ...prev, ...res } })])
                      runtime.project(await getActiveInteractiveChat(storyId, branchId))
                      return res
                    }}
                    isStreaming={streaming} activityContent={rt.recoveryPaused ? t('storyStage.activity.recoveryPaused') : activityContent}
                    highlightDialogue contentClassName="nova-story-reading-column" beforeContent={beforeContent}
                    onScrollerChange={setMessageScroller} scrollResetKey={`${storyId || 'none'}:${resolvedBranchId}`}
                    bottomPaddingClassName="pb-36" bottomPaddingPx={inputFloatHeight > 0 ? inputFloatHeight + 20 : undefined}
                    hasEarlierMessages={historyWindow.stageKey === stageKey && historyWindow.hasMore} isLoadingEarlierMessages={historyLoading}
                    onLoadEarlierMessages={handleLoadEarlierMessages} autoLoadEarlierMessages onLoadExecutionDetails={loadExecutionDetails}
                    afterContentScroll="reveal-heading" afterContentKey={currentTurnId}
                    afterContent={afterContent}
                    messageStyle={stageTextStyle} collapseTraceGroups turnScrollRequest={turnScrollRequest} onVisibleTurnAnchorChange={setActiveTurnAnchorId}
                    canMutateMessage={canMutateMessage}
                    onEditMessage={(view) => {
                      const id = view.metadata.turn_id
                      if (!id || streaming) return
                      const content = agentViewContent(view)
                      setTurnEdit({ stageKey, id, content }); setMenuState((m) => ({ ...m, showSkills: false, activeIdx: 0 }))
                      window.requestAnimationFrame(() => { inputRef.current?.focus(); inputRef.current?.setSelectionRange(content.length, content.length) })
                    }}
                    onEditAssistantReply={runtime.generatingTurnId || switchingVersionTurnId ? undefined : (view) => {
                      const turn = !streaming && view.metadata.turn_id ? turnsById.get(view.metadata.turn_id) : undefined
                      if (!turn) return
                      speech.stop()
                      setReplyEditTarget({ turnId: turn.id, branchId: turn.branch_id || branchId, initialContent: sanitizeStoredNarrative(turn.narrative), expectedNarrative: turn.narrative })
                    }}
                    onCreateBranch={onRequestCreateBranch ? (view) => {
                      const turnId = view.metadata.turn_id
                      if (!turnId) return
                      const turn = turnsById.get(turnId)
                      onRequestCreateBranch(turn ? branchCreationSourceFromTurn(turn, t('branchTimeline.nodeFallback')) : branchCreationSourceFromMessage(turnId, agentViewContent(view), t('branchTimeline.nodeFallback')))
                    } : undefined}
                    onRegenerateMessage={(view) => {
                      if (streaming) return
                      const turnId = view.metadata.turn_id
                      if (!turnId) {
                        if (rt.phase === 'suspended') { void runtime.resumeTask(); return }
                        const liveUser = [...liveMessages].reverse().find((i) => i.kind === 'user')
                        const source = stageRun.retryMessage || (liveUser ? agentMessageDisplayText(liveUser) : '')
                        if (!source.trim()) { if (committedTurnCount === 0) void runtime.send({ startOpening: true }); return }
                        void runtime.send({ message: source, rewindTurnId: stageRun.rewindTurnId }); return
                      }
                      void runtime.send({ message: turnsById.get(turnId)?.user || agentViewContent(view), rewindTurnId: turnId })
                    }}
                    onSwitchMessageVersion={(view, dir) => { void switchMessageVersion(view, dir) }}
                    onReadAloud={speech.configured ? (view) => { const turn = turnsById.get(view.metadata.turn_id || ''); if (turn) speech.read(turn) } : undefined}
                    onGenerateInteractiveImage={imageConfigured ? (view) => { void runtime.generateImageForTurn(view.metadata.turn_id || '', 'manual', true) } : undefined}
                    onCancelInteractiveImage={(view) => { runtime.cancelImageGeneration(view.metadata.turn_id || '') }}
                    generatingInteractiveImageTurnId={runtime.generatingTurnId || undefined}
                    onOpenSubAgentSession={handleOpenSubAgent}
                    activeRunId={rt.operationId} activeSubAgentSessionKey={activeSubAgentKey}
                  />
                </LoreLensContext.Provider>
              )}
              {loreLensPrefs.loreLensEnabled && !storySetupVisible && loreItems.length > 0 && (
                <LoreLensOverlay containerRef={stageNarrativeRef} projectId={projectId} items={loreItems} enabled={active} editable={false} onOpenItem={handleOpenLore} getActorSummary={getLoreActorSummary} />
              )}
              {activeSubAgentKey && (
                <div className="absolute inset-y-0 right-0 z-30 w-[min(420px,92vw)] border-l border-[var(--nova-border)] shadow-[var(--nova-shadow)]">
                  <AgentSubAgentSessionPanel projectId={projectId} messages={agentMessages} sessionKey={activeSubAgentKey} onClose={() => setActiveSubAgentKey('')} highlightDialogue messageStyle={stageTextStyle} />
                </div>
              )}
              {!storySetupVisible && (
                <div ref={inputFloatRef} className="nova-story-input-float pointer-events-none absolute inset-x-0 bottom-0 z-20 p-3">
                  <div className="nova-story-reading-column pointer-events-auto">
                    <div className="mb-2"><AgentTaskControls suspended={rt.phase === 'suspended'} pending={runtime.commandSubmitting || rt.abortPending} onResume={() => void runtime.resumeTask()} onAbort={() => void runtime.stop()} /></div>
                    {editingTurn && !streaming && (
                      <div className="mb-3 flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs text-[var(--nova-text-muted)]">
                        <Pencil className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                        <span className="min-w-0 flex-1 truncate">{t('storyStage.editingNotice')}</span>
                        <Button type="button" variant="ghost" size="icon-xs" className="h-7 w-7 shrink-0 text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={() => { setTurnEdit(null); clearMenus() }} aria-label={t('storyStage.cancelEdit')}><X className="h-3.5 w-3.5" /></Button>
                      </div>
                    )}
                    <div className="relative">
                      <motion.div id={choicesId} initial={false} animate={{ opacity: showHotChoices ? 1 : 0, y: showHotChoices ? 0 : 8 }} transition={choicesTransition} aria-hidden={!showHotChoices} inert={!showHotChoices} className="nova-story-choice-panel absolute inset-x-0 bottom-full mb-2 overflow-hidden border">
                        <button type="button" className="nova-nav-item flex min-h-8 w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-left text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]" onMouseDown={(e) => e.preventDefault()} onClick={() => { if (canUseHotChoices) setHotChoicesExpanded((v) => !v) }} aria-expanded={showHotChoices}>
                          <Compass className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                          <span className="shrink-0 font-medium">{t('storyStage.hotChoices.title')}</span>
                          <span className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{t('storyStage.hotChoices.count', { count: hotChoices.length })}</span>
                          <motion.span initial={false} animate={{ rotate: showHotChoices ? 180 : 0 }} transition={choicesTransition} className="flex shrink-0 text-[var(--nova-text-faint)]"><ChevronDown className="h-3.5 w-3.5" /></motion.span>
                        </button>
                        <div data-testid="story-stage-hot-choices-list" className="mt-1 flex max-h-48 flex-wrap content-start gap-1.5 overflow-y-auto overscroll-contain">
                          {hotChoices.map((choice, i) => (
                            <button key={`${i}-${choice}`} type="button" className="min-w-0 max-w-full flex-none rounded-[var(--nova-radius)] border border-transparent bg-[var(--nova-hover)] px-2.5 py-1.5 text-left text-xs leading-5 text-[var(--nova-text-muted)] hover:bg-[var(--nova-active)] hover:text-[var(--nova-text)]" onMouseDown={(e) => e.preventDefault()} onClick={() => { draft.setText(choice); clearMenus(); setHotChoicesExpanded(false); window.requestAnimationFrame(() => { inputRef.current?.focus(); inputRef.current?.setSelectionRange(choice.length, choice.length) }) }}>
                              <span className="block max-w-full break-words">{choice}</span>
                            </button>
                          ))}
                        </div>
                      </motion.div>
                    </div>
                    <AgentQueuedCommandList items={rt.queue} pendingCommandID={runtime.queueActionPendingCommandID} disabled={rt.abortPending || runtime.commandSubmitting} activeOperationID={streaming || rt.recoveryPaused ? rt.operationId : ''} steerDisabled={streaming && (!rt.operationId || rt.connection !== 'connected')} onSteer={runtime.steerQueuedCommand} onDelete={runtime.deleteQueuedCommand} />
                    <div className="relative min-w-0" {...attachments.dropProps}>
                      <FileReferencePicker ref={stylePickerRef} open={menuState.styleQuery !== null && styleSceneSuggestions.length > 0} query={menuState.styleQuery || ''} items={styleSceneSuggestions} onSelect={(item) => selectStyleScene(item.value)} trigger="#" placeholder={t('chat.styleReference.placeholder')} emptyText={t('chat.styleReference.empty')} heading={t('chat.styleReference.heading')} />
                      <InputCommandMenu open={menuState.showSkills && cmdMenu.commands.length > 0} skillsOnly={false} builtinCommands={builtinCommandOptions} skillCommands={skillCommandOptions} activeIndex={menuState.activeIdx} onActiveIndexChange={(activeIdx) => setMenuState((m) => ({ ...m, activeIdx }))} onSelect={(c) => selectSkillCommand(c.cmd.replace(/^\//, ''))} />
                      <ConversationConfigError controller={conversationConfig} agentKey="interactive_story" />
                      <AgentComposerShell
                        draftStatus={editingTurn ? undefined : draft.status} className="nova-story-stage-composer"
                        references={attachments.items.length ? <ComposerAttachmentTray items={attachments.items} onRemove={attachments.remove} /> : undefined}
                        input={<ComposerTokenInput
                          ref={inputRef} value={input}
                          onChange={(val, draftText) => { if (editingTurn) setTurnEdit((c) => (c?.stageKey === stageKey && c.id === editingTurn.id ? { ...c, content: val } : c)); else draft.setText(val, draftText) }}
                          onTriggerChange={(tr: ComposerTrigger | null) => setMenuState({ skillQuery: tr?.kind === 'slash' ? tr.query : null, showSkills: tr?.kind === 'slash', activeIdx: 0, styleQuery: tr?.kind === 'style' ? tr.query : null })}
                          onTokenRemove={(tok: ComposerTokenSpec) => { if (tok.kind === 'style' && styleScenes.includes(tok.value)) setStyleSel((c) => (c?.stageKey === stageKey ? { stageKey, scenes: c.scenes.filter((s) => s !== tok.value) } : c)) }}
                          onEditorKeyDown={(e) => {
                            const canPick = menuState.showSkills && cmdMenu.commands.length > 0
                            if (canPick && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) { e.preventDefault(); setMenuState((m) => ({ ...m, activeIdx: (m.activeIdx + (e.key === 'ArrowDown' ? 1 : -1) + cmdMenu.commands.length) % cmdMenu.commands.length })); return true }
                            if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && stylePickerRef.current?.moveActive(e.key === 'ArrowDown' ? 1 : -1)) { e.preventDefault(); return true }
                            if (e.key === 'Escape') { clearMenus(); return true }
                            if (e.key === 'Tab' && !e.shiftKey) {
                              if (canPick) { e.preventDefault(); selectSkillCommand(cmdMenu.commands[menuState.activeIdx]?.name || cmdMenu.commands[0].name); return true }
                              if (stylePickerRef.current?.selectActive()) { e.preventDefault(); return true }
                            }
                            if (e.key === 'Enter' && !e.shiftKey && (!isMobile || e.metaKey || e.ctrlKey)) {
                              if (e.isComposing || e.keyCode === 229) return false
                              e.preventDefault()
                              if (canPick) selectSkillCommand(cmdMenu.commands[menuState.activeIdx]?.name || cmdMenu.commands[0].name)
                              else if (!stylePickerRef.current?.selectActive()) void submitComposer()
                              return true
                            }
                            return false
                          }}
                          knownSkills={knownSkills} knownStyleScenes={knownStyleScenes}
                          externalTokens={externalStyleTokens}
                          rows={1} minRows={1} maxRows={isMobile ? 5 : 10} style={INPUT_TEXT_STYLE} disabled={branchTerminal}
                          inputMode="text" enterKeyHint={isMobile ? 'enter' : 'send'} autoCapitalize="sentences"
                          className="nova-agent-composer-textarea nova-agent-token-input min-h-[42px] resize-none border-0 bg-transparent px-1 py-[9px] text-sm leading-6 text-[var(--nova-text)] shadow-none placeholder:text-[var(--nova-text-faint)] focus-visible:border-transparent focus-visible:ring-0"
                          placeholder={t(branchTerminal ? 'storyStage.inputPlaceholderTerminal' : !isMobile && skillCommands.length > 0 ? 'storyStage.inputPlaceholderWithSkills' : 'storyStage.inputPlaceholder')}
                        />}
                        toolbarStart={<>
                          <DropdownMenu open={actionsOpen} onOpenChange={setActionsOpen}>
                            <DropdownMenuTrigger asChild><Button type="button" variant="outline" size="icon-sm" className="nova-agent-composer-icon h-8 w-8 shrink-0 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-45" disabled={branchTerminal || (!storyId && !tokenUsageMessages.length)} aria-label={t('chat.input.actions')}><List className="h-3.5 w-3.5" /></Button></DropdownMenuTrigger>
                            <DropdownMenuContent align="start" side="top" className="w-80 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[var(--nova-text)]">
                              <DropdownMenuGroup><ComposerMenuItem icon={Paperclip} label={t('chat.attachment.add')} disabled={branchTerminal} onSelect={attachments.openPicker} /></DropdownMenuGroup>
                              <AgentApprovalModeMenu runActive={streaming} presentation="submenu" conversationConfig={conversationConfig} />
                              <ImageGenerationSettingsMenu projectId={projectId} disabled={streaming}>{null}</ImageGenerationSettingsMenu>
                              <DropdownMenuGroup>
                                <ComposerMenuItem icon={BarChart3} label={t('chat.tokenUsage.action')} detail={t('chat.tokenUsage.subtitle', { count: tokenUsageMessages.length })} detailTone="faint" onSelect={() => setTokenUsageOpen(true)} />
                                {nativeRuntime && <ComposerMenuItem icon={ScrollText} label={t('chat.contextAnalysis.action')} disabled={!storyId || streaming || branchTerminal} onSelect={() => { setContextAnalysisOpen(true); void analyzeContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE) }} />}
                              </DropdownMenuGroup>
                            </DropdownMenuContent>
                          </DropdownMenu>
                          {attachments.input}
                        </>}
                        toolbarEnd={<>
                          <ModelProfileSwitcher agentKey="interactive_story" workspace={workspace} conversationConfig={conversationConfig} disabled={branchTerminal} runActive={streaming} onRuntimeChanged={async () => { if (storyId) runtime.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected') }} />
                          {rt.pendingInterruptionId && rt.phase === 'idle' && !streaming && <Button type="button" size="sm" variant="ghost" disabled={runtime.commandSubmitting || rt.abortPending} title={t('storyStage.interrupted.abandonHelp')} onClick={() => void runtime.abandonPendingTurn()}>{t('storyStage.interrupted.abandon')}</Button>}
                          <Button type="button" variant="outline" className={`nova-agent-composer-pill h-8 shrink-0 rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] ${showHotChoices ? 'text-[var(--nova-text)]' : ''}`} disabled={!canUseHotChoices} onMouseDown={(e) => e.preventDefault()} onClick={() => { if (canUseHotChoices) setHotChoicesExpanded((v) => !v) }} aria-controls={choicesId} aria-expanded={showHotChoices} aria-pressed={showHotChoices} aria-label={t(showHotChoices ? 'storyStage.hotChoices.collapse' : 'storyStage.hotChoices.get')}>
                            <Compass className="h-3.5 w-3.5" />{t('storyStage.hotChoices.button')}
                          </Button>
                        </>}
                        submitControl={<AgentComposerControls generationActive={streaming} hasSendableContent={Boolean(input.trim() || attachments.files.length)} resumeAvailable={resumeAvailable} onStop={() => void stopAction()} onSend={() => void submitComposer()} sendDisabled={sendBlocked || !approvalReady || !storyId || (!input.trim() && !attachments.files.length && !resumeAvailable)} disabled={branchTerminal} abortPending={rt.abortPending} actionPending={runtime.commandSubmitting} activeControlsDisabled={streaming && (!rt.operationId || rt.connection !== 'connected')} stopDisabled={streaming && !rt.recoveryAbortAvailable && (rt.recoveryPaused || !rt.operationId || rt.connection !== 'connected')} sendLabel={editingTurn ? t('storyStage.sendRegenerate') : undefined} sendIcon={editingTurn ? <RefreshCw data-icon="inline-start" /> : undefined} />}
                      />
                    </div>
                    <ContextAnalysisDialog open={contextAnalysisOpen} loading={ctxAnalysis.loading} error={ctxAnalysis.error} analysis={ctxAnalysis.analysis} onOpenChange={setContextAnalysisOpen} onRemoveCompaction={async () => { await removeInteractiveContextCompaction(storyId, branchId); await onDone(); await analyzeContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE) }} />
                    <TokenUsageDialog projectId={projectId} open={tokenUsageOpen} messages={tokenUsageMessages} onOpenChange={setTokenUsageOpen} />
                    {replyEditTarget && <EditInteractiveReplyDialog key={replyEditTarget.turnId} turnId={replyEditTarget.turnId} projectId={projectId} storyId={storyId} initialContent={replyEditTarget.initialContent} onClose={() => setReplyEditTarget(null)} onSave={async (narrative) => { await updateInteractiveTurnNarrative(storyId, replyEditTarget.turnId, { branch_id: replyEditTarget.branchId, narrative, expected_narrative: replyEditTarget.expectedNarrative }); await onDone({ silent: true }) }} />}
                  </div>
                </div>
              )}
            </section>
          </div>
        </div>
      </main>
    </ThemeOverrideContext>
  )
}

function StoryOpeningSummary({ story }: { story: StorySummary }) {
  const { t } = useTranslation()
  const { opening, protagonist } = story
  const openingText = { ai: t('storyPicker.setup.opening.aiDescription'), preset: opening.preset_text || '', custom: opening.custom_text || '' }[opening.mode]
  return (
    <Collapsible defaultOpen role="region" aria-label={t('storyStage.opening.title')} className="rounded-xl border border-border bg-card text-card-foreground">
      <CollapsibleTrigger asChild>
        <Button variant="ghost" aria-label={t('storyStage.opening.title')} className="group h-auto w-full justify-start gap-2 whitespace-normal px-4 py-3 text-left">
          <BookOpen data-icon="inline-start" /><span className="min-w-0 flex-1">{t('storyStage.opening.title')}</span>
          <span className="text-xs text-muted-foreground">{t(`storyPicker.setup.opening.${opening.mode}`)}</span>
          <ChevronDown data-icon="inline-end" className="transition-transform group-data-[state=open]:rotate-180 motion-reduce:transition-none" />
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent>
        <dl className="flex min-w-0 flex-col gap-4 px-4 pb-4 text-sm leading-6 [overflow-wrap:anywhere]">
          <div>
            <dt className="text-xs text-muted-foreground">{t('storyStage.opening.protagonist')}</dt>
            <dd className="whitespace-pre-wrap">{protagonist.name || t('storyStage.opening.autoProtagonist')}</dd>
            {protagonist.profile && <dd className="mt-1 whitespace-pre-wrap text-muted-foreground">{protagonist.profile}</dd>}
          </div>
          {story.origin && <div><dt className="text-xs text-muted-foreground">{t('storyStage.opening.premise')}</dt><dd className="whitespace-pre-wrap">{story.origin}</dd></div>}
          <div><dt className="text-xs text-muted-foreground">{t('storyStage.opening.scene')}</dt><dd className="whitespace-pre-wrap">{openingText}</dd></div>
        </dl>
      </CollapsibleContent>
    </Collapsible>
  )
}

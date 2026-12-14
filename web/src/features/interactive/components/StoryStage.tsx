import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { BookOpen, ChevronDown, Eye, EyeOff, Maximize2, SlidersHorizontal, Square } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { AgentSubAgentSessionPanel } from '@/components/Chat/AgentSubAgentSessionPanel'
import { AgentTaskControls } from '@/components/Chat/AgentTaskControls'
import { CONTEXT_ANALYSIS_SIMULATED_MESSAGE } from '@/components/Chat/ContextAnalysisDialog'
import type { ComposerTokenInputHandle, ComposerTokenSpec, ComposerTrigger } from '@/components/Chat/composer-token-input'
import type { InputAreaSendOptions } from '@/components/Chat/InputArea'
import { MessageList, type TurnScrollRequest } from '@/components/Chat/MessageList'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import { useComposerDraft } from '@/components/Chat/use-composer-draft'
import { LoadingState } from '@/components/common/LoadingState'
import { MobileWorkspaceHeader } from '@/components/layout/mobile-workspace-header'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { ThemeOverrideContext } from '@/components/ui/theme-override'
import { supportsRuntimeOperation, type ConversationConfigBinding, type ConversationConfigChanges } from '@/features/conversation-config/types'
import { useConversationConfig } from '@/features/conversation-config/use-conversation-config'
import { createLoreEntityMatcher, LoreLensContext } from '@/features/lore/lore-entity-matcher'
import { useLoreLensPreferences } from '@/features/lore/lore-lens-preferences'
import { LoreLensOverlay } from '@/features/lore/LoreLensOverlay'
import { useGameStories } from '@/features/platform/game-story-context'
import { GameStorySetup } from '@/features/platform/GameStorySetup'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { SpeechPlayback } from '@/features/speech/SpeechPlayback'
import { useIsMobile } from '@/hooks/useIsMobile'
import { useSkillCommands } from '@/hooks/useSkillCommands'
import { agentSubAgentSessionKey, agentViewAskID, agentViewAskInteraction, agentViewContent, type AgentMessageView } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { agentMessageDisplayText, createAgentDataMessage } from '@/lib/agent-ui-message'
import type { ContextAnalysis, LoreItem } from '@/lib/api'
import { analyzeInteractiveContext, getActiveInteractiveChat, getInteractiveHistoryPage, removeInteractiveContextCompaction, resolveInteractiveAsk, switchInteractiveTurnVersion, updateInteractiveTurnNarrative } from '../api'
import type { BookOpeningPreset, StoryCreateInput } from '../opening'
import { visibleStoryPresentation } from '../presentation'
import { emptyStoryStageRun, useInteractiveStore, type StoryStageRunState } from '../stores/interactive-store'
import { sanitizeStoredNarrative } from '../stream-parser'
import type { GamePlanningTemplate, ImagePreset, InteractiveTurnPersistedEvent, Snapshot, StorySummary, Teller } from '../types'
import { useInteractiveAgentCommands, type StoryStageRuntimeUpdater } from '../use-interactive-agent-commands'
import { useStorySpeech } from '../use-story-speech'
import { branchCreationSourceFromMessage, branchCreationSourceFromTurn, type BranchCreationSource } from './branching/model'
import { NewStorySetupPanel } from './NewStorySetupPanel'
import { StoryPicker } from './StoryPicker'
import { TurnNavigator } from './TurnNavigator'
import { StoryAmbientPlayback } from './story-stage/StoryAmbientPlayback'
import { buildStoryStageCommandMenu } from './story-stage/story-stage-commands'
import { useLiveTurnIdentity } from './story-stage/story-stage-timeline-consumer'
import { StoryStageArtwork } from './story-stage/StoryStageArtwork'
import { StoryStageComposer } from './story-stage/StoryStageComposer'
import { useStagePreferences } from './story-stage/use-stage-preferences'
import { useStoryHistoryWindow } from './story-stage/use-story-history-window'
import { useStoryImages } from './story-stage/use-story-images'
import { useStoryStageMessages } from './story-stage/use-story-stage-messages'
import { useStoryStageRuntime } from './story-stage/use-story-stage-runtime'
import { parseInlineStyleScenes, storyStageSnapshotKey } from './story-stage/utils'
import { DEFAULT_STORY_STATE_DISPLAY, type StoryStateDisplayPreference } from './story-state/display-preference'
import { actorFieldEntries, actorName, actorTemplate, buildStoryStateModel, humanizeStateKey } from './story-state/model'
import { StateDetailsDialog } from './story-state/StateDetailsDialog'
import { StoryStateLedger } from './story-state/StoryStateLedger'

const DEFAULT_READING_FONT_SIZE = 18
const EMPTY_STAGE_RUN = emptyStoryStageRun()
const EMPTY_STYLE_SCENES: string[] = []
const INPUT_TEXT_STYLE: CSSProperties = { fontSize: `min(var(--nova-reading-font-size, ${DEFAULT_READING_FONT_SIZE}px), 16px)`, lineHeight: 1.35, fontFamily: 'var(--nova-reading-font-family)' }
const noop = () => undefined

export interface StoryStageProps {
  active?: boolean
  projectId: string
  workspace?: string
  styleSceneSuggestions?: string[]
  stories?: StorySummary[]
  story?: StorySummary
  tellers?: Teller[]
  planningTemplates?: GamePlanningTemplate[]
  imagePresets?: ImagePreset[]
  storyId: string
  branchId: string
  snapshot: Snapshot | null
  snapshotLoading?: boolean
  loreEmpty?: boolean
  loreItems?: LoreItem[]
  bookOpeningPresets?: BookOpeningPreset[]
  directorPanelVisible?: boolean
  stateDisplayPreference?: StoryStateDisplayPreference
  onStorySelect?: (storyId: string) => void
  onStoryCreate?: (input: StoryCreateInput) => StorySummary | void | Promise<StorySummary | void>
  onStorySetupUpdate?: (input: StoryCreateInput) => void | Promise<void>
  onStoryDelete?: (storyIds: string[]) => void | Promise<void>
  onStoryRename?: (storyId: string, title: string) => void | Promise<void>
  onRequestLoreInit?: () => void
  onOpenDirectorConfig?: () => void
  onToggleDirectorPanel?: () => void
  onRequestCreateBranch?: (source: BranchCreationSource) => void
  onStateDisplayPreferenceChange?: (value: StoryStateDisplayPreference) => void
  onTurnPersisted?: (event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => Snapshot | void
  onDone: (options?: { silent?: boolean }) => void | Promise<Snapshot | void>
}

export function StoryStage({
  active = true, projectId, workspace, styleSceneSuggestions = [], stories = [], story, tellers = [],
  planningTemplates = [], imagePresets = [], storyId, branchId, snapshot, snapshotLoading = false,
  loreItems = [], bookOpeningPresets = [], directorPanelVisible = true,
  stateDisplayPreference = DEFAULT_STORY_STATE_DISPLAY, onStorySelect = noop, onStoryCreate = noop,
  onStorySetupUpdate = noop, onStoryDelete = noop, onStoryRename, onRequestLoreInit, onOpenDirectorConfig,
  onToggleDirectorPanel, onRequestCreateBranch, onStateDisplayPreferenceChange = noop, onTurnPersisted = noop, onDone,
}: StoryStageProps) {
  const navigation = useToolNavigation()
  const { t } = useTranslation()
  const gameStories = useGameStories()
  const [localCreating, setLocalCreating] = useState(false)
  const creatingStory = gameStories?.creating ?? localCreating
  const setCreatingStory = gameStories?.setCreating ?? setLocalCreating
  const imageConfigured = useImageModelConfigured(projectId)
  const isMobile = useIsMobile()

  const resolvedBranchId = branchId || snapshot?.branch_id || 'main'
  const conversationBinding = useMemo<ConversationConfigBinding | undefined>(
    () => (storyId ? { mode: 'interactive', project_id: projectId, story_id: storyId, branch_id: resolvedBranchId } : undefined),
    [projectId, resolvedBranchId, storyId],
  )
  const setupBinding = useMemo<ConversationConfigBinding | undefined>(
    () => (creatingStory ? { mode: 'interactive', project_id: projectId } : conversationBinding),
    [conversationBinding, creatingStory, projectId],
  )
  const conversationConfig = useConversationConfig(setupBinding)
  const approvalReady = conversationConfig.initialized && !conversationConfig.saving

  const storyStateModel = useMemo(() => buildStoryStateModel(snapshot), [snapshot])
  const stageNarrativeRef = useRef<HTMLElement>(null)
  const { preferences: loreLensPrefs } = useLoreLensPreferences()
  const loreMatcher = useMemo(
    () => createLoreEntityMatcher(loreItems, { enabled: loreLensPrefs.loreLensEnabled, matchKeywords: loreLensPrefs.loreLensMatchKeywords }),
    [loreItems, loreLensPrefs.loreLensEnabled, loreLensPrefs.loreLensMatchKeywords],
  )
  const getLoreActorSummary = useCallback((item: LoreItem): string | null => {
    if (item.type !== 'character' || !storyStateModel.actors.length) return null
    const targetName = item.name.trim().toLowerCase()
    const protagonistLoreId = story?.protagonist?.mode === 'lore' ? story.protagonist.source_lore_item_id : undefined
    const matched = storyStateModel.actors.find(([actorId, actor]) =>
      actorId === 'protagonist' && protagonistLoreId ? protagonistLoreId === item.id : actorName(actorId, actor).trim().toLowerCase() === targetName)
    if (!matched) return null
    const [, actor] = matched
    const entries = actorFieldEntries(actor, actorTemplate(actor, snapshot?.actor_state_schema)?.fields)
      .filter(({ value }) => typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean')
      .map(({ field, value }) => `${humanizeStateKey(field.name)}: ${String(value).trim()}`)
      .filter((part) => !part.endsWith(': '))
      .slice(0, 3)
    return entries.length ? entries.join(' · ') : null
  }, [snapshot?.actor_state_schema, story?.protagonist, storyStateModel.actors])

  const draftKey = projectId && conversationBinding ? JSON.stringify(['game', projectId, storyId, resolvedBranchId]) : undefined
  const draft = useComposerDraft(draftKey, Boolean(draftKey))
  const [styleSelection, setStyleSelection] = useState<{ stageKey: string; scenes: string[] }>()
  const [styleSceneQuery, setStyleSceneQuery] = useState<string | null>(null)
  const [showSkillCommands, setShowSkillCommands] = useState(false)
  const [skillCommandQuery, setSkillCommandQuery] = useState<string | null>(null)
  const [activeSkillCommandIndex, setActiveSkillCommandIndex] = useState(0)
  const [inputFloatHeight, setInputFloatHeight] = useState(0)
  const [messageScroller, setMessageScroller] = useState<HTMLElement | null>(null)
  const [scrollbarWidth, setScrollbarWidth] = useState(0)
  const inputRef = useRef<ComposerTokenInputHandle | null>(null)
  const inputFloatRef = useRef<HTMLDivElement | null>(null)
  const skillCommands = useSkillCommands({ agentKey: 'interactive_story', projectId })

  const snapshotKey = storyStageSnapshotKey(storyId, branchId, snapshot)
  const stageKey = `${workspace || 'current'}:${storyId || 'none'}:${resolvedBranchId}`
  const styleScenes = styleSelection?.stageKey === stageKey ? styleSelection.scenes : EMPTY_STYLE_SCENES
  const { displaySnapshot, historyWindow, prependPage: prependHistoryPage, resetToLatest: resetHistoryToLatest, loadExecutionDetails } = useStoryHistoryWindow(stageKey, snapshot)
  const speech = useStorySpeech({ owner: stageKey, story, snapshot: displaySnapshot, active })
  const [historyLoading, setHistoryLoading] = useState(false)
  const historyStageRef = useRef(stageKey)
  const followLatestRef = useRef(historyWindow.followLatest)
  followLatestRef.current = historyWindow.followLatest
  useLayoutEffect(() => { historyStageRef.current = stageKey; setHistoryLoading(false) }, [stageKey])

  const stageRun = useInteractiveStore((s) => s.storyStageRuns[stageKey] || EMPTY_STAGE_RUN)
  const setStoryStageRun = useInteractiveStore((s) => s.setStoryStageRun)
  const clearStoryStageRun = useInteractiveStore((s) => s.clearStoryStageRun)
  const { streaming, activityContent, liveMessages, rewindTurnId } = stageRun
  const branchTerminal = snapshot?.current_turn?.terminal_outcome?.terminal === true

  const [replyEditTarget, setReplyEditTarget] = useState<{ turnId: string; branchId: string; initialContent: string; expectedNarrative: string } | null>(null)
  const [turnEdit, setEditingTurn] = useState<{ stageKey: string; id: string; content: string } | null>(null)
  const editingTurn = turnEdit?.stageKey === stageKey ? turnEdit : null
  const input = editingTurn?.content ?? draft.text
  const [switchingVersionTurnId, setSwitchingVersionTurnId] = useState<string | null>(null)
  const [hotChoicesExpanded, setHotChoicesExpanded] = useState(false)
  const [pendingOpeningStoryId, setPendingOpeningStoryId] = useState('')
  const [contextAnalysisOpen, setContextAnalysisOpen] = useState(false)
  const [tokenUsageOpen, setTokenUsageOpen] = useState(false)
  const [contextAnalysisState, setContextAnalysisState] = useState<{ loading: boolean; error: string | null; analysis: ContextAnalysis | null }>({ loading: false, error: null, analysis: null })
  const [activeSubAgentSessionKey, setActiveSubAgentSessionKey] = useState('')
  const [activeTurnAnchorId, setActiveTurnAnchorId] = useState('')
  const [textHidden, setTextHidden] = useState(false)
  const [turnScrollRequest, setTurnScrollRequest] = useState<TurnScrollRequest>()

  const clearComposerMenus = useCallback(() => {
    setStyleSceneQuery(null); setShowSkillCommands(false); setSkillCommandQuery(null); setActiveSkillCommandIndex(0)
  }, [])

  useEffect(() => { setTextHidden(false); setReplyEditTarget(null); setEditingTurn(null); setStyleSelection(undefined); clearComposerMenus() }, [clearComposerMenus, stageKey])
  useEffect(() => {
    if (!textHidden) return
    const restore = (e: KeyboardEvent) => { if (e.key === 'Escape') setTextHidden(false) }
    window.addEventListener('keydown', restore)
    return () => window.removeEventListener('keydown', restore)
  }, [textHidden])

  const previousSnapshotKeyRef = useRef(snapshotKey)
  const stagePreferences = useStagePreferences(projectId)
  const stageTextStyle = useMemo<CSSProperties>(
    () => ({ fontSize: `var(--nova-reading-font-size, ${DEFAULT_READING_FONT_SIZE}px)`, lineHeight: stagePreferences.lineHeight, fontFamily: 'var(--nova-reading-font-family)' }),
    [stagePreferences.lineHeight],
  )

  const updateStageRun = useCallback((updater: Partial<StoryStageRunState> | ((c: StoryStageRunState) => StoryStageRunState)) => setStoryStageRun(stageKey, updater), [setStoryStageRun, stageKey])
  const setStageRuntime = useCallback((runtime: StoryStageRuntimeUpdater) => updateStageRun((c) => ({ ...c, runtime: typeof runtime === 'function' ? runtime(c.runtime) : runtime })), [updateStageRun])
  const readStageRuntime = useCallback(() => useInteractiveStore.getState().storyStageRuns[stageKey]?.runtime || EMPTY_STAGE_RUN.runtime, [stageKey])
  const setStageLiveMessages = useCallback((updater: AgentUIMessage[] | ((c: AgentUIMessage[]) => AgentUIMessage[])) => updateStageRun((c) => ({ ...c, liveMessages: typeof updater === 'function' ? updater(c.liveMessages) : updater })), [updateStageRun])
  const setStageActivity = useCallback((activityContent: string) => updateStageRun({ activityContent }), [updateStageRun])

  const interactiveAgentCommands = useInteractiveAgentCommands({ storyId, branchId, readRuntime: readStageRuntime, onRuntimeChange: setStageRuntime })
  const liveTurn = useLiveTurnIdentity(setStageLiveMessages)
  const currentTurnPersisted = liveTurn.isCurrentTurnPersisted(snapshot?.current_turn?.id || '')
  const storyImages = useStoryImages({ stageKey, storyId, branchId, snapshot, t, onDone, setActivity: setStageActivity })
  const liveTurnNavigationAnchorId = `live:${stageKey}`

  const { agentMessages, tokenUsageMessages, turnNavigationItems, turnsById } = useStoryStageMessages({
    pendingAsk: stageRun.runtime.pendingAsk, snapshot: displaySnapshot, rewindTurnId, liveMessages, streaming,
    stageKey, liveTurnNavigationAnchorId, optimisticInteractiveImages: storyImages.optimisticImages,
    belongsToStage: liveTurn.belongsToStage, renderKeyFor: liveTurn.renderKeyFor,
  })
  const { commands: filteredSkillCommands, builtInItems: filteredBuiltInCommandItems, skillItems: filteredSkillCommandItems } = useMemo(
    () => buildStoryStageCommandMenu(skillCommandQuery, skillCommands, { compactDescription: t('chat.command.compact.desc'), compactHint: t('chat.command.compact.hint') }),
    [skillCommandQuery, skillCommands, t],
  )

  useEffect(() => {
    if (previousSnapshotKeyRef.current === snapshotKey || streaming) return
    previousSnapshotKeyRef.current = snapshotKey
    setStageActivity('')
    if (liveMessages.length > 0) clearStoryStageRun(stageKey)
  }, [clearStoryStageRun, liveMessages.length, setStageActivity, snapshotKey, stageKey, streaming])

  useEffect(() => { if (activeSkillCommandIndex >= filteredSkillCommands.length) setActiveSkillCommandIndex(0) }, [activeSkillCommandIndex, filteredSkillCommands.length])
  useEffect(() => { setHotChoicesExpanded(false) }, [snapshotKey])

  const handleTurnNavigationSelect = useCallback((anchorId: string) => {
    setActiveTurnAnchorId(anchorId)
    setTurnScrollRequest((cur) => ({ anchorId, requestId: (cur?.requestId || 0) + 1 }))
  }, [])

  useEffect(() => {
    const fallback = turnNavigationItems[turnNavigationItems.length - 1]?.anchorId || ''
    setActiveTurnAnchorId((cur) => (cur && turnNavigationItems.some((item) => item.anchorId === cur) ? cur : fallback))
  }, [turnNavigationItems])

  const hotChoices = useMemo(
    () => (snapshot?.current_turn?.turn_result?.choices || snapshot?.current_turn?.hot_state?.choices || []).map((c) => c.trim()).filter(Boolean),
    [snapshot?.current_turn?.hot_state?.choices, snapshot?.current_turn?.turn_result?.choices],
  )
  const canUseHotChoices = hotChoices.length > 0 && !branchTerminal && !streaming && !editingTurn && Boolean(storyId)
  const showHotChoices = canUseHotChoices && hotChoicesExpanded

  const loadHistoryThroughTurn = useCallback(async (targetIndex?: number) => {
    if (!storyId || !historyWindow.beforeCursor || historyLoading) return
    setHistoryLoading(true)
    try {
      let cursor = historyWindow.beforeCursor
      let turnStart = historyWindow.turnStart
      do {
        const page = await getInteractiveHistoryPage(storyId, resolvedBranchId, cursor)
        if (historyStageRef.current !== stageKey) return
        prependHistoryPage(page)
        turnStart -= page.turns.length
        if (targetIndex !== undefined && targetIndex >= turnStart) {
          const turn = page.turns[targetIndex - turnStart]
          if (turn) handleTurnNavigationSelect(turn.id)
          break
        }
        cursor = page.before_cursor || ''
      } while (targetIndex !== undefined && cursor)
    } catch (error) {
      console.error('[interactive-stage] load earlier story history failed', error)
      setStageLiveMessages((cur) => [...cur, errorMessage(error instanceof Error ? error.message : t('chat.history.loadEarlierFailed'))])
    } finally {
      if (historyStageRef.current === stageKey) setHistoryLoading(false)
    }
  }, [handleTurnNavigationSelect, historyLoading, historyWindow.beforeCursor, historyWindow.turnStart, prependHistoryPage, resolvedBranchId, setStageLiveMessages, stageKey, storyId, t])

  const latestTurnID = snapshot?.current_turn?.id || snapshot?.turns?.at(-1)?.id || ''
  const canMutateStoryView = useCallback((view: AgentMessageView) => !view.metadata.turn_id || !latestTurnID || view.metadata.turn_id === latestTurnID, [latestTurnID])

  const syncInputFloatHeight = useCallback(() => {
    const el = inputFloatRef.current
    if (!el) return
    const next = Math.ceil(el.getBoundingClientRect().height)
    setInputFloatHeight((cur) => (cur === next ? cur : next))
  }, [])

  useLayoutEffect(() => {
    const sync = () => setScrollbarWidth(messageScroller ? messageScroller.offsetWidth - messageScroller.clientWidth : 0)
    sync()
    if (!messageScroller || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(sync)
    observer.observe(messageScroller)
    return () => observer.disconnect()
  }, [messageScroller])

  useLayoutEffect(() => { syncInputFloatHeight() }, [editingTurn, hotChoices.length, input, showHotChoices, stageRun.runtime.queue.length, syncInputFloatHeight])
  useEffect(() => {
    const el = inputFloatRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(syncInputFloatHeight)
    observer.observe(el)
    return () => observer.disconnect()
  }, [syncInputFloatHeight])

  const { commandSubmitting, deleteQueuedCommand, queueActionPendingCommandID, send, steerQueuedCommand, stop, suspend, resumeTask, abandonPendingTurn } = useStoryStageRuntime({
    stageKey, storyId, branchId, input, editingTurnId: editingTurn?.id, styleScenes, streaming, branchTerminal,
    blocked: !approvalReady || (streaming && !supportsRuntimeOperation(conversationConfig.snapshot, 'queue')),
    stageRun, liveTurnNavigationAnchorId, t, interactiveAgentCommands, liveTurn, storyImages,
    readStageRuntime, setStageRuntime, updateStageRun, setMessages: setStageLiveMessages,
    onSubmissionAccepted: speech.stop,
    onTurnPersisted: (event, options) => {
      speech.onPersisted(event, options)
      const applied = onTurnPersisted(event, options)
      return followLatestRef.current ? applied : undefined
    },
    onDone,
  })

  const submitComposer = (options?: InputAreaSendOptions) => send({
    attachments: options?.attachments,
    onSubmissionAccepted: () => {
      options?.onSubmissionAccepted?.()
      if (editingTurn) setEditingTurn((c) => (c === editingTurn ? null : c))
      else if (!draft.accept()) return
      if (historyStageRef.current !== stageKey) return
      setStyleSelection((c) => (c === styleSelection ? undefined : c))
      clearComposerMenus()
    },
  })

  useEffect(() => {
    if (!pendingOpeningStoryId || pendingOpeningStoryId !== storyId || snapshot?.story_id !== storyId || snapshotLoading || streaming || !approvalReady) return
    if ((snapshot.turn_count || 0) > 0 || agentMessages.length > 0) { setPendingOpeningStoryId(''); return }
    void send({ startOpening: true }).then((started) => {
      if (!started) console.warn('[story-setup] Story was created but opening generation did not start', { storyId })
      setPendingOpeningStoryId('')
    })
  }, [agentMessages.length, approvalReady, pendingOpeningStoryId, send, snapshot?.story_id, snapshot?.turn_count, snapshotLoading, storyId, streaming])

  const analyzeCurrentContext = async (rawMessage: string) => {
    const message = rawMessage.trim()
    if (!message || !storyId || streaming) return
    setContextAnalysisState({ loading: true, error: null, analysis: null })
    try {
      const analysis = await analyzeInteractiveContext({ mode: 'story', story_id: storyId, branch: branchId, message, style_scenes: Array.from(new Set([...styleScenes, ...parseInlineStyleScenes(message)])) })
      setContextAnalysisState({ loading: false, error: null, analysis })
    } catch (e) {
      setContextAnalysisState({ loading: false, error: (e as Error).message, analysis: null })
    }
  }

  const switchMessageVersion = async (view: AgentMessageView, direction: -1 | 1) => {
    const turnId = view.metadata.turn_id
    if (!turnId || !storyId || streaming || switchingVersionTurnId) return
    const versions = view.metadata.turn_versions || []
    const currentIndex = view.metadata.turn_version_index ?? versions.findIndex((v) => v.current)
    const nextVersion = versions[currentIndex + direction]
    if (!nextVersion) return
    speech.stop()
    setSwitchingVersionTurnId(turnId)
    setStageActivity(t(direction > 0 ? 'storyStage.activity.switchNewer' : 'storyStage.activity.switchOlder'))
    try {
      await switchInteractiveTurnVersion(storyId, { branch_id: branchId, turn_id: turnId, version_turn_id: nextVersion.turn_id })
      clearStoryStageRun(stageKey)
      await onDone()
    } catch (error) {
      setStageLiveMessages((prev) => [...prev, errorMessage(error instanceof Error ? error.message : t('storyStage.activity.switchFailed'))])
    } finally {
      setSwitchingVersionTurnId(null)
      setStageActivity('')
    }
  }

  const startEditingView = (view: AgentMessageView) => {
    const turnId = view.metadata.turn_id
    if (!turnId || streaming) return
    const content = agentViewContent(view)
    setEditingTurn({ stageKey, id: turnId, content })
    setShowSkillCommands(false); setActiveSkillCommandIndex(0)
    window.requestAnimationFrame(() => { inputRef.current?.focus(); inputRef.current?.setSelectionRange(content.length, content.length) })
  }

  const startEditingAssistantReply = (view: AgentMessageView) => {
    if (streaming || storyImages.generatingTurnId || switchingVersionTurnId) return
    const turn = view.metadata.turn_id ? turnsById.get(view.metadata.turn_id) : undefined
    if (!turn) return
    speech.stop()
    setReplyEditTarget({ turnId: turn.id, branchId: turn.branch_id || branchId, initialContent: sanitizeStoredNarrative(turn.narrative), expectedNarrative: turn.narrative })
  }

  const committedTurnCount = Math.max(story?.turn_count || 0, snapshot?.turn_count || 0, snapshot?.turns?.length || 0)

  const regenerateView = (view: AgentMessageView) => {
    if (streaming) return
    const turnId = view.metadata.turn_id
    if (!turnId) {
      if (stageRun.runtime.phase === 'suspended') { void resumeTask(); return }
      const liveUser = [...liveMessages].reverse().find((item) => item.kind === 'user')
      const source = stageRun.retryMessage || (liveUser ? agentMessageDisplayText(liveUser) : '')
      if (!source.trim()) { if (committedTurnCount === 0) void send({ startOpening: true }); return }
      void send({ message: source, rewindTurnId: stageRun.rewindTurnId })
      return
    }
    void send({ message: turnsById.get(turnId)?.user || agentViewContent(view), rewindTurnId: turnId })
  }

  const selectSkillCommand = (name: string) => {
    const command = filteredSkillCommands.find((item) => item.name === name)
    if (command?.builtIn) inputRef.current?.replaceActiveTriggerText(`/${name} `)
    else inputRef.current?.replaceActiveTriggerWithToken({ kind: 'skill', value: name, label: name })
    setShowSkillCommands(false); setSkillCommandQuery(null); setActiveSkillCommandIndex(0)
    inputRef.current?.focus()
  }

  const selectStyleScene = (scene: string) => {
    inputRef.current?.replaceActiveTriggerWithToken({ kind: 'style', value: scene, label: scene })
    setStyleSelection((c) => ({ stageKey, scenes: Array.from(new Set([...(c?.stageKey === stageKey ? c.scenes : []), scene])) }))
    setStyleSceneQuery(null)
    inputRef.current?.focus()
  }

  const selectHotChoice = (choice: string) => {
    draft.setText(choice)
    setShowSkillCommands(false); setSkillCommandQuery(null); setActiveSkillCommandIndex(0); setHotChoicesExpanded(false)
    window.requestAnimationFrame(() => { inputRef.current?.focus(); inputRef.current?.setSelectionRange(choice.length, choice.length) })
  }

  const waitingToStartOpening = Boolean(pendingOpeningStoryId) && pendingOpeningStoryId === storyId
  const openingRuntimeActive = streaming || Boolean(stageRun.runtime.operationId) || Boolean(stageRun.runtime.pendingInterruptionId)
    || stageRun.runtime.recoveryPaused || stageRun.runtime.queue.length > 0 || Boolean(stageRun.retryMessage) || liveMessages.length > 0
  const storySetupVisible = creatingStory || (!waitingToStartOpening && !snapshotLoading && committedTurnCount === 0 && !openingRuntimeActive)

  const presentationTurn = streaming ? snapshot?.current_turn : turnsById.get(activeTurnAnchorId) ?? displaySnapshot?.current_turn
  const presentation = visibleStoryPresentation(presentationTurn?.turn_result?.presentation, story?.presentation_settings)
  const hasStageArtwork = !storySetupVisible && Boolean(presentation.background || presentation.characters?.length)
  useEffect(() => { if (!hasStageArtwork) setTextHidden(false) }, [hasStageArtwork])
  const presentationTurnIndex = displaySnapshot?.turns.findIndex((turn) => turn.id === presentationTurn?.id) ?? -1
  const previousPresentationTurnId = presentationTurnIndex > 0 ? displaySnapshot?.turns[presentationTurnIndex - 1]?.id : undefined
  const artworkOnly = textHidden && hasStageArtwork

  const pickerProps = gameStories?.picker ?? {
    stories, currentStoryId: storyId,
    onSelect: (id: string) => { setCreatingStory(false); setPendingOpeningStoryId(''); onStorySelect(id) },
    onCreate: () => { setPendingOpeningStoryId(''); setCreatingStory(true) },
    onDeleteStories: onStoryDelete, onRenameStory: onStoryRename,
  }
  const historyNavProps = { items: turnNavigationItems, activeAnchorId: activeTurnAnchorId, onSelect: handleTurnNavigationSelect, earlierCount: displaySnapshot?.turn_start || 0, loadingEarlier: historyLoading, onSelectEarlier: loadHistoryThroughTurn }

  const stageControls = (
    <>
      {isMobile ? (
        <TurnNavigator {...historyNavProps} renderTrigger={(openHistory) => <StoryPicker {...pickerProps} onOpenHistory={turnNavigationItems.length ? openHistory : undefined} />} />
      ) : <StoryPicker {...pickerProps} variant="compact" />}
      {isMobile && onToggleDirectorPanel && (
        <Button type="button" variant="ghost" size="icon" onClick={onToggleDirectorPanel} aria-label={t(directorPanelVisible ? 'storyStage.hideDirectorPanel' : 'storyStage.showDirectorPanel')} aria-expanded={directorPanelVisible} title={t('storyStage.directorPanel')}>
          <SlidersHorizontal />
        </Button>
      )}
      {hasStageArtwork && (
        <Button type="button" variant="ghost" size="icon-sm" aria-label={t(artworkOnly ? 'storyStage.presentation.showText' : 'storyStage.presentation.hideText')} title={t(artworkOnly ? 'storyStage.presentation.showText' : 'storyStage.presentation.hideText')} aria-pressed={artworkOnly} onClick={() => setTextHidden(!artworkOnly)}>
          {artworkOnly ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
        </Button>
      )}
      {artworkOnly && streaming && (
        <Button type="button" variant="ghost" size="icon-sm" aria-label={t('chat.runtime.abort')} disabled={commandSubmitting || stageRun.runtime.abortPending} onClick={() => void stop()}>
          <Square className="size-4" />
        </Button>
      )}
    </>
  )

  return (
    <ThemeOverrideContext value={stagePreferences.theme}>
      <main data-theme={stagePreferences.theme} className="relative flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-[var(--nova-surface-2)]" style={{ '--nova-story-text-max-width': `${stagePreferences.textMaxWidth}px`, '--nova-story-scrollbar-width': `${scrollbarWidth}px` } as CSSProperties}>
        {!storySetupVisible && <StoryStageArtwork key={`${projectId}:${stageKey}`} previousTurnId={previousPresentationTurnId} projectId={projectId} turn={presentationTurn} latest={historyWindow.followLatest && presentationTurn?.id === snapshot?.current_turn?.id} settings={story?.presentation_settings} textHidden={artworkOnly} scrimOpacity={stagePreferences.scrimOpacity} characterLayout={stagePreferences.characterLayout} characterSize={stagePreferences.characterSize} />}
        <div data-testid="story-stage-card" className="nova-story-stage-card relative flex min-h-0 flex-1 flex-col overflow-hidden">
          {isMobile ? (
            <MobileWorkspaceHeader route="interactive">{stageControls}</MobileWorkspaceHeader>
          ) : (
            <div className="nova-story-stage-header pointer-events-none absolute inset-x-0 top-2 z-[1] flex pl-3 pr-12">
              <div className="nova-story-stage-controls pointer-events-auto flex min-w-0 items-center gap-1 p-1">{stageControls}</div>
            </div>
          )}
          <div className="nova-story-speech-playback flex shrink-0 flex-col gap-2 px-3">
            <StoryAmbientPlayback key={stageKey} projectId={projectId} material={visibleStoryPresentation(snapshot?.current_turn?.turn_result?.presentation, story?.presentation_settings).ambient} turnId={snapshot?.current_turn?.id} previousTurnId={snapshot?.turns?.at(-2)?.id} active={active && !storySetupVisible} />
            <SpeechPlayback owner={stageKey} />
          </div>

          <div className="nova-story-stage-content flex min-h-0 flex-1 overflow-hidden" data-setup={storySetupVisible || undefined} data-artwork={hasStageArtwork ? 'true' : undefined} data-text-outline={stagePreferences.textOutline || undefined} style={{ visibility: artworkOnly ? 'hidden' : undefined }} inert={artworkOnly} aria-hidden={artworkOnly || undefined}>
            {!isMobile && <TurnNavigator {...historyNavProps} />}
            <section ref={stageNarrativeRef} className="relative flex min-h-0 min-w-0 flex-1 flex-col">
              {historyWindow.stageKey === stageKey && !historyWindow.followLatest && (
                <Button type="button" variant="secondary" size="sm" className="absolute right-4 top-3 z-30 shadow-md lg:top-12" onClick={resetHistoryToLatest}>
                  {t('storyStage.history.backToLatest')}
                </Button>
              )}
              {storySetupVisible ? (
                <GameStorySetup enabled={creatingStory || !story || (story.title_source === 'pending' && committedTurnCount === 0 && !openingRuntimeActive)}>
                  <NewStorySetupPanel
                    key={`${projectId}:${creatingStory ? 'new-story' : story?.id || 'new-story'}`}
                    projectId={projectId}
                    tellers={tellers}
                    planningTemplates={planningTemplates}
                    imagePresets={imagePresets}
                    loreItems={loreItems}
                    bookOpeningPresets={bookOpeningPresets}
                    conversationConfig={conversationConfig}
                    story={creatingStory ? undefined : story}
                    onRequestLoreInit={onRequestLoreInit}
                    onOpenPresets={onOpenDirectorConfig}
                    onCancel={() => setCreatingStory(false)}
                    onCreate={async (setupInput) => {
                      if (story && !creatingStory) {
                        await onStorySetupUpdate(setupInput)
                        const runtimeChanges: ConversationConfigChanges = {}
                        if (conversationConfig.snapshot?.profile_id !== setupInput.profile_id) runtimeChanges.profile_id = setupInput.profile_id
                        if (conversationConfig.snapshot?.thinking_level !== setupInput.thinking_level) runtimeChanges.thinking_level = setupInput.thinking_level
                        if (Object.keys(runtimeChanges).length && !(await conversationConfig.patch(runtimeChanges))) throw new Error(t('storyPicker.setup.model.saveFailed'))
                        if (!(await send({ startOpening: true }))) throw new Error(t('storyPicker.setup.startFailed'))
                      } else {
                        const created = await onStoryCreate(setupInput)
                        if (!created?.id) throw new Error(t('storyPicker.setup.startFailed'))
                        setPendingOpeningStoryId(created.id)
                      }
                      setCreatingStory(false)
                    }}
                  />
                </GameStorySetup>
              ) : (snapshotLoading || waitingToStartOpening) && agentMessages.length === 0 && !streaming ? (
                <LoadingState label={t('common.loading')} layout="conversation" className="h-full min-h-0 flex-1 bg-[var(--nova-surface-2)]" />
              ) : (
                <LoreLensContext.Provider value={loreMatcher}>
                  <MessageList
                    projectId={projectId}
                    attachmentScope={storyId ? { kind: 'story', id: storyId } : undefined}
                    messages={agentMessages}
                    onResolveAsk={async (view, action) => {
                      const askID = agentViewAskID(view)
                      const result = await resolveInteractiveAsk(storyId, branchId, askID, action)
                      const previous = agentViewAskInteraction(view)
                      if (previous && result.status !== 'pending') {
                        setStageLiveMessages((c) => [...c, createAgentDataMessage({ id: `ask:${askID}`, type: 'agent-ask', data: { ...previous, ...result } })])
                      }
                      interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId))
                      return result
                    }}
                    isStreaming={streaming}
                    activityContent={stageRun.runtime.recoveryPaused ? t('storyStage.activity.recoveryPaused') : activityContent}
                    highlightDialogue
                    contentClassName="nova-story-reading-column"
                    beforeContent={story && <StoryOpeningSummary key={story.id} story={story} />}
                    onScrollerChange={setMessageScroller}
                    scrollResetKey={`${storyId || 'none'}:${resolvedBranchId}`}
                    bottomPaddingClassName="pb-36"
                    bottomPaddingPx={inputFloatHeight > 0 ? inputFloatHeight + 20 : undefined}
                    hasEarlierMessages={historyWindow.stageKey === stageKey && historyWindow.hasMore}
                    isLoadingEarlierMessages={historyLoading}
                    onLoadEarlierMessages={() => loadHistoryThroughTurn()}
                    autoLoadEarlierMessages
                    onLoadExecutionDetails={loadExecutionDetails}
                    afterContentScroll="reveal-heading"
                    afterContent={historyWindow.followLatest && (!streaming || currentTurnPersisted) && storyStateModel.hasState && stateDisplayPreference !== 'director-only' ? (
                      <StoryStateLedger
                        animateEntrance={Boolean(liveTurn.renderKeyFor(snapshot?.current_turn?.id || '', 'assistant'))}
                        snapshot={snapshot}
                        actorLore={{ projectId, items: loreItems, protagonist: story?.protagonist, onOpenItem: navigation ? (id) => navigation.open({ kind: 'lore_item', id }) : undefined }}
                        displayPreference={stateDisplayPreference}
                        onDisplayPreferenceChange={onStateDisplayPreferenceChange}
                        detailsAction={(
                          <StateDetailsDialog projectId={projectId} loreItems={loreItems} protagonist={story?.protagonist} snapshot={snapshot} trigger={
                            <Button type="button" variant="ghost" size="sm" aria-label={t('storyStage.state.viewAll')}>
                              <Maximize2 data-icon="inline-start" />
                              <span className="story-state-ledger__details-label">{t('storyStage.state.viewAll')}</span>
                            </Button>
                          } />
                        )}
                      />
                    ) : undefined}
                    afterContentKey={snapshot?.current_turn?.id || ''}
                    messageStyle={stageTextStyle}
                    collapseTraceGroups
                    turnScrollRequest={turnScrollRequest}
                    onVisibleTurnAnchorChange={setActiveTurnAnchorId}
                    canMutateMessage={canMutateStoryView}
                    onEditMessage={startEditingView}
                    onEditAssistantReply={storyImages.generatingTurnId || switchingVersionTurnId ? undefined : startEditingAssistantReply}
                    onCreateBranch={onRequestCreateBranch ? (view) => {
                      const turnId = view.metadata.turn_id
                      if (!turnId) return
                      const turn = turnsById.get(turnId)
                      onRequestCreateBranch(turn ? branchCreationSourceFromTurn(turn, t('branchTimeline.nodeFallback')) : branchCreationSourceFromMessage(turnId, agentViewContent(view), t('branchTimeline.nodeFallback')))
                    } : undefined}
                    onRegenerateMessage={regenerateView}
                    onSwitchMessageVersion={(view, dir) => { void switchMessageVersion(view, dir) }}
                    onReadAloud={speech.configured ? (view) => { const turn = turnsById.get(view.metadata.turn_id || ''); if (turn) speech.read(turn) } : undefined}
                    onGenerateInteractiveImage={imageConfigured ? (view) => { void storyImages.generateForTurn(view.metadata.turn_id || '', 'manual', true) } : undefined}
                    generatingInteractiveImageTurnId={storyImages.generatingTurnId || undefined}
                    onOpenSubAgentSession={(view) => { const key = agentSubAgentSessionKey(view); if (key) setActiveSubAgentSessionKey(key) }}
                    activeRunId={stageRun.runtime.operationId}
                    activeSubAgentSessionKey={activeSubAgentSessionKey}
                  />
                </LoreLensContext.Provider>
              )}
              {loreLensPrefs.loreLensEnabled && !storySetupVisible && loreItems.length > 0 && (
                <LoreLensOverlay containerRef={stageNarrativeRef} projectId={projectId} items={loreItems} enabled editable={false} onOpenItem={navigation ? (id) => navigation.open({ kind: 'lore_item', id }) : undefined} getActorSummary={getLoreActorSummary} />
              )}
              {activeSubAgentSessionKey && (
                <div className="absolute inset-y-0 right-0 z-30 w-[min(420px,92vw)] border-l border-[var(--nova-border)] shadow-[var(--nova-shadow)]">
                  <AgentSubAgentSessionPanel projectId={projectId} messages={agentMessages} sessionKey={activeSubAgentSessionKey} onClose={() => setActiveSubAgentSessionKey('')} highlightDialogue messageStyle={stageTextStyle} />
                </div>
              )}
              <StoryStageComposer
                taskControls={<AgentTaskControls suspended={stageRun.runtime.phase === 'suspended'} pending={commandSubmitting || stageRun.runtime.abortPending} onResume={() => void resumeTask()} onAbort={() => void stop()} />}
                layout={{ projectId, creatingStory: storySetupVisible, isMobile, inputTextStyle: INPUT_TEXT_STYLE, workspace, inputFloatRef, inputRef, t, attachmentDraftKey: stageKey }}
                editor={{ input, editingTurn, draftStatus: editingTurn ? undefined : draft.status, styleScenes, styleSceneQuery, styleSceneSuggestions, showSkillCommands, activeSkillCommandIndex, skillCommands, filteredSkillCommands, filteredBuiltInCommandItems, filteredSkillCommandItems, clearMenus: clearComposerMenus, setActiveSkillCommandIndex }}
                story={{ storyId, branchTerminal, hotChoices, showHotChoices, canUseHotChoices }}
                runtime={{
                  streaming, approvalReady, conversationConfig,
                  abortPending: stageRun.runtime.abortPending, recoveryPaused: stageRun.runtime.recoveryPaused,
                  recoveryAbortAvailable: stageRun.runtime.recoveryAbortAvailable, pendingInterruptionId: stageRun.runtime.pendingInterruptionId,
                  phase: stageRun.runtime.phase, operationId: stageRun.runtime.operationId, connection: stageRun.runtime.connection,
                  commandSubmitting, queue: stageRun.runtime.queue, queueActionPendingCommandID,
                  onRuntimeChanged: async () => { if (storyId) interactiveAgentCommands.project(await getActiveInteractiveChat(storyId, branchId), 'disconnected') },
                }}
                dialogs={{
                  contextAnalysisOpen, contextAnalysisLoading: contextAnalysisState.loading, contextAnalysisError: contextAnalysisState.error, contextAnalysis: contextAnalysisState.analysis,
                  tokenUsageOpen, tokenUsageMessages, replyEditTarget, setContextAnalysisOpen, setTokenUsageOpen,
                  closeReplyEditor: () => setReplyEditTarget(null),
                  saveReply: async (narrative) => {
                    if (!replyEditTarget) return
                    await updateInteractiveTurnNarrative(storyId, replyEditTarget.turnId, { branch_id: replyEditTarget.branchId, narrative, expected_narrative: replyEditTarget.expectedNarrative })
                    await onDone({ silent: true })
                  },
                }}
                actions={{
                  abandonPendingTurn,
                  cancelEditing: () => { setEditingTurn(null); clearComposerMenus() },
                  selectHotChoice,
                  selectStyleScene,
                  selectSkillCommand,
                  handleInputChange: (nextVal, draftText) => {
                    if (editingTurn) setEditingTurn((c) => (c?.stageKey === stageKey && c.id === editingTurn.id ? { ...c, content: nextVal } : c))
                    else draft.setText(nextVal, draftText)
                  },
                  handleInputTriggerChange: (trigger: ComposerTrigger | null) => {
                    setSkillCommandQuery(trigger?.kind === 'slash' ? trigger.query : null)
                    setShowSkillCommands(trigger?.kind === 'slash')
                    setActiveSkillCommandIndex(0)
                    setStyleSceneQuery(trigger?.kind === 'style' ? trigger.query : null)
                  },
                  handleTokenRemove: (token: ComposerTokenSpec) => {
                    if (token.kind === 'style' && styleScenes.includes(token.value)) {
                      setStyleSelection((c) => (c?.stageKey === stageKey ? { stageKey, scenes: c.scenes.filter((s) => s !== token.value) } : c))
                    }
                  },
                  toggleHotChoices: () => { if (canUseHotChoices) setHotChoicesExpanded((v) => !v) },
                  openContextAnalysis: () => { setContextAnalysisOpen(true); void analyzeCurrentContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE) },
                  removeContextCompaction: async () => { await removeInteractiveContextCompaction(storyId, branchId); await onDone(); await analyzeCurrentContext(CONTEXT_ANALYSIS_SIMULATED_MESSAGE) },
                  send: submitComposer,
                  steerQueuedCommand,
                  deleteQueuedCommand,
                  stop: stageRun.runtime.recoveryPaused || stageRun.runtime.connection !== 'connected' || !supportsRuntimeOperation(conversationConfig.snapshot, 'pause') ? stop : suspend,
                }}
              />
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
          <BookOpen data-icon="inline-start" />
          <span className="min-w-0 flex-1">{t('storyStage.opening.title')}</span>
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
          {story.origin && (
            <div>
              <dt className="text-xs text-muted-foreground">{t('storyStage.opening.premise')}</dt>
              <dd className="whitespace-pre-wrap">{story.origin}</dd>
            </div>
          )}
          <div>
            <dt className="text-xs text-muted-foreground">{t('storyStage.opening.scene')}</dt>
            <dd className="whitespace-pre-wrap">{openingText}</dd>
          </div>
        </dl>
      </CollapsibleContent>
    </Collapsible>
  )
}

const errorMessage = (content: string) => createAgentDataMessage({ type: 'agent-error', data: { role: 'error', content } })

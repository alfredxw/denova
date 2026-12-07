import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import loadable from '@loadable/component'
import { BookCreationProvider } from './book-creation'
import { BookExportDialog, type BookExportTarget } from '@/components/Home/BookExportDialog'
import { BookStructureDialog } from '@/components/Home/BookStructureDialog'
import { ChapterRenumberDialog } from '@/components/workbench/outline/ChapterRenumberDialog'
import type { ManuscriptPathRename, ManuscriptRenumberPreview } from '@/lib/api'
import { PluginWorkspaceProvider } from '@/features/platform/PluginWorkspace'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { WRITING_COMPOSER_SETTING_DEFAULTS } from '@/components/Chat/AgentPanel'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { OutlineRevealRequest } from '@/components/workbench/outline/ChapterOutline'
import { getImagePresets, getInteractiveTellers } from '@/features/interactive/api'
import { useInteractiveStore } from '@/features/interactive/stores/interactive-store'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import type { BookRecord, ChapterIllustration, ChapterSummary, DocumentPreview, WorkspaceSearchResult } from '@/lib/api'
import { GLOBAL_RESOURCE_TARGET, projectResourceTarget } from '@/lib/api'
import { useIsMobile } from '@/hooks/useIsMobile'
import { usePersistedUserSettings } from '@/hooks/usePersistedUserSettings'
import { useLayeredSettingsDraft } from '@/features/settings/use-layered-settings-draft'
import { GLOBAL_SETTINGS_TARGET } from '@/features/settings/api'
import { applyReadingTypographySettings } from '@/features/settings/font-variables'
import { isLoreItemsPath } from '@/lib/workspace-path'
import { useWritingChangeReview } from '@/features/changes/use-writing-change-review'
import type { ReviewFeedbackBatch, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import { useDocumentReview } from '@/features/document-review/use-document-review'
import { useLoreCategories } from '@/features/lore/use-lore-categories'
import { loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from '@/features/lore/options'
import { tabKey } from './TabController'
import {
  EMPTY_REFERENCE_PANE_STATE,
  currentReferenceTarget,
  type WritingReferenceTarget,
} from './reference-pane-state'
import { WorkbenchShell } from './WorkbenchShell'
import { useWorkbenchRouteHost, WorkbenchRouteLayer, workbenchLoadingOptions } from './WorkbenchRouteHost'
import { flattenFileTree } from './workbench-utils'
import { useReviewFeedbackNavigation } from './use-review-feedback-navigation'
import { WritingSidebar } from './WritingSidebar'
import { IdeWritingInfoActions, WritingMainRoute } from './WritingMainRoute'
import { useWritingAgentPanel } from './use-writing-agent-panel'
import type { ModeRouterProps } from './ModeRouter.types'
import { SharedWorkbenchRoutes } from './SharedWorkbenchRoutes'
import { AgentChatWorkbenchRoute } from './AgentChatWorkbenchRoute'
import { ToolNavigationProvider, type ToolNavigationIntent, type ToolNavigationTarget } from '@/components/Chat/tool-navigation'
import { requestAutomationNavigation } from '@/features/automations/automation-navigation'
import { buildProjectFileTreeFromNodes } from '@/features/project-explorer/model'
import {
  TrajectoryNavigationProvider,
  type TrajectoryNavigationIntent,
  type TrajectoryNavigationTarget,
} from '@/features/trajectory/trajectory-navigation'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { recordRecentCommandId } from '@/features/command-palette/mru'
import { currentCommandTargetId, WorkbenchCommandPalette } from '@/features/command-palette/WorkbenchCommandPalette'
import type { InteractiveNavigationIntent } from '@/features/command-palette/types'

const WRITING_AGENT_INIT_EVENT = 'nova:writing-agent-init'
const PluginPageWorkspace = memo(loadable(() => import('@/features/platform/PluginPageWorkspace').then(module => ({ default: module.PluginPageWorkspace })), workbenchLoadingOptions))
const InteractiveLayout = memo(loadable(() => import('@/features/interactive/components/InteractiveLayout').then((module) => ({ default: module.InteractiveLayout })), workbenchLoadingOptions))
const SettingPanel = memo(loadable(() => import('@/features/interactive/components/SettingPanel').then((module) => ({ default: module.SettingPanel })), workbenchLoadingOptions))
const VersionPanel = memo(loadable(() => import('@/components/Versions/VersionPanel').then((module) => ({ default: module.VersionPanel })), workbenchLoadingOptions))
const EMPTY_CHAPTERS: ChapterSummary[] = []
const EMPTY_CHAPTER_PLANS: DocumentPreview[] = []
const EXTERNAL_CONTENT_CHANGE = { impact: 'content', origin: 'external' } satisfies WorkspaceChangeMetadata
const EXTERNAL_STRUCTURE_CHANGE = { impact: 'structure', origin: 'external' } satisfies WorkspaceChangeMetadata
function normalizeReadingFontSize(value: unknown) {
  const parsed = typeof value === 'number' ? value : Number(value)
  if (!Number.isFinite(parsed)) return 18
  return Math.min(28, Math.max(14, Math.round(parsed)))
}

export function ModeRouter(props: ModeRouterProps) {
  const isMobile = useIsMobile()
  const { t, i18n } = useTranslation()
  const {
    mode,
    lastCreationRoute,
    currentBookName,
    workspace,
    projectId,
    summary,
    currentChapter,
    isStreaming,
    sessionTransitionPending = false,
    isExecutionActive,
    runtimeProjection,
    abortPending,
    commandSubmitting,
    queueActionPendingCommandID,
    projectVisible,
    activityBarExpanded,
    rightPanel,
    settingsOpen,
    developerMode = false,
    interactiveRightVisible,
    novaDir,
    books,
    bookSortMode,
    tree,
    loading,
    selectedFile,
    fileDocument,
    fileDocuments,
    openTabs,
    activeTabKey,
    sidebarView,
    editorSearchIntent,
    saveSignal,
    editorAutoSaveEnabled,
    editorAutoSaveDelayMs,
    projectExplorerRefreshSignal,
    versionRefreshSignal,
    messages,
    sessions,
    activeSessionId,
    activityContent,
    references,
    loreReferences,
    loreItems,
    styleScenes,
    textSelections,
    writingAgentConversation,
    onWritingAgentConversationStateChange,
    onOpenWritingSubAgentSession,
    chatPlanMode,
    hasEarlierMessages,
    isLoadingEarlierHistory,
    notice,
    onSetMode,
    onToggleActivityBarExpanded,
    onToggleProjectVisible,
    onSetRightPanel,
    onToggleSettings,
    onCloseSettings,
    onToggleInteractiveRightPanel,
    onSwitchBook,
    onQuickSwitchBook,
    onBeforeWorkspaceSwitch,
    onBooksChange,
    onBookCreated,
    onOpenCharacterCardImport,
    onSetSidebarView,
    onSelectSearchResult,
    onSelectFile,
    onSetChapterConfirmed,
    onReferenceFile,
    onCreateItem,
    onDeleteItem,
    onInsertManuscriptItem,
    onDeleteManuscriptItem,
    onManuscriptRenumbered,
    onRunManuscriptMutation,
    onRenameItem,
    onCopyItem,
    onMoveItem,
    onRefreshWorkspace,
    onActivateTab,
    onCloseTab,
    onToggleTabPin,
    onMoveTab,
    onOpenLoreTab,
    onSaveCurrentFile,
    onEditorFlushHandlerChange,
    onWorkspaceChanged,
    onQuoteSelection,
    onCreateChatSession,
    onSwitchChatSession,
    onRenameChatSession,
    onDeleteChatSession,
    onLoadEarlierHistory,
    onRefreshChatHistory,
    onSend,
    onAnalyzeContext,
    onStop,
    onSuspend,
    onResumeTask,
    recoveryFailed,
    onRetryRecovery,
    onSteerQueuedCommand,
    onDeleteQueuedCommand,
    onEditQueuedCommand,
    onReferenceRemove,
    onLoreReferenceAdd,
    onLoreReferenceRemove,
    onStyleSceneAdd,
    onStyleSceneRemove,
    onTextSelectionRemove,
    onChatPlanModeChange,
    onChatPlanModeToggle,
    onApproveProposedPlan,
    onExitChatPlanMode,
    onSave,
    onContinueWriting,
    onOpenGlobalSearch,
    onSnapshotCreated,
    onDismissNotice,
    referencePaneState = EMPTY_REFERENCE_PANE_STATE,
    referenceFileLoadStatus = 'idle',
    onToggleReferencePane,
    onOpenReferenceTarget,
    onNavigateReferenceHistory,
    onSwapReferenceWithPrimary,
    onCloseReferencePane,
    onRetryReferenceFile,
    onRegisterWritingCenterWidthGetter,
  } = props
  // Keep conversion previews alive when responsive layout remounts the sidebar.
  const [structureBook, setStructureBook] = useState<Pick<BookRecord, 'project_id' | 'name'> | null>(null)
  const [renumberBook, setRenumberBook] = useState<Pick<BookRecord, 'project_id' | 'name'> | null>(null)
  const [exportBookTarget, setExportBookTarget] = useState<BookExportTarget | null>(null)
  const [manuscriptRenames, setManuscriptRenames] = useState<{ renames: readonly ManuscriptPathRename[]; nonce: number } | null>(null)
  const openBookStructure = useCallback(() => {
    setStructureBook({ project_id: projectId, name: currentBookName })
  }, [currentBookName, projectId])
  const openChapterRenumber = useCallback(() => {
    setRenumberBook({ project_id: projectId, name: currentBookName })
  }, [currentBookName, projectId])
  const openBookExport = useCallback((initialTargetPath?: string) => {
    setExportBookTarget({ project_id: projectId, name: currentBookName, initialTargetPath })
  }, [currentBookName, projectId])
  const handleRenumberApplied = useCallback(async (result: ManuscriptRenumberPreview) => {
    if (result.renames.length > 0) {
      setManuscriptRenames((prev) => ({ renames: result.renames, nonce: (prev?.nonce ?? 0) + 1 }))
    }
    await onManuscriptRenumbered?.(result)
  }, [onManuscriptRenumbered])
  const { categories: loreCategories } = useLoreCategories(projectId)
  const resourceTarget = useMemo(
    () => projectId.trim() ? projectResourceTarget(projectId) : GLOBAL_RESOURCE_TARGET,
    [projectId],
  )

  const notifyExternalContentChange = useCallback(
    (paths: string[]) => onWorkspaceChanged(paths, EXTERNAL_CONTENT_CHANGE),
    [onWorkspaceChanged],
  )
  const notifyExternalStructureChange = useCallback(
    (paths: string[]) => onWorkspaceChanged(paths, EXTERNAL_STRUCTURE_CHANGE),
    [onWorkspaceChanged],
  )

  const readingTypographyDraft = useLayeredSettingsDraft({
    target: GLOBAL_SETTINGS_TARGET,
    layer: 'user',
    sourcePrefix: 'editor-reading-typography',
  })
  const readingFontFamily = readingTypographyDraft.draft.reading_font_family?.trim()
    || readingTypographyDraft.layered?.effective.reading_font_family?.trim()
    || 'apple-system'
  const readingFontSize = normalizeReadingFontSize(
    readingTypographyDraft.draft.reading_font_size
      ?? readingTypographyDraft.layered?.effective.reading_font_size,
  )
  const updateReadingFontFamily = useCallback((fontFamily: string) => {
    applyReadingTypographySettings({ readingFont: fontFamily, readingFontSize })
    readingTypographyDraft.setDraft((current) => ({ ...current, reading_font_family: fontFamily }))
  }, [readingFontSize, readingTypographyDraft.setDraft])
  const updateReadingFontSize = useCallback((fontSize: number) => {
    const normalized = normalizeReadingFontSize(fontSize)
    applyReadingTypographySettings({ readingFont: readingFontFamily, readingFontSize: normalized })
    readingTypographyDraft.setDraft((current) => ({ ...current, reading_font_size: normalized }))
  }, [readingFontFamily, readingTypographyDraft.setDraft])
  const activeTab = openTabs.find((tab) => tabKey(tab) === activeTabKey) ?? null
  const projectFileTree = useMemo(() => buildProjectFileTreeFromNodes(tree), [tree])
  const ideContext = useMemo(() => ({
    currentFile: selectedFile || undefined,
    openFiles: openTabs.flatMap((tab) => tab.kind === 'file' ? [tab.path] : []),
  }), [openTabs, selectedFile])
  const versionsVisible = mode === 'versions'
  const commandOpen = useWorkspaceStore((state) => state.commandOpen)
  const setCommandOpen = useWorkspaceStore((state) => state.setCommandOpen)
  const setInteractiveSubmode = useInteractiveStore((state) => state.setSubmode)
  const activeStoryId = useInteractiveStore((state) => state.currentStoryId)
  const [tellers, setTellers] = useState<Teller[]>([])
  const [imagePresets, setImagePresets] = useState<ImagePreset[]>([])
  const [illustrationInsertSignal, setIllustrationInsertSignal] = useState<{ illustration: ChapterIllustration; nonce: number } | null>(null)
  const [outlineRevealRequest, setOutlineRevealRequest] = useState<OutlineRevealRequest | null>(null)
  const [searchQueryIntent, setSearchQueryIntent] = useState<{ query: string; nonce: number } | null>(null)
  const [interactiveNavigationIntent, setInteractiveNavigationIntent] = useState<InteractiveNavigationIntent | null>(null)
  const [toolNavigationIntent, setToolNavigationIntent] = useState<ToolNavigationIntent | null>(null)
  const [activeLoreId, setActiveLoreId] = useState<string | null>(null)
  const [trajectoryNavigationIntent, setTrajectoryNavigationIntent] = useState<TrajectoryNavigationIntent | null>(null)
  const toolNavigationNonceRef = useRef(0)
  const trajectoryNavigationNonceRef = useRef(0)
  const interactiveNavigationNonceRef = useRef(0)
  const loreLibraryFlushHandlerRef = useRef<EditorFlushHandler | null>(null)
  const agentChatFlushHandlerRef = useRef<EditorFlushHandler | null>(null)
  const pluginPageFlushHandlerRef = useRef<EditorFlushHandler | null>(null)
  const handlePluginPageFlushHandlerChange = useCallback((handler: EditorFlushHandler | null) => {
    pluginPageFlushHandlerRef.current = handler
  }, [])
  // The router is the lifecycle owner: the settings lane survives AgentPanel close/unmount.
  const composerSettings = usePersistedUserSettings({ workspace, defaults: WRITING_COMPOSER_SETTING_DEFAULTS })
  const flushComposerSettings = composerSettings.flushPending

  const flushComposerSettingsBestEffort = useCallback(() => {
    void flushComposerSettings().then((saved) => {
      if (saved) return
      toast.warning(t('common.autosave.preferencesPending'), {
        description: t('common.autosave.preferencesPendingDetail'),
      })
    }).catch((error) => {
      console.warn('[ModeRouter.tsx] preference autosave flush failed during navigation; pending edits remain owned', { error })
      toast.warning(t('common.autosave.preferencesPending'), {
        description: t('common.autosave.preferencesPendingDetail'),
      })
    })
  }, [flushComposerSettings, t])

  const flushLoreLibraryDraft = useCallback(async (): Promise<boolean> => {
    const handler = loreLibraryFlushHandlerRef.current
    return handler ? handler() : true
  }, [])
  const handleLoreLibraryFlushHandlerChange = useCallback((handler: EditorFlushHandler | null) => {
    loreLibraryFlushHandlerRef.current = handler
  }, [])
  const flushAgentChatDrafts = useCallback(async (): Promise<boolean> => {
    const handler = agentChatFlushHandlerRef.current
    return handler ? handler() : true
  }, [])
  const handleAgentChatFlushHandlerChange = useCallback((handler: EditorFlushHandler | null) => {
    agentChatFlushHandlerRef.current = handler
  }, [])

  const flushBeforeWorkspaceSwitch = useCallback(async (): Promise<boolean> => {
    flushComposerSettingsBestEffort()
    if (!(await flushLoreLibraryDraft())) return false
    if (!(await flushAgentChatDrafts())) return false
    if (pluginPageFlushHandlerRef.current && !(await pluginPageFlushHandlerRef.current())) return false
    return onBeforeWorkspaceSwitch()
  }, [flushAgentChatDrafts, flushComposerSettingsBestEffort, flushLoreLibraryDraft, onBeforeWorkspaceSwitch])

  const bookCreation = useMemo(() => ({
    beforeCreate: flushBeforeWorkspaceSwitch,
    onCreated: onBookCreated,
  }), [flushBeforeWorkspaceSwitch, onBookCreated])

  const refreshAfterBookStructureChange = useCallback(async () => {
    await onBooksChange()
    await onSwitchBook(workspace)
  }, [onBooksChange, onSwitchBook, workspace])

  const quickSwitchBook = useCallback(async (path: string): Promise<boolean> => {
    flushComposerSettingsBestEffort()
    if (!(await flushLoreLibraryDraft())) return false
    if (!(await flushAgentChatDrafts())) return false
    if (pluginPageFlushHandlerRef.current && !(await pluginPageFlushHandlerRef.current())) return false
    return onQuickSwitchBook(path)
  }, [flushAgentChatDrafts, flushComposerSettingsBestEffort, flushLoreLibraryDraft, onQuickSwitchBook])

  useEffect(() => {
    setOutlineRevealRequest(null)
  }, [workspace])

  useEffect(() => {
    let cancelled = false
    if (!workspace) {
      setTellers([])
      setImagePresets([])
      return () => { cancelled = true }
    }
    Promise.all([getInteractiveTellers(), getImagePresets()])
      .then(([nextTellers, nextImagePresets]) => {
        if (!cancelled) {
          setTellers(nextTellers)
          setImagePresets(nextImagePresets)
        }
      })
      .catch(() => {
        if (!cancelled) {
          setTellers([])
          setImagePresets([])
        }
      })
    return () => { cancelled = true }
  }, [workspace])

  const loreReferenceLabels = useMemo(() => Object.fromEntries(loreItems.map((item) => [item.id, item.name])), [loreItems])
  const loreSuggestions = useMemo(() => loreItems.map((item) => ({
    value: item.id,
    label: item.name,
    description: t('planning.loreDescription', {
      type: loreCategories.find((category) => category.id === item.type)?.name || loreTypeLabel(item.type, t),
      importance: loreImportanceLabel(item.importance, t),
      loadMode: loreLoadModeLabel(item.load_mode, t),
      tags: item.tags?.length ? ` · ${item.tags.join(i18n.language.startsWith('zh') ? '、' : ', ')}` : '',
      brief: item.brief_description ? t('planning.loreBrief', { brief: item.brief_description }) : '',
    }),
  })), [i18n.language, loreItems, loreCategories, t])
  const loreEmpty = Boolean(workspace) && loreItems.length === 0
  const selectWorkspacePath = useCallback((path: string) => {
    if (isLoreItemsPath(path)) return onOpenLoreTab()
    return onSelectFile(path)
  }, [onOpenLoreTab, onSelectFile])
  const selectWorkspaceSearchResult = useCallback((result: WorkspaceSearchResult, query: string) => {
    if (isLoreItemsPath(result.path)) {
      void onOpenLoreTab()
      return
    }
    return onSelectSearchResult(result, query)
  }, [onOpenLoreTab, onSelectSearchResult])

  const openToolNavigationTarget = useCallback((target: ToolNavigationTarget) => {
    if (target.kind === 'workspace_file') {
      onSetMode('ide')
      if (target.search) {
        void selectWorkspaceSearchResult({ path: target.path, line: target.search.line, column: 1, preview: '', match_text: target.search.query }, target.search.query)
      } else {
        void selectWorkspacePath(target.path)
      }
      return
    }

    toolNavigationNonceRef.current += 1
    setToolNavigationIntent({ target, nonce: toolNavigationNonceRef.current })
    if (target.kind === 'lore_item') {
      const resolvedId = target.id
        ?? loreItems.find((item) => target.name && item.name.trim().toLowerCase() === target.name.trim().toLowerCase())?.id
        ?? null
      setActiveLoreId(resolvedId)
      onSetMode('lore')
      return
    }

    switch (target.resource) {
      case 'skill':
        onSetMode('skills')
        return
      case 'agent_profile':
        onSetMode('agents')
        return
      case 'automation':
        if (target.id) requestAutomationNavigation({ taskId: target.id, projectId, workspace })
        onSetMode('automations')
        return
      case 'style_reference':
      case 'narrative_style':
	case 'game_planning':
      case 'event_package':
      case 'rule_system':
      case 'state_system':
      case 'image_preset':
        onSetMode('presets')
        return
    }
  }, [loreItems, onSetMode, projectId, selectWorkspacePath, selectWorkspaceSearchResult, workspace])
  const toolNavigation = useMemo(() => ({ workspace, open: openToolNavigationTarget }), [openToolNavigationTarget, workspace])
  const openTrajectory = useCallback((target: TrajectoryNavigationTarget) => {
    if (!developerMode) return
    trajectoryNavigationNonceRef.current += 1
    setTrajectoryNavigationIntent({ ...target, nonce: trajectoryNavigationNonceRef.current })
    onSetMode('trajectory')
  }, [developerMode, onSetMode])
  const trajectoryNavigation = useMemo(() => ({
    enabled: developerMode,
    intent: trajectoryNavigationIntent,
    open: openTrajectory,
  }), [developerMode, openTrajectory, trajectoryNavigationIntent])

  const requestLoreInit = useCallback(() => {
    onSetMode('lore')
  }, [onSetMode])
  const requestWritingInit = useCallback(() => {
    onSetMode('ide')
    onSetRightPanel('ai')
    window.setTimeout(() => {
      window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, {
        detail: { prompt: t('writingAgent.initPrompt') },
      }))
    }, 0)
  }, [onSetMode, onSetRightPanel, t])
  const requestSkillsAgent = useCallback((prompt: string) => {
    onSetMode('ide')
    onSetRightPanel('ai')
    window.setTimeout(() => {
      window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, {
        detail: { prompt },
      }))
    }, 0)
  }, [onSetMode, onSetRightPanel])
  const revealCurrentChapterInOutline = useCallback((path: string) => {
    if (!projectVisible) onToggleProjectVisible()
    onSetSidebarView('outline')
    setOutlineRevealRequest((current) => ({ path, nonce: (current?.nonce || 0) + 1 }))
  }, [onSetSidebarView, onToggleProjectVisible, projectVisible])
  const revealFileInProject = useCallback(async (path: string) => {
    if (!projectVisible) onToggleProjectVisible()
    onSetSidebarView('files')
    await Promise.resolve(selectWorkspacePath(path))
  }, [onSetSidebarView, onToggleProjectVisible, projectVisible, selectWorkspacePath])
  const requestChapterIllustration = useCallback((chapterPath: string) => {
    const target = currentChapter?.path || chapterPath || selectedFile || ''
    if (!target) return
    onSetMode('ide')
    onSetRightPanel('ai')
    window.setTimeout(() => {
      window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, {
        detail: {
          autoSend: true,
          prompt: [
            '/chapter-illustration',
            '',
            `目标章节 / Target chapter: ${target}`,
            '',
            '请基于这个章节生成一张非剧透插画。只生成图像和 meta.json，不要自动插入正文；生成后等待我手动点击“插入正文”。',
          ].join('\n'),
        },
      }))
    }, 0)
  }, [currentChapter?.path, onSetMode, onSetRightPanel, selectedFile])
  const insertIllustrationIntoEditor = useCallback((illustration: ChapterIllustration) => {
    const apply = () => {
      setIllustrationInsertSignal((current) => ({ illustration, nonce: (current?.nonce || 0) + 1 }))
    }
    if (illustration.chapter_path && selectedFile !== illustration.chapter_path) {
      void Promise.resolve(selectWorkspacePath(illustration.chapter_path)).then((navigated) => {
        if (navigated !== false) window.setTimeout(apply, 0)
      })
      return
    }
    apply()
  }, [selectWorkspacePath, selectedFile])
  const aiVisible = rightPanel === 'ai'
  const showAgent = useCallback(() => onSetRightPanel('ai'), [onSetRightPanel])
  const {
    activeReviewThreadID,
    activeReviewRequest,
    reviewFeedback: changeReviewFeedback,
    submittedReviewCommentIDs,
    openChangeReview,
    closeChangeReview,
    selectReviewFeedback,
    removeReviewFeedback,
    submitReviewFeedback,
    restoreReviewFeedback,
  } = useWritingChangeReview({
    projectId,
    workspace,
    contextKey: activeSessionId,
    hostActive: mode === 'ide' && !settingsOpen,
    selectedFile,
    agentVisible: aiVisible,
    onBeforeOpen: flushBeforeWorkspaceSwitch,
    onShowAgent: showAgent,
  })
  const documentReview = useDocumentReview({
    projectId,
    // AgentChat owns its own conversation surface. Creating a comment there must not reveal
    // the hidden foreground Writing Agent panel.
    agentVisible: (mode === 'ide' && aiVisible) || mode === 'agentchat',
    onShowAgent: showAgent,
  })
  const reviewFeedback = useMemo<ReviewFeedbackBatch>(() => (
    [changeReviewFeedback, documentReview.feedback].filter((feedback): feedback is ReviewFeedbackSelection => Boolean(feedback))
  ), [changeReviewFeedback, documentReview.feedback])
  const documentReviewController = useMemo(() => ({
    comments: documentReview.visibleComments,
    onCreate: documentReview.addComment,
    onUpdate: documentReview.editComment,
    onDelete: documentReview.removeComment,
  }), [documentReview.addComment, documentReview.editComment, documentReview.removeComment, documentReview.visibleComments])
  const removeActiveReviewFeedback = useCallback((selection: ReviewFeedbackSelection, commentID: string) => {
    if (selection.source === 'document') documentReview.removeFeedback(commentID)
    else removeReviewFeedback(commentID)
  }, [documentReview.removeFeedback, removeReviewFeedback])
  const submitActiveReviewFeedback = useCallback((feedback: ReviewFeedbackBatch) => {
    for (const selection of feedback) {
      if (selection.source === 'document') documentReview.submitFeedback(selection)
      else submitReviewFeedback(selection)
    }
  }, [documentReview.submitFeedback, submitReviewFeedback])
  const restoreActiveReviewFeedback = useCallback((feedback: ReviewFeedbackBatch) => {
    for (const selection of feedback) {
      if (selection.source === 'document') documentReview.restoreFeedback(selection)
      else restoreReviewFeedback(selection)
    }
  }, [documentReview.restoreFeedback, restoreReviewFeedback])
  const {
    target: documentReviewNavigationTarget,
    open: openActiveReviewFeedback,
  } = useReviewFeedbackNavigation({
    workspace,
    selectedFile,
    onSelectFile: selectWorkspacePath,
    onOpenLoreTab,
    onOpenChangeReview: openChangeReview,
  })
  const reviewVisible = Boolean(activeReviewThreadID)
  const chapters = summary?.chapters ?? EMPTY_CHAPTERS
  const fileSuggestions = useMemo(() => flattenFileTree(tree), [tree])
  const openAgentChatRoute = useCallback(() => onSetMode('agentchat'), [onSetMode])
  const selectOutlineFile = selectWorkspacePath
  const openLoreLibrary = useCallback(() => {
    void flushBeforeWorkspaceSwitch().then((saved) => {
      if (saved) onSetMode('lore')
    })
  }, [flushBeforeWorkspaceSwitch, onSetMode])
  const referenceLoreFromWorkspace = useCallback((id: string) => {
    onLoreReferenceAdd(id)
    onSetRightPanel('ai')
  }, [onLoreReferenceAdd, onSetRightPanel])
  const requestBookSettingCreate = useCallback((item: { path: string; title: string }) => {
    requestSkillsAgent(t('planning.bookSettingCreatePrompt', item))
  }, [requestSkillsAgent, t])
  const toggleAgent = useCallback(() => onSetRightPanel(aiVisible ? null : 'ai'), [aiVisible, onSetRightPanel])
  const openGlobalSearchWithQuery = useCallback((initialQuery?: string) => {
    if (onOpenGlobalSearch) {
      onOpenGlobalSearch()
    } else {
      onSetMode('ide')
      if (!projectVisible) onToggleProjectVisible()
      onSetSidebarView('search')
    }
    if (initialQuery !== undefined) {
      setSearchQueryIntent((current) => ({ query: initialQuery, nonce: (current?.nonce || 0) + 1 }))
    }
  }, [onOpenGlobalSearch, onSetMode, onSetSidebarView, onToggleProjectVisible, projectVisible])
  const navigateInteractive = useCallback((intent: Omit<InteractiveNavigationIntent, 'nonce'>) => {
    interactiveNavigationNonceRef.current += 1
    setInteractiveNavigationIntent({ ...intent, nonce: interactiveNavigationNonceRef.current })
    if (settingsOpen) onCloseSettings()
    onSetMode('interactive')
  }, [onCloseSettings, onSetMode, settingsOpen])

  useEffect(() => {
    setActiveLoreId(null)
  }, [projectId])

  useEffect(() => {
    if (!projectId) return
    const targetId = currentCommandTargetId({
      mode,
      settingsOpen,
      selectedFile,
      currentStoryId: activeStoryId,
      activeLoreId,
    })
    if (targetId) recordRecentCommandId(projectId, targetId)
  }, [activeLoreId, activeStoryId, mode, projectId, selectedFile, settingsOpen])
  const openFileInReference = useCallback((path: string) => {
    onOpenReferenceTarget?.({ kind: 'file', path })
  }, [onOpenReferenceTarget])
  const swapReferenceWithPrimary = useCallback(async (target: WritingReferenceTarget) => {
    if (target.kind === 'lore-item') {
      openToolNavigationTarget({ kind: 'lore_item', id: target.itemId })
      return
    }
    await onSwapReferenceWithPrimary?.(target)
  }, [onSwapReferenceWithPrimary, openToolNavigationTarget])
  const activeReferenceTarget = currentReferenceTarget(referencePaneState)
  const swapActiveReferenceTarget = useCallback(() => {
    if (activeReferenceTarget) void swapReferenceWithPrimary(activeReferenceTarget)
  }, [activeReferenceTarget, swapReferenceWithPrimary])
  const writingInfoActions = useMemo(() => (
    <IdeWritingInfoActions
      projectVisible={projectVisible}
      referencePaneOpen={referencePaneState.open}
      aiVisible={aiVisible}
      onToggleProjectVisible={onToggleProjectVisible}
      onToggleReferencePane={onToggleReferencePane}
      onToggleAgent={toggleAgent}
    />
  ), [aiVisible, onToggleProjectVisible, onToggleReferencePane, projectVisible, referencePaneState.open, toggleAgent])
  const openReviewFile = useCallback(async (path: string) => {
    const navigated = await selectWorkspacePath(path)
    if (navigated !== false) closeChangeReview()
  }, [closeChangeReview, selectWorkspacePath])
  const openAgentChangeReview = useCallback((reviewThreadID: string, groupID: string) => {
    void openChangeReview(reviewThreadID, groupID)
  }, [openChangeReview])
  const readingTypography = useMemo(() => ({
    fontFamily: readingFontFamily,
    fontSize: readingFontSize,
    loading: readingTypographyDraft.layered === null,
    status: readingTypographyDraft.autosaveStatus,
    error: readingTypographyDraft.autosaveError || readingTypographyDraft.error,
    onFontFamilyChange: updateReadingFontFamily,
    onFontSizeChange: updateReadingFontSize,
    onRetry: readingTypographyDraft.saveNow,
  }), [
    readingFontFamily,
    readingFontSize,
    readingTypographyDraft.autosaveError,
    readingTypographyDraft.autosaveStatus,
    readingTypographyDraft.error,
    readingTypographyDraft.layered,
    readingTypographyDraft.saveNow,
    updateReadingFontFamily,
    updateReadingFontSize,
  ])
  const routeHost = useWorkbenchRouteHost({ mode, rightPanel, settingsOpen })
  const presentedMainRoute = routeHost.route
  const presentedRightPanel = routeHost.rightPanel
  const presentedLayout = routeHost.layout

  const writingAgent = useWritingAgentPanel({
    projectId,
    workspace,
    active: presentedMainRoute === 'ide-writing' && (isMobile || presentedRightPanel === 'ai'),
    chrome: 'panel',
    composerSettings,
    currentChapter,
    selectedFile,
    tellers,
    imagePresets,
    messages,
    sessions,
    activeSessionId,
    isStreaming,
    sessionTransitionPending,
    isExecutionActive,
    runtimeProjection,
    abortPending,
    commandSubmitting,
    queueActionPendingCommandID,
    activityContent,
    references,
    loreReferences,
    loreReferenceLabels,
    loreSuggestions,
    styleScenes,
    textSelections,
    planMode: chatPlanMode,
    hasEarlierMessages,
    isLoadingEarlierHistory,
    fileSuggestions,
    onCreateSession: onCreateChatSession,
    onSwitchSession: onSwitchChatSession,
    onRenameSession: onRenameChatSession,
    onDeleteSession: onDeleteChatSession,
    onLoadEarlierHistory,
    onRefreshHistory: onRefreshChatHistory,
    onSend,
    onAnalyzeContext,
    ideContext,
    onStop,
    onSuspend,
    onResumeTask,
    recoveryFailed,
    onRetryRecovery,
    onSteerQueuedCommand,
    onDeleteQueuedCommand,
    onEditQueuedCommand,
    onReferenceRemove,
    onLoreReferenceAdd,
    onLoreReferenceRemove,
    onStyleSceneAdd,
    onStyleSceneRemove,
    onTextSelectionRemove,
    onInsertIllustration: insertIllustrationIntoEditor,
    onPlanModeChange: onChatPlanModeChange,
    onPlanModeToggle: onChatPlanModeToggle,
    onApproveProposedPlan,
    onExitPlanMode: onExitChatPlanMode,
    reviewFeedback,
    onReviewFeedbackOpen: openActiveReviewFeedback,
    onReviewFeedbackRemove: removeActiveReviewFeedback,
    onReviewFeedbackSubmitted: submitActiveReviewFeedback,
    onReviewFeedbackSubmissionFailed: restoreActiveReviewFeedback,
    onOpenChangeReview: openAgentChangeReview,
    onWorkspaceChanged: notifyExternalStructureChange,
    activeSubAgentSession: activeTab?.kind === 'subagent'
      ? {
          parentSessionId: activeTab.parentSessionId,
          sessionKey: activeTab.sessionKey,
          name: activeTab.title,
        }
      : null,
    onSubAgentSessionOpen: onOpenWritingSubAgentSession,
    onConversationStateChange: onWritingAgentConversationStateChange,
  })

  const sidebar = (
    <WritingSidebar
      sidebarView={sidebarView}
      loading={loading}
      projectId={projectId}
      workspace={workspace}
      tree={tree}
      chapters={chapters}
      structure={summary?.structure}
      manuscript={summary?.manuscript}
      summaryAvailable={Boolean(summary)}
      ideas={summary?.ideas}
      outline={summary?.outline}
      chapterPlans={summary?.chapter_plans ?? EMPTY_CHAPTER_PLANS}
      selectedFile={selectedFile}
      loreTabActive={activeTab?.kind === 'lore'}
      revealRequest={outlineRevealRequest}
      searchQueryIntent={searchQueryIntent}
      projectExplorerRefreshSignal={projectExplorerRefreshSignal}
      onSetSidebarView={onSetSidebarView}
      onSelectOutlineFile={selectOutlineFile}
      onOpenLoreTab={onOpenLoreTab}
      onOpenInReference={onOpenReferenceTarget ? openFileInReference : undefined}
      onReferenceFile={onReferenceFile}
      onRevealFile={revealFileInProject}
      onRenameItem={onRenameItem}
      onDeleteItem={onDeleteItem}
      onInsertManuscriptItem={onInsertManuscriptItem}
      onDeleteManuscriptItem={onDeleteManuscriptItem}
      onRenumberChapters={onManuscriptRenumbered ? openChapterRenumber : undefined}
      onExportTxt={projectId ? openBookExport : undefined}
      manuscriptRenames={manuscriptRenames}
      onRequestBookSettingCreate={requestBookSettingCreate}
      onSetChapterConfirmed={onSetChapterConfirmed}
      onSelectSearchResult={selectWorkspaceSearchResult}
      onBeforeReplace={flushBeforeWorkspaceSwitch}
      onChangeStructure={openBookStructure}
      onExternalContentChange={notifyExternalContentChange}
      onSelectFile={selectWorkspacePath}
      onCreateItem={onCreateItem}
      onCopyItem={onCopyItem}
      onMoveItem={onMoveItem}
      onRefreshWorkspace={onRefreshWorkspace}
    />
  )

  const main = (
    <main className="relative h-full min-w-0 overflow-hidden bg-[var(--nova-bg)]">
      <WritingMainRoute
        visible={presentedMainRoute === 'ide-writing'}
        loadingLabel={t('router.loading')}
        projectId={projectId}
        workspace={workspace}
        fileTree={projectFileTree}
        activeReviewThreadID={activeReviewThreadID}
        activeReviewRequest={activeReviewRequest}
        submittedReviewCommentIDs={submittedReviewCommentIDs}
        isStreaming={isStreaming}
        selectedFile={selectedFile}
        fileDocument={fileDocument}
        fileDocuments={fileDocuments}
        agentVisible={aiVisible}
        tabs={openTabs}
        activeTabKey={activeTabKey}
        activeTab={activeTab}
        subAgentConversation={writingAgentConversation}
        summary={summary}
        tabActions={writingInfoActions}
        saveSignal={saveSignal}
        editorAutoSaveEnabled={editorAutoSaveEnabled}
        editorAutoSaveDelayMs={editorAutoSaveDelayMs}
        editorSearchIntent={editorSearchIntent?.path === selectedFile && fileDocument?.path === selectedFile
          ? editorSearchIntent
          : null}
        illustrationInsertSignal={illustrationInsertSignal}
        documentReview={documentReviewController}
        documentReviewNavigationTarget={documentReviewNavigationTarget}
        toolNavigationIntent={toolNavigationIntent}
        readingTypography={readingTypography}
        loreEmpty={loreEmpty}
        loreItems={loreItems}
        referencePaneState={referencePaneState}
        referenceFileLoadStatus={referenceFileLoadStatus}
        onToggleAgent={toggleAgent}
        onCloseReview={closeChangeReview}
        onOpenReviewFile={openReviewFile}
        onWorkspaceChanged={notifyExternalStructureChange}
        onFeedbackCommentsChange={selectReviewFeedback}
        onActivateTab={onActivateTab}
        onCloseTab={onCloseTab}
        onToggleTabPin={onToggleTabPin}
        onMoveTab={onMoveTab}
        onEditorFlushHandlerChange={onEditorFlushHandlerChange}
        onOpenLoreLibrary={openLoreLibrary}
        onReferenceFile={onReferenceFile}
        onReferenceLoreItem={referenceLoreFromWorkspace}
        onOpenReferenceTarget={onOpenReferenceTarget}
        onNavigateReferenceHistory={onNavigateReferenceHistory}
        onSwapReferenceWithPrimary={swapReferenceWithPrimary}
        onCloseReferencePane={onCloseReferencePane}
        onRetryReferenceFile={onRetryReferenceFile}
        onRegisterCenterWidthGetter={onRegisterWritingCenterWidthGetter}
        onSelectFile={selectWorkspacePath}
        onSaveCurrentFile={onSaveCurrentFile}
        onQuoteSelection={onQuoteSelection}
        onRevealChapter={revealCurrentChapterInOutline}
        onGenerateIllustration={requestChapterIllustration}
        emptyText={t('router.chooseFile')}
        emptyLoreTitle={t('loreInit.ideTitle')}
        emptyLoreDescription={t('loreInit.ideDescription')}
        emptyLoreAction={t('loreInit.ideAction')}
        onRequestWritingInit={requestWritingInit}
      />

      {routeHost.isMounted('interactive') && (
        <WorkbenchRouteLayer visible={presentedMainRoute === 'interactive'} loadingLabel={t('router.loading')}>
          <InteractiveLayout
            projectId={projectId}
            workspace={workspace}
            active={presentedMainRoute === 'interactive'}
            imagePresets={imagePresets}
            loreEmpty={loreEmpty}
            loreItems={loreItems}
            navigationIntent={interactiveNavigationIntent}
            onRequestLoreInit={requestLoreInit}
            onOpenPresets={() => onSetMode('presets')}
            rightPanelVisible={interactiveRightVisible}
            onToggleRightPanel={onToggleInteractiveRightPanel}
          />
        </WorkbenchRouteLayer>
      )}

      {routeHost.isMounted('versions') && (
        <WorkbenchRouteLayer visible={presentedMainRoute === 'versions'} loadingLabel={t('router.loading')}>
          <VersionPanel
            projectId={projectId}
            workspace={workspace}
            refreshSignal={versionRefreshSignal}
            visible={versionsVisible}
          />
        </WorkbenchRouteLayer>
      )}
      {routeHost.isMounted('lore') && (
        <WorkbenchRouteLayer visible={presentedMainRoute === 'lore'} loadingLabel={t('router.loading')}>
          <SettingPanel
            mode="lore"
            projectId={projectId}
            documentReview={documentReviewController}
            documentReviewNavigationIntent={documentReviewNavigationTarget?.target.kind === 'lore_item' ? documentReviewNavigationTarget : null}
            onFlushHandlerChange={handleLoreLibraryFlushHandlerChange}
            toolNavigationIntent={toolNavigationIntent}
          />
        </WorkbenchRouteLayer>
      )}
      {routeHost.isMounted('presets') && (
        <WorkbenchRouteLayer visible={presentedMainRoute === 'presets'} loadingLabel={t('router.loading')}>
          <SettingPanel projectId={projectId} mode="teller" tellers={tellers} imagePresets={imagePresets} onTellersChange={setTellers} onImagePresetsChange={setImagePresets} toolNavigationIntent={toolNavigationIntent} />
        </WorkbenchRouteLayer>
      )}

      {routeHost.isMounted('plugin') && <WorkbenchRouteLayer visible={presentedMainRoute === 'plugin'} loadingLabel={t('router.loading')}>
        <PluginPageWorkspace projectId={projectId} route={mode} visible={presentedMainRoute === 'plugin'}
          loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions}
          onFlushHandlerChange={handlePluginPageFlushHandlerChange}
          onChooseProject={() => onSetMode('books')} />
      </WorkbenchRouteLayer>}
      <SharedWorkbenchRoutes
        route={presentedMainRoute}
        isMounted={routeHost.isMounted}
        loadingLabel={t('router.loading')}
        home={{ workspace, novaDir, books, bookSortMode, onSwitch: onSwitchBook,
          onBeforeSwitch: flushBeforeWorkspaceSwitch, onBooksChange, onOpenCharacterCardImport, onBookImported: () => onSetMode(lastCreationRoute) }}
        automations={{ projectId, workspace, onOpenAgentChat: openAgentChatRoute }}
        resourceTarget={resourceTarget}
        toolNavigationIntent={toolNavigationIntent}
      />
      <AgentChatWorkbenchRoute
        mounted={routeHost.isMounted('agentchat')}
        visible={presentedMainRoute === 'agentchat'}
        loadingLabel={t('router.loading')}
        retentionKey={workspace}
        projectId={projectId}
        novaDir={novaDir}
        composerSettings={composerSettings}
        tellers={tellers}
        imagePresets={imagePresets}
        autoSaveEnabled={editorAutoSaveEnabled}
        autoSaveDelayMs={editorAutoSaveDelayMs}
        readingTypography={readingTypography}
        onBeforeCreateBook={flushBeforeWorkspaceSwitch}
        onBookCreated={onBookCreated}
        onBooksChange={onBooksChange}
        onFlushHandlerChange={handleAgentChatFlushHandlerChange}
        onWorkspaceChanged={onWorkspaceChanged}
      />
    </main>
  )


  return (
    <TrajectoryNavigationProvider value={trajectoryNavigation}>
      <ToolNavigationProvider value={toolNavigation}>
        <PluginWorkspaceProvider>
        <WorkbenchShell
          mode={mode}
          presentedLayout={presentedLayout}
          currentBookName={currentBookName}
          workspace={workspace}
          books={books}
          summary={summary}
          projectVisible={projectVisible && !reviewVisible}
          activityBarExpanded={activityBarExpanded}
          rightPanelRailVisible={writingAgent.railVisible && !reviewVisible}
          centerFocus={reviewVisible}
          settingsOpen={settingsOpen}
          developerMode={developerMode}
          sidebar={sidebar}
          main={<BookCreationProvider value={bookCreation}>{main}</BookCreationProvider>}
          rightPanelContent={writingAgent.content}
          notice={notice}
          onSetMode={onSetMode}
          onToggleActivityBarExpanded={onToggleActivityBarExpanded}
          onSetInteractiveSubmode={setInteractiveSubmode}
          onToggleSettings={onToggleSettings}
          onCloseSettings={onCloseSettings}
          onQuickSwitchBook={quickSwitchBook}
          onDismissNotice={onDismissNotice}
        />
        {writingAgent.portal}
        <BookExportDialog
          book={exportBookTarget}
          onClose={() => setExportBookTarget(null)}
          onBeforeExport={flushBeforeWorkspaceSwitch}
        />
        <BookStructureDialog book={structureBook} onClose={() => setStructureBook(null)}
          onBeforeApply={flushBeforeWorkspaceSwitch} onApplied={refreshAfterBookStructureChange} />
        <ChapterRenumberDialog
          projectId={renumberBook?.project_id ?? null}
          bookName={renumberBook?.name}
          structure={summary?.structure}
          onClose={() => setRenumberBook(null)}
          onBeforeApply={flushBeforeWorkspaceSwitch}
          onRunMutation={onRunManuscriptMutation}
          onApplied={handleRenumberApplied}
        />
        <WorkbenchCommandPalette
          open={commandOpen}
          onOpenChange={setCommandOpen}
          mode={mode}
          settingsOpen={settingsOpen}
          developerMode={developerMode}
          projectId={projectId}
          workspace={workspace}
          books={books}
          summary={summary}
          selectedFile={selectedFile}
          activeLoreId={activeLoreId}
          loreItems={loreItems}
          loreCategories={loreCategories}
          isStreaming={isStreaming}
          onSetMode={onSetMode}
          onToggleSettings={onToggleSettings}
          onCloseSettings={onCloseSettings}
          onQuickSwitchBook={quickSwitchBook}
          onSave={onSave ?? (() => undefined)}
          onContinueWriting={onContinueWriting ?? (() => undefined)}
          onOpenGlobalSearch={openGlobalSearchWithQuery}
          onToggleWritingSidebar={onToggleProjectVisible}
          onToggleWritingAgent={toggleAgent}
          referencePaneOpen={referencePaneState.open}
          canSwapReferencePane={Boolean(activeReferenceTarget)}
          onToggleReferencePane={onToggleReferencePane}
          onSwapReferencePane={swapActiveReferenceTarget}
          onOpenFileInReference={onOpenReferenceTarget ? openFileInReference : undefined}
          onToggleInteractiveRightPanel={onToggleInteractiveRightPanel}
          onNavigateInteractive={navigateInteractive}
          onBeforeNavigate={flushBeforeWorkspaceSwitch}
          onSnapshotCreated={onSnapshotCreated}
        />
        </PluginWorkspaceProvider>
      </ToolNavigationProvider>
    </TrajectoryNavigationProvider>
  )
}

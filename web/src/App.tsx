import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { useTheme } from 'next-themes'
import { WRITING_COMPOSER_SETTING_DEFAULTS } from '@/components/Chat/AgentPanel'
import type { AgentSubAgentSessionTarget } from '@/components/Chat/AgentSubAgentSessionPanel'
import { AgentTraceDisplayProvider } from '@/components/Chat/agent-trace-display'
import { ToolNavigationProvider, type ToolNavigationIntent, type ToolNavigationTarget } from '@/components/Chat/tool-navigation'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { BookExportDialog, type BookExportTarget } from '@/components/Home/BookExportDialog'
import { BookStructureDialog } from '@/components/Home/BookStructureDialog'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'
import { BookCreationProvider } from '@/components/workbench/book-creation'
import { CharacterCardImportModal, type CharacterCardTargetMode } from '@/components/workbench/CharacterCardImportDialog'
import type { OutlineRevealRequest } from '@/components/workbench/outline/ChapterOutline'
import { ChapterRenumberDialog } from '@/components/workbench/outline/ChapterRenumberDialog'
import { isManuscriptPathWithin, remapManuscriptPath } from '@/components/workbench/outline/manuscript-paths'
import {
  EMPTY_REFERENCE_PANE_STATE, currentReferenceTarget, remapReferencePanePaths, rewriteReferencePanePaths,
  type WritingReferencePaneState, type WritingReferenceTarget,
} from '@/components/workbench/reference-pane-state'
import { SharedWorkbenchRoutes } from '@/components/workbench/SharedWorkbenchRoutes'
import {
  dedupeTabs, enforceTabLimit, persistActiveTabKeyFor, persistTabsFor, readActiveTabKeyFor, readTabsFor,
  reorderTabs, setTabPinned, tabKey, WRITING_SUBAGENT_TAB_KEY, type Tab,
} from '@/components/workbench/TabController'
import { useReviewFeedbackNavigation } from '@/components/workbench/use-review-feedback-navigation'
import { useWritingReferencePane } from '@/components/workbench/use-writing-reference-pane'
import { flattenFileTree } from '@/components/workbench/workbench-utils'
import { useWorkbenchRouteHost } from '@/components/workbench/WorkbenchRouteHost'
import { WorkbenchShell } from '@/components/workbench/WorkbenchShell'
import { IdeWritingInfoActions, WritingMainRoute } from '@/components/workbench/WritingMainRoute'
import { WritingSidebar } from '@/components/workbench/WritingSidebar'
import type { AgentChatConversationState } from '@/features/agent-chat/AgentChatConversationTab'
import { readWritingSessionRailVisibility, writeWritingSessionRailVisibility, WritingAgentWorkspace } from '@/features/agent-chat/WritingAgentWorkspace'
import { AnalyticsNotice } from '@/features/analytics/AnalyticsPreferences'
import { useAnalyticsActivity } from '@/features/analytics/use-analytics-activity'
import { requestAutomationNavigation } from '@/features/automations/automation-navigation'
import type { ReviewFeedbackBatch, ReviewFeedbackSelection } from '@/features/changes/agent/ReviewFeedbackTray'
import type { WorkspaceChangeImpact, WorkspaceChangeMetadata } from '@/features/changes/types'
import { useWritingChangeReview } from '@/features/changes/use-writing-change-review'
import { recordRecentCommandId } from '@/features/command-palette/mru'
import type { InteractiveNavigationIntent } from '@/features/command-palette/types'
import { currentCommandTargetId, WorkbenchCommandPalette } from '@/features/command-palette/WorkbenchCommandPalette'
import { useDocumentReview } from '@/features/document-review/use-document-review'
import { getImagePresets, getInteractiveTellers } from '@/features/interactive/api'
import { useInteractiveStore } from '@/features/interactive/stores/interactive-store'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { LORE_UPDATED_EVENT, notifyLoreUpdated, type LoreUpdatedDetail } from '@/features/lore/events'
import { loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from '@/features/lore/options'
import { useLoreCategories } from '@/features/lore/use-lore-categories'
import { NovaMotionProvider, normalizeMotionIntensity } from '@/features/motion/motion-preferences'
import { useWorkbenchNotice } from '@/features/notices/use-workbench-notice'
import { requestSettingsSection, SETTINGS_SECTION_EVENT, WRITING_AGENT_INIT_EVENT } from '@/features/onboarding/events'
import { OnboardingGuide, type OnboardingNavigationTarget } from '@/features/onboarding/OnboardingGuide'
import { PluginWorkspaceProvider } from '@/features/platform/PluginWorkspace'
import { buildProjectFileTreeFromNodes } from '@/features/project-explorer/model'
import { fetchProjectSettings, fetchSettings, GLOBAL_SETTINGS_TARGET, refreshProjectSettings, refreshSettings } from '@/features/settings/api'
import { applyFontSettings, applyReadingTypographySettings, fontSettingsFromEffective } from '@/features/settings/font-variables'
import { subscribeSettingsTarget } from '@/features/settings/query'
import type { AgentTraceDisplay } from '@/features/settings/types'
import { useLayeredSettingsDraft } from '@/features/settings/use-layered-settings-draft'
import { TrajectoryNavigationProvider, type TrajectoryNavigationIntent, type TrajectoryNavigationTarget } from '@/features/trajectory/trajectory-navigation'
import { SoftwareUpdateMonitor } from '@/features/updates/SoftwareUpdateMonitor'
import { flushRegisteredDirtyDrafts } from '@/hooks/useAutoSave'
import { useIsMobile } from '@/hooks/useIsMobile'
import { usePersistedUserSettings } from '@/hooks/usePersistedUserSettings'
import { useWorkspace } from '@/hooks/useWorkspace'
import { useWorkspaceHotkeys } from '@/hooks/use-workspace-hotkeys'
import { useWritingComposerContext } from '@/hooks/useWritingComposerContext'
import { setConfiguredLocale } from '@/i18n'
import {
  deleteBookChapter, getProjectLoreItems, GLOBAL_RESOURCE_TARGET, insertBookChapter, projectResourceTarget,
  setProjectChapterConfirmed, switchWorkspace,
  type BookRecord, type ChapterIllustration, type ChapterSummary, type CharacterCardImportResult, type DocumentPreview,
  type LoreItem, type ManuscriptInsertInput, type ManuscriptMutationResult, type ManuscriptPathRename,
  type ManuscriptRenumberPreview, type WorkspaceSearchResult,
} from '@/lib/api'
import { withErrorLogID } from '@/lib/api-client'
import { AUTOSAVE_CONFLICT_PRESERVED_EVENT, type AutosaveConflictPreservedDetail } from '@/lib/three-way-rebase'
import { toast } from '@/lib/toast'
import { isLoreItemsPath } from '@/lib/workspace-path'
import { isSharedWorkspaceMode, useWorkspaceStore, workspaceModeRequiresBook, type RightPanel, type WorkspaceMode } from '@/stores/workspace-store'

const StableWritingAgentWorkspace = memo(WritingAgentWorkspace)
const CONTENT_MODE_STORAGE_KEY = 'nova:content-mode'
const MAX_OPEN_TABS_FALLBACK = 5
const AUTO_SAVE_DELAY_FALLBACK_MS = 1500
const EMPTY_LORE_ITEMS: LoreItem[] = []
const EMPTY_CHAPTERS: ChapterSummary[] = []
const EMPTY_CHAPTER_PLANS: DocumentPreview[] = []
const EXTERNAL_CONTENT_CHANGE = { impact: 'content', origin: 'external' } satisfies WorkspaceChangeMetadata
const EXTERNAL_STRUCTURE_CHANGE = { impact: 'structure', origin: 'external' } satisfies WorkspaceChangeMetadata

type CreationRoute = 'ide' | 'interactive'
type FlushSlot = 'editor' | 'lore' | 'agentChat' | 'plugin'

const ONBOARDING_MODE_MAP: Partial<Record<OnboardingNavigationTarget, WorkspaceMode>> = {
  books: 'books', writing: 'ide', lore: 'lore', teller: 'presets',
  versions: 'versions', skills: 'skills', agents: 'agents', automations: 'automations',
}

function useStoredBoolean(key: string, fallback: boolean) {
  const [value, setValue] = useState(() => {
    if (typeof window === 'undefined') return fallback
    const raw = window.localStorage.getItem(key)
    return raw === null ? fallback : raw === 'true'
  })
  useEffect(() => { window.localStorage.setItem(key, String(value)) }, [key, value])
  return [value, setValue] as const
}

const normalizeReadingFontSize = (v: unknown) => {
  const n = typeof v === 'number' ? v : Number(v)
  return Number.isFinite(n) ? Math.min(28, Math.max(14, Math.round(n))) : 18
}

function App() {
  const { t, i18n } = useTranslation()
  const { setTheme } = useTheme()
  const isMobile = useIsMobile()

  const [projectVisible, setProjectVisible] = useStoredBoolean('nova.layout.projectVisible', true)
  const [activityBarExpanded, setActivityBarExpanded] = useStoredBoolean('nova.layout.activityBarExpanded', true)
  const [interactiveRightVisible, setInteractiveRightVisible] = useStoredBoolean('nova.layout.interactiveRightVisible', true)
  const [settingsOpen, setSettingsOpen] = useStoredBoolean('nova.layout.settingsOpen', false)
  const [railVisible, setRailVisible] = useState(readWritingSessionRailVisibility)

  const [saveSignal, setSaveSignal] = useState(0)
  const [projectExplorerRefreshSignal, setProjectExplorerRefreshSignal] = useState(0)
  const [versionRefreshSignal, setVersionRefreshSignal] = useState(0)
  const [analyticsReady, setAnalyticsReady] = useState(false)
  const [openTabs, setOpenTabs] = useState<Tab[]>([])
  const [activeTabKey, setActiveTabKey] = useState<string | null>(null)
  const [referencePaneState, setReferencePaneState] = useState<WritingReferencePaneState>(EMPTY_REFERENCE_PANE_STATE)
  const [maxOpenTabs, setMaxOpenTabs] = useState(MAX_OPEN_TABS_FALLBACK)
  const [editorAutoSaveEnabled, setEditorAutoSaveEnabled] = useState(true)
  const [editorAutoSaveDelayMs, setEditorAutoSaveDelayMs] = useState(AUTO_SAVE_DELAY_FALLBACK_MS)
  const [developerMode, setDeveloperMode] = useState<boolean | null>(null)
  const [motionIntensity, setMotionIntensity] = useState('system')
  const [agentTraceDisplay, setAgentTraceDisplay] = useState<AgentTraceDisplay>('compact')
  const [novaDir, setNovaDir] = useState('')
  const [sidebarView, setSidebarView] = useState<'outline' | 'files' | 'search'>('outline')
  const [editorSearchIntent, setEditorSearchIntent] = useState<{ path: string; query: string; line: number; nonce: number } | null>(null)
  const [characterCardDialogOpen, setCharacterCardDialogOpen] = useState(false)
  const [writingAgentConversation, setWritingAgentConversation] = useState<AgentChatConversationState>({ sessionId: '', messages: [], isStreaming: false })
  const [lastCreationRoute, setLastCreationRoute] = useState<CreationRoute>(() => (typeof window !== 'undefined' && window.localStorage.getItem(CONTENT_MODE_STORAGE_KEY) === 'interactive' ? 'interactive' : 'ide'))
  const [structureBook, setStructureBook] = useState<Pick<BookRecord, 'project_id' | 'name'> | null>(null)
  const [renumberBook, setRenumberBook] = useState<Pick<BookRecord, 'project_id' | 'name'> | null>(null)
  const [exportBookTarget, setExportBookTarget] = useState<BookExportTarget | null>(null)
  const [manuscriptRenames, setManuscriptRenames] = useState<{ renames: readonly ManuscriptPathRename[]; nonce: number } | null>(null)
  const [tellers, setTellers] = useState<Teller[]>([])
  const [imagePresets, setImagePresets] = useState<ImagePreset[]>([])
  const [illustrationInsertSignal, setIllustrationInsertSignal] = useState<{ illustration: ChapterIllustration; nonce: number } | null>(null)
  const [outlineRevealRequest, setOutlineRevealRequest] = useState<OutlineRevealRequest | null>(null)
  const [searchQueryIntent, setSearchQueryIntent] = useState<{ query: string; nonce: number } | null>(null)
  const [interactiveNavigationIntent, setInteractiveNavigationIntent] = useState<InteractiveNavigationIntent | null>(null)
  const [toolNavigationIntent, setToolNavigationIntent] = useState<ToolNavigationIntent | null>(null)
  const [activeLoreId, setActiveLoreId] = useState<string | null>(null)
  const [trajectoryNavigationIntent, setTrajectoryNavigationIntent] = useState<TrajectoryNavigationIntent | null>(null)

  const lastCreationRouteRef = useRef<CreationRoute>(lastCreationRoute)
  const tabActivationsRef = useRef<Map<string, number>>(new Map())
  const tabActivationCounterRef = useRef(0)
  const flushHandlersRef = useRef(new Map<FlushSlot, EditorFlushHandler>())
  const settingsWorkspaceRef = useRef<string | null>(null)
  const navNoncesRef = useRef({ tool: 0, trajectory: 0, interactive: 0 })
  const [agentPortalHost] = useState(() => createStablePortalHost('h-full min-h-0 w-full min-w-0 overflow-hidden'))
  const agentPortalSlot = useMemo(() => <StablePortalSlot host={agentPortalHost} fallback={null} className="h-full min-h-0 w-full min-w-0 overflow-hidden" />, [agentPortalHost])

  const mode = useWorkspaceStore((s) => s.mode)
  const rightPanel = useWorkspaceStore((s) => s.rightPanel)
  const commandOpen = useWorkspaceStore((s) => s.commandOpen)
  const setMode = useWorkspaceStore((s) => s.setMode)
  const setRightPanel = useWorkspaceStore((s) => s.setRightPanel)
  const setCommandOpen = useWorkspaceStore((s) => s.setCommandOpen)
  const setSelectedChapterId = useWorkspaceStore((s) => s.setSelectedChapterId)
  const setInteractiveSubmode = useInteractiveStore((s) => s.setSubmode)
  const activeStoryId = useInteractiveStore((s) => s.currentStoryId)

  const retainedFilePaths = useMemo(() => {
    const paths = openTabs.flatMap((tab) => (tab.kind === 'file' ? [tab.path] : []))
    const refTarget = referencePaneState.open ? currentReferenceTarget(referencePaneState) : null
    if (refTarget?.kind === 'file' && !paths.includes(refTarget.path)) paths.push(refTarget.path)
    return paths
  }, [openTabs, referencePaneState])

  const {
    tree, loading, selectedFile, fileDocument, fileDocuments, workspace, projectId, workspaceLoaded, summary,
    books, booksLoaded, bookSortMode, selectFile, ensureFileDocument, clearSelectedFile, saveFileDraft, createItem,
    deleteItem, renameItem, copyItem, moveItem, applyManuscriptMutation, runWithDeferredFileEvents,
    refresh, refreshSummary, refreshAfterAgentFileChange, refreshAll, refreshBooks,
  } = useWorkspace({ retainedFilePaths })

  useAnalyticsActivity(settingsOpen || !analyticsReady, Boolean(selectedFile))
  const loreQuery = useQuery({ queryKey: ['lore-items', projectId], queryFn: () => getProjectLoreItems(projectId), enabled: Boolean(projectId) })
  const loreItems = loreQuery.data ?? EMPTY_LORE_ITEMS
  const { categories: loreCategories } = useLoreCategories(projectId)
  const composerContext = useWritingComposerContext(workspace)
  const composerSettings = usePersistedUserSettings({ workspace, defaults: WRITING_COMPOSER_SETTING_DEFAULTS })
  const { notice, applyUpdateCheckResult, dismissNotice } = useWorkbenchNotice(writingAgentConversation)

  const notifyVersionChange = useCallback(() => setVersionRefreshSignal((v) => v + 1), [])
  const notifyStructureChange = useCallback(() => setProjectExplorerRefreshSignal((v) => v + 1), [])
  const setFlushHandler = useCallback((slot: FlushSlot, handler: EditorFlushHandler | null) => {
    if (handler) flushHandlersRef.current.set(slot, handler)
    else flushHandlersRef.current.delete(slot)
  }, [])
  const handleEditorFlushChange = useCallback((h: EditorFlushHandler | null) => setFlushHandler('editor', h), [setFlushHandler])
  const handleLoreFlushChange = useCallback((h: EditorFlushHandler | null) => setFlushHandler('lore', h), [setFlushHandler])
  const handleAgentChatFlushChange = useCallback((h: EditorFlushHandler | null) => setFlushHandler('agentChat', h), [setFlushHandler])
  const handlePluginFlushChange = useCallback((h: EditorFlushHandler | null) => setFlushHandler('plugin', h), [setFlushHandler])

  const flushEditorDraft = useCallback(async () => {
    const handler = flushHandlersRef.current.get('editor')
    try {
      if (handler && !(await handler())) return false
      return await flushRegisteredDirtyDrafts((guard) => !projectId || guard.workspace === projectId)
    } catch (error) {
      console.error('[App] failed to flush the editor draft before navigation', error)
      toast.error(withErrorLogID(t('editor.saveFailed'), error))
      return false
    }
  }, [projectId, t])

  const flushBeforeWorkspaceSwitch = useCallback(async (): Promise<boolean> => {
    void composerSettings.flushPending().then((saved) => {
      if (!saved) toast.warning(t('common.autosave.preferencesPending'), { description: t('common.autosave.preferencesPendingDetail') })
    }).catch((error) => {
      console.warn('[App] preference autosave flush failed during navigation', { error })
      toast.warning(t('common.autosave.preferencesPending'), { description: t('common.autosave.preferencesPendingDetail') })
    })
    for (const slot of ['lore', 'agentChat', 'plugin'] as const) {
      const h = flushHandlersRef.current.get(slot)
      if (h && !(await h())) return false
    }
    return flushEditorDraft()
  }, [composerSettings.flushPending, flushEditorDraft, t])

  const handleAgentFileChange = useCallback(async (path?: string, impact: WorkspaceChangeImpact = 'structure') => {
    try { await refreshAfterAgentFileChange(path, impact) }
    finally {
      notifyLoreUpdated({ projectId, source: 'writing-agent' })
      notifyVersionChange()
      if (impact === 'structure') notifyStructureChange()
    }
  }, [notifyStructureChange, notifyVersionChange, projectId, refreshAfterAgentFileChange])

  const handleReviewedWorkspaceChange = useCallback(async (paths: string[], meta: WorkspaceChangeMetadata) => {
    await handleAgentFileChange(selectedFile && paths.includes(selectedFile) ? selectedFile : undefined, meta.impact)
  }, [handleAgentFileChange, selectedFile])

  const notifyExternalContentChange = useCallback((paths: string[]) => handleReviewedWorkspaceChange(paths, EXTERNAL_CONTENT_CHANGE), [handleReviewedWorkspaceChange])
  const notifyExternalStructureChange = useCallback((paths: string[]) => handleReviewedWorkspaceChange(paths, EXTERNAL_STRUCTURE_CHANGE), [handleReviewedWorkspaceChange])

  useEffect(() => {
    const onSettings = () => setSettingsOpen(true)
    const onLore = (e: Event) => { if ((e as CustomEvent<LoreUpdatedDetail>).detail?.projectId === projectId) void loreQuery.refetch() }
    const onConflict = (e: Event) => {
      const id = (e as CustomEvent<AutosaveConflictPreservedDetail>).detail?.id
      if (id) toast.warning(t('common.autosave.conflictPreserved'), { description: t('common.autosave.conflictPreservedDetail', { id }) })
    }
    window.addEventListener(SETTINGS_SECTION_EVENT, onSettings)
    window.addEventListener(LORE_UPDATED_EVENT, onLore)
    window.addEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, onConflict)
    return () => {
      window.removeEventListener(SETTINGS_SECTION_EVENT, onSettings)
      window.removeEventListener(LORE_UPDATED_EVENT, onLore)
      window.removeEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, onConflict)
    }
  }, [loreQuery.refetch, projectId, setSettingsOpen, t])

  useEffect(() => { if (loreQuery.error) console.warn('[App] failed to load lore items', { projectId, error: loreQuery.error }) }, [loreQuery.error, projectId])
  useEffect(() => {
    if (isSharedWorkspaceMode(mode)) return
    const next: CreationRoute = mode === 'interactive' ? 'interactive' : 'ide'
    lastCreationRouteRef.current = next
    setLastCreationRoute(next)
  }, [mode])
  useEffect(() => { if (typeof window !== 'undefined') window.localStorage.setItem(CONTENT_MODE_STORAGE_KEY, lastCreationRoute) }, [lastCreationRoute])

  useEffect(() => {
    let cancelled = false
    const target = projectId ? { kind: 'project' as const, projectId } : { kind: 'global' as const }
    const apply = (data: Awaited<ReturnType<typeof fetchSettings>>) => {
      if (cancelled) return
      const eff = data.effective
      if (typeof eff?.max_open_tabs === 'number' && eff.max_open_tabs >= 1) setMaxOpenTabs(Math.floor(eff.max_open_tabs))
      setEditorAutoSaveEnabled(eff?.auto_save_enabled ?? true)
      const delay = eff?.auto_save_interval_ms
      setEditorAutoSaveDelayMs(typeof delay === 'number' && Number.isFinite(delay) && delay >= 0 ? Math.floor(delay) : AUTO_SAVE_DELAY_FALLBACK_MS)
      setDeveloperMode(eff?.labs?.developer_mode === true)
      setNovaDir(data.paths?.denova_dir || data.paths?.nova_dir || '')
      setConfiguredLocale(eff?.language)
      setTheme(eff?.theme === 'light' || eff?.theme === 'dark' || eff?.theme === 'system' ? eff.theme : 'dark')
      setMotionIntensity(normalizeMotionIntensity(eff?.motion_intensity))
      setAgentTraceDisplay(eff?.agent_trace_display === 'live' ? 'live' : 'compact')
      applyFontSettings(fontSettingsFromEffective(eff))
    }
    const changed = workspaceLoaded && settingsWorkspaceRef.current !== null && settingsWorkspaceRef.current !== projectId
    if (workspaceLoaded) settingsWorkspaceRef.current = projectId
    const req = projectId ? (changed ? refreshProjectSettings(projectId) : fetchProjectSettings(projectId)) : (changed ? refreshSettings() : fetchSettings())
    req.then(apply).catch((e) => console.warn('[App] failed to load interface settings', e))
    const unsubscribe = subscribeSettingsTarget(target, apply)
    return () => { cancelled = true; unsubscribe() }
  }, [projectId, setTheme, workspaceLoaded])

  useEffect(() => {
    let cancelled = false
    setOutlineRevealRequest(null)
    if (!workspace) { setTellers([]); setImagePresets([]); return () => { cancelled = true } }
    Promise.all([getInteractiveTellers(), getImagePresets()])
      .then(([nextTellers, nextPresets]) => { if (!cancelled) { setTellers(nextTellers); setImagePresets(nextPresets) } })
      .catch(() => { if (!cancelled) { setTellers([]); setImagePresets([]) } })
    return () => { cancelled = true }
  }, [workspace])

  const touchTab = useCallback((key: string) => { tabActivationsRef.current.set(key, ++tabActivationCounterRef.current) }, [])
  const limitTabs = useCallback((tabs: Tab[], protectedKey: string | null) => enforceTabLimit(tabs, protectedKey, maxOpenTabs, tabActivationsRef.current), [maxOpenTabs])

  useEffect(() => { if (activeTabKey) touchTab(activeTabKey) }, [activeTabKey, touchTab])
  useEffect(() => { setOpenTabs((prev) => limitTabs(prev, activeTabKey)) }, [maxOpenTabs, activeTabKey, limitTabs])
  useEffect(() => { setActiveLoreId(null) }, [projectId])

  useEffect(() => {
    if (workspace || !workspaceLoaded) return
    setOpenTabs([]); setActiveTabKey(null); clearSelectedFile()
    if (workspaceModeRequiresBook(mode)) setMode('books')
  }, [clearSelectedFile, mode, setMode, workspace, workspaceLoaded])

  useEffect(() => {
    if (!workspaceLoaded || !workspace) return
    let cancelled = false
    void (async () => {
      const tabs = readTabsFor(workspace)
      const storedKey = readActiveTabKeyFor(workspace)
      let activeKey = storedKey && tabs.some((t) => tabKey(t) === storedKey) ? storedKey : (tabs[0] ? tabKey(tabs[0]) : null)
      tabActivationsRef.current = new Map(); tabActivationCounterRef.current = 0
      for (const tab of tabs) touchTab(tabKey(tab))
      if (activeKey) touchTab(activeKey)
      let restored = limitTabs(tabs, activeKey)
      while (activeKey) {
        const target = restored.find((t) => tabKey(t) === activeKey)
        if (!target || target.kind !== 'file') break
        const res = await selectFile(target.path)
        if (cancelled) return
        if (res !== 'missing') break
        restored = restored.filter((t) => tabKey(t) !== activeKey)
        activeKey = restored[0] ? tabKey(restored[0]) : null
      }
      if (cancelled) return
      setOpenTabs(restored); setActiveTabKey(activeKey)
      const target = activeKey ? restored.find((t) => tabKey(t) === activeKey) : null
      if (!target || target.kind !== 'file') clearSelectedFile()
    })()
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [workspace, workspaceLoaded])

  useEffect(() => { try { persistTabsFor(workspace, openTabs) } catch (e) { console.warn('[App] failed to persist tab list', e) } }, [openTabs, workspace])
  useEffect(() => { if (activeTabKey !== WRITING_SUBAGENT_TAB_KEY) persistActiveTabKeyFor(workspace, activeTabKey) }, [activeTabKey, workspace])
  useEffect(() => {
    if (!selectedFile) return
    const key = `file:${selectedFile}`
    setOpenTabs((prev) => limitTabs(prev.some((t) => tabKey(t) === key) ? prev : [...prev, { kind: 'file', path: selectedFile }], key))
    setActiveTabKey(key)
  }, [selectedFile, limitTabs])

  const handleSetMode = useCallback((nextMode: WorkspaceMode) => {
    if (nextMode === 'ide' || nextMode === 'interactive') { lastCreationRouteRef.current = nextMode; setLastCreationRoute(nextMode) }
    setSettingsOpen(false); setMode(nextMode)
  }, [setMode, setSettingsOpen])
  useEffect(() => { if (developerMode === false && mode === 'trajectory') handleSetMode(lastCreationRouteRef.current) }, [developerMode, handleSetMode, mode])
  const handleSetRightPanel = useCallback((panel: RightPanel) => { setSettingsOpen(false); setRightPanel(panel) }, [setRightPanel, setSettingsOpen])
  const toggleSettings = useCallback(() => setSettingsOpen((v) => !v), [setSettingsOpen])
  const closeSettings = useCallback(() => setSettingsOpen(false), [setSettingsOpen])
  const toggleActivityBarExpanded = useCallback(() => setActivityBarExpanded((v) => !v), [setActivityBarExpanded])
  const toggleInteractiveRightPanel = useCallback(() => setInteractiveRightVisible((v) => !v), [setInteractiveRightVisible])
  const updateRailVisibility = useCallback((visible: boolean) => { setRailVisible(visible); writeWritingSessionRailVisibility(visible) }, [])

  const dispatchWritingAgentPrompt = useCallback((prompt: string, autoSend = false, useRaf = false) => {
    handleSetMode('ide')
    handleSetRightPanel('ai')
    const fire = () => window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, { detail: autoSend ? { prompt, autoSend: true } : { prompt } }))
    if (useRaf) window.requestAnimationFrame(fire)
    else window.setTimeout(fire, 0)
  }, [handleSetMode, handleSetRightPanel])

  const handleWorkspaceSwitch = useCallback(async (newPath: string) => {
    await refreshAll()
    console.info('[App] Book Management switch synchronized', { workspace: newPath })
    setMode(lastCreationRouteRef.current); notifyVersionChange(); notifyStructureChange()
  }, [notifyStructureChange, notifyVersionChange, refreshAll, setMode])

  const handleBookCreated = useCallback(async (newPath: string) => {
    await refreshAll()
    console.info('[App] synchronized the created Book', { workspace: newPath })
    notifyVersionChange(); notifyStructureChange()
  }, [notifyStructureChange, notifyVersionChange, refreshAll])

  const quickSwitchBook = useCallback(async (newPath: string): Promise<boolean> => {
    if (!newPath || newPath === workspace) return true
    if (!(await flushBeforeWorkspaceSwitch())) return false
    try {
      await switchWorkspace(newPath)
      await refreshAll(); notifyVersionChange(); notifyStructureChange()
      return true
    } catch (error) {
      console.error('[App] title-bar Book switch failed', { from: workspace, to: newPath, error })
      toast.error(t('workbench.bookSwitcher.switchError'), { description: error instanceof Error ? error.message : String(error) })
      return false
    }
  }, [flushBeforeWorkspaceSwitch, notifyStructureChange, notifyVersionChange, refreshAll, t, workspace])

  const rewriteOpenPaths = useCallback((from: string, to: string) => {
    setOpenTabs((prev) => dedupeTabs(prev.map((tab) => {
      if (tab.kind !== 'file') return tab
      if (tab.path === from) return { ...tab, path: to }
      return tab.path.startsWith(`${from}/`) ? { ...tab, path: `${to}${tab.path.slice(from.length)}` } : tab
    })))
    setReferencePaneState((cur) => rewriteReferencePanePaths(cur, from, to))
    notifyVersionChange(); notifyStructureChange()
  }, [notifyStructureChange, notifyVersionChange])

  const syncManuscriptMutationState = useCallback(async (mutation: Pick<ManuscriptMutationResult, 'deleted_path' | 'renames'>) => {
    const { deleted_path: deletedPath, renames } = mutation
    await applyManuscriptMutation(mutation)
    setOpenTabs((prev) => dedupeTabs(prev.flatMap((tab): Tab[] => {
      if (tab.kind !== 'file') return [tab]
      if (deletedPath && isManuscriptPathWithin(deletedPath, tab.path)) return []
      const mapped = remapManuscriptPath(tab.path, renames)
      return [mapped === tab.path ? tab : { ...tab, path: mapped }]
    })))
    setActiveTabKey((cur) => {
      if (!cur?.startsWith('file:')) return cur
      const p = cur.slice(5)
      if (deletedPath && isManuscriptPathWithin(deletedPath, p)) return null
      const mapped = remapManuscriptPath(p, renames)
      return mapped === p ? cur : `file:${mapped}`
    })
    const curChapterId = useWorkspaceStore.getState().selectedChapterId
    if (curChapterId) {
      if (deletedPath && isManuscriptPathWithin(deletedPath, curChapterId)) setSelectedChapterId(undefined)
      else { const mapped = remapManuscriptPath(curChapterId, renames); if (mapped !== curChapterId) setSelectedChapterId(mapped) }
    }
    if (renames.length > 0) setReferencePaneState((cur) => remapReferencePanePaths(cur, renames))
    notifyVersionChange(); notifyStructureChange()
  }, [applyManuscriptMutation, notifyStructureChange, notifyVersionChange, setSelectedChapterId])

  const handleInsertManuscriptItem = useCallback(async (input: ManuscriptInsertInput) => {
    if (!projectId) throw new Error('A stable project identity is required for manuscript operations')
    return runWithDeferredFileEvents(async () => {
      if (!(await flushEditorDraft())) throw new Error(t('bookStructure.flushBeforeMutate'))
      const result = await insertBookChapter(projectId, input)
      await syncManuscriptMutationState(result)
      return result
    })
  }, [flushEditorDraft, projectId, runWithDeferredFileEvents, syncManuscriptMutationState, t])

  const handleDeleteManuscriptItem = useCallback(async (path: string, renumber: boolean) => {
    if (!projectId) throw new Error('A stable project identity is required for manuscript operations')
    return runWithDeferredFileEvents(async () => {
      if ((renumber || (selectedFile !== null && isManuscriptPathWithin(path, selectedFile))) && !(await flushEditorDraft())) {
        throw new Error(t('bookStructure.flushBeforeMutate'))
      }
      const result = await deleteBookChapter(projectId, path, renumber)
      await syncManuscriptMutationState(result)
      return result
    })
  }, [flushEditorDraft, projectId, runWithDeferredFileEvents, selectedFile, syncManuscriptMutationState, t])

  const handleRenumberApplied = useCallback(async (result: ManuscriptRenumberPreview) => {
    if (result.renames.length > 0) setManuscriptRenames((prev) => ({ renames: result.renames, nonce: (prev?.nonce ?? 0) + 1 }))
    await syncManuscriptMutationState({ renames: result.renames })
    if (result.renames.length > 0) toast.success(t('bookStructure.renumberSuccess', { count: result.renames.length }))
  }, [syncManuscriptMutationState, t])

  const handleSaveCurrentFile = useCallback(async (path: string, content: string, baseRevision: string) => {
    const saved = await saveFileDraft(path, content, baseRevision); notifyVersionChange(); return saved
  }, [notifyVersionChange, saveFileDraft])
  const handleCreateItem = useCallback(async (path: string, type: 'file' | 'dir') => { await createItem(path, type); notifyVersionChange(); notifyStructureChange() }, [createItem, notifyStructureChange, notifyVersionChange])
  const handleCopyItem = useCallback(async (from: string, to: string) => { await copyItem(from, to); notifyVersionChange(); notifyStructureChange() }, [copyItem, notifyStructureChange, notifyVersionChange])
  const handleDeleteItem = useCallback(async (path: string) => {
    if ((selectedFile === path || selectedFile?.startsWith(`${path}/`)) && !(await flushEditorDraft())) return
    await deleteItem(path)
    setOpenTabs((prev) => prev.filter((tab) => tab.kind !== 'file' || (tab.path !== path && !tab.path.startsWith(`${path}/`))))
    notifyVersionChange(); notifyStructureChange()
  }, [deleteItem, flushEditorDraft, notifyStructureChange, notifyVersionChange, selectedFile])
  const handleRenameItem = useCallback(async (path: string, newName: string) => {
    if ((selectedFile === path || selectedFile?.startsWith(`${path}/`)) && !(await flushEditorDraft())) return
    await renameItem(path, newName)
    const parent = path.replace(/\/[^/]*$/, '')
    rewriteOpenPaths(path, parent ? `${parent}/${newName}` : newName)
  }, [flushEditorDraft, renameItem, rewriteOpenPaths, selectedFile])
  const handleMoveItem = useCallback(async (from: string, to: string) => {
    if ((selectedFile === from || selectedFile?.startsWith(`${from}/`)) && !(await flushEditorDraft())) return
    await moveItem(from, to)
    rewriteOpenPaths(from, to)
  }, [flushEditorDraft, moveItem, rewriteOpenPaths, selectedFile])

  const handleSelectFile = useCallback(async (path: string) => {
    const key = `file:${path}`
    if (selectedFile === path && activeTabKey === key) return true
    if (selectedFile !== path && !(await flushEditorDraft())) return false
    if (selectedFile !== path) {
      const result = await selectFile(path)
      if (result === 'missing') setOpenTabs((prev) => prev.filter((t) => tabKey(t) !== key))
      if (result !== 'selected') return false
    }
    setSelectedChapterId(path)
    setOpenTabs((prev) => limitTabs(prev.some((t) => tabKey(t) === key) ? prev : [...prev, { kind: 'file', path }], key))
    setActiveTabKey(key)
    return true
  }, [activeTabKey, flushEditorDraft, limitTabs, selectFile, selectedFile, setSelectedChapterId])

  const handleOpenLoreTab = useCallback(async () => {
    const key = tabKey({ kind: 'lore' })
    if (activeTabKey === key) return true
    if (!(await flushEditorDraft())) return false
    setOpenTabs((cur) => limitTabs(cur.some((t) => t.kind === 'lore') ? cur : [...cur, { kind: 'lore' }], key))
    clearSelectedFile(); setActiveTabKey(key)
    return true
  }, [activeTabKey, clearSelectedFile, flushEditorDraft, limitTabs])

  const selectWorkspacePath = useCallback((path: string) => (isLoreItemsPath(path) ? handleOpenLoreTab() : handleSelectFile(path)), [handleOpenLoreTab, handleSelectFile])

  const handleSelectSearchResult = useCallback(async (result: WorkspaceSearchResult, query: string) => {
    if (isLoreItemsPath(result.path)) { void handleOpenLoreTab(); return }
    setSettingsOpen(false); setMode('ide'); setProjectVisible(true); setSidebarView('search')
    if (await handleSelectFile(result.path)) setEditorSearchIntent({ path: result.path, query, line: result.line, nonce: Date.now() })
  }, [handleOpenLoreTab, handleSelectFile, setMode, setProjectVisible, setSettingsOpen])

  const writingReferencePane = useWritingReferencePane({
    projectId, state: referencePaneState, setState: setReferencePaneState, summary, selectedFile, loreItems,
    fileDocuments, ensureFileDocument, selectPrimaryFile: handleSelectFile, outlineVisible: projectVisible, setOutlineVisible: setProjectVisible,
  })
  const handleToggleProjectVisible = useCallback(() => { writingReferencePane.clearAutoCollapsedOutline(); setProjectVisible((v) => !v) }, [setProjectVisible, writingReferencePane])

  const handleActivateTab = useCallback(async (tab: Tab) => {
    const key = tabKey(tab)
    if (tab.kind === 'lore') { await handleOpenLoreTab(); return }
    if (tab.kind === 'subagent' || selectedFile === tab.path) {
      if (activeTabKey !== key && !(await flushEditorDraft())) return
      setActiveTabKey(key)
      return
    }
    await handleSelectFile(tab.path)
  }, [activeTabKey, flushEditorDraft, handleOpenLoreTab, handleSelectFile, selectedFile])

  const handleCloseTab = useCallback(async (tab: Tab) => {
    const key = tabKey(tab)
    const idx = openTabs.findIndex((item) => tabKey(item) === key)
    if (idx === -1) return
    if (tab.kind === 'file') {
      const ok = activeTabKey === key
        ? await flushEditorDraft()
        : await flushRegisteredDirtyDrafts((g) => g.fileName === tab.path && (!projectId || g.workspace === projectId))
      if (!ok) return
    } else if (activeTabKey === key && tab.kind !== 'subagent' && !(await flushEditorDraft())) return
    const next = openTabs.filter((item) => tabKey(item) !== key)
    setOpenTabs(next)
    if (activeTabKey !== key) return
    if (next.length === 0) { setActiveTabKey(null); clearSelectedFile(); return }
    const retKey = tab.kind === 'subagent' ? tab.returnTabKey : null
    await handleActivateTab((retKey ? next.find((i) => tabKey(i) === retKey) : null) ?? next[idx] ?? next[idx - 1] ?? next[0])
  }, [activeTabKey, clearSelectedFile, flushEditorDraft, handleActivateTab, openTabs, projectId])

  const handleOpenWritingSubAgentSession = useCallback(async (target: AgentSubAgentSessionTarget) => {
    if (target.parentSessionId !== writingAgentConversation.sessionId) return
    if (activeTabKey !== WRITING_SUBAGENT_TAB_KEY && !(await flushEditorDraft())) return
    setOpenTabs((cur) => {
      const existing = cur.find((t) => t.kind === 'subagent')
      const nextTab: Tab = {
        kind: 'subagent', parentSessionId: target.parentSessionId, sessionKey: target.sessionKey, title: target.name,
        returnTabKey: existing?.kind === 'subagent' && activeTabKey === WRITING_SUBAGENT_TAB_KEY ? existing.returnTabKey : activeTabKey,
      }
      return existing ? cur.map((t) => (t.kind === 'subagent' ? nextTab : t)) : [...cur, nextTab]
    })
    setActiveTabKey(WRITING_SUBAGENT_TAB_KEY)
  }, [activeTabKey, flushEditorDraft, writingAgentConversation.sessionId])

  useEffect(() => {
    if (!writingAgentConversation.sessionId) return
    const sub = openTabs.find((t) => t.kind === 'subagent')
    if (sub && sub.parentSessionId !== writingAgentConversation.sessionId) void handleCloseTab(sub)
  }, [handleCloseTab, openTabs, writingAgentConversation.sessionId])

  const handleToggleTabPin = useCallback((tab: Tab) => setOpenTabs((cur) => setTabPinned(cur, tabKey(tab), !tab.pinned)), [])
  const handleMoveTab = useCallback((src: string, dst: string) => setOpenTabs((cur) => reorderTabs(cur, src, dst)), [])
  const triggerSave = useCallback(() => setSaveSignal((v) => v + 1), [])
  const continueWriting = useCallback(() => dispatchWritingAgentPrompt(t('command.continueWritingPrompt'), true, true), [dispatchWritingAgentPrompt, t])
  const handleSetChapterConfirmed = useCallback(async (path: string, confirmed: boolean) => {
    if (!projectId) return
    await setProjectChapterConfirmed(projectId, path, confirmed)
    await refreshSummary({ showLoading: false, clearOnError: false })
  }, [projectId, refreshSummary])

  const openGlobalSearchWithQuery = useCallback((initialQuery?: string) => {
    setSettingsOpen(false); setMode('ide'); setProjectVisible(true); setSidebarView('search')
    if (initialQuery !== undefined) setSearchQueryIntent((cur) => ({ query: initialQuery, nonce: (cur?.nonce || 0) + 1 }))
  }, [setMode, setProjectVisible, setSettingsOpen])

  const handleOnboardingNavigate = useCallback((target: OnboardingNavigationTarget, prompt?: string) => {
    if (target === 'settings-model') { requestSettingsSection('model'); return }
    if (target === 'writing-agent') { if (prompt) dispatchWritingAgentPrompt(prompt); else { handleSetMode('ide'); handleSetRightPanel('ai') } return }
    if (target === 'interactive') { setInteractiveSubmode('story'); handleSetMode('interactive'); return }
    const mapped = ONBOARDING_MODE_MAP[target]
    if (mapped) handleSetMode(mapped)
  }, [dispatchWritingAgentPrompt, handleSetMode, handleSetRightPanel, setInteractiveSubmode])

  useWorkspaceHotkeys({
    onSave: triggerSave,
    onOpenCommand: () => setCommandOpen(!useWorkspaceStore.getState().commandOpen),
    onOpenSearch: () => openGlobalSearchWithQuery(),
    onGenerate: continueWriting,
    onOpenDiff: () => handleSetMode('versions'),
    onToggleRightPanel: () => { if (mode === 'interactive') toggleInteractiveRightPanel(); else if (mode === 'ide') handleSetRightPanel(rightPanel ? null : 'ai') },
    onToggleReferencePane: () => { if (mode === 'ide' && !settingsOpen) writingReferencePane.togglePane() },
  })

  const readingDraft = useLayeredSettingsDraft({ target: GLOBAL_SETTINGS_TARGET, layer: 'user', sourcePrefix: 'editor-reading-typography' })
  const readingFontFamily = readingDraft.draft.reading_font_family?.trim() || readingDraft.layered?.effective.reading_font_family?.trim() || 'apple-system'
  const readingFontSize = normalizeReadingFontSize(readingDraft.draft.reading_font_size ?? readingDraft.layered?.effective.reading_font_size)
  const updateReadingFontFamily = useCallback((fontFamily: string) => {
    applyReadingTypographySettings({ readingFont: fontFamily, readingFontSize })
    readingDraft.setDraft((cur) => ({ ...cur, reading_font_family: fontFamily }))
  }, [readingDraft.setDraft, readingFontSize])
  const updateReadingFontSize = useCallback((size: number) => {
    const normalized = normalizeReadingFontSize(size)
    applyReadingTypographySettings({ readingFont: readingFontFamily, readingFontSize: normalized })
    readingDraft.setDraft((cur) => ({ ...cur, reading_font_size: normalized }))
  }, [readingDraft.setDraft, readingFontFamily])
  const readingTypography = useMemo(() => ({
    fontFamily: readingFontFamily, fontSize: readingFontSize, loading: readingDraft.layered === null,
    status: readingDraft.autosaveStatus, error: readingDraft.autosaveError || readingDraft.error,
    onFontFamilyChange: updateReadingFontFamily, onFontSizeChange: updateReadingFontSize, onRetry: readingDraft.saveNow,
  }), [readingDraft.autosaveError, readingDraft.autosaveStatus, readingDraft.error, readingDraft.layered, readingDraft.saveNow, readingFontFamily, readingFontSize, updateReadingFontFamily, updateReadingFontSize])

  const openToolNavigationTarget = useCallback((target: ToolNavigationTarget) => {
    if (target.kind === 'workspace_file') {
      handleSetMode('ide')
      if (target.search) void handleSelectSearchResult({ path: target.path, line: target.search.line, column: 1, preview: '', match_text: target.search.query }, target.search.query)
      else void selectWorkspacePath(target.path)
      return
    }
    setToolNavigationIntent({ target, nonce: ++navNoncesRef.current.tool })
    if (target.kind === 'lore_item') {
      setActiveLoreId(target.id ?? loreItems.find((item) => target.name && item.name.trim().toLowerCase() === target.name.trim().toLowerCase())?.id ?? null)
      handleSetMode('lore')
      return
    }
    if (target.resource === 'skill') handleSetMode('skills')
    else if (target.resource === 'agent_profile') handleSetMode('agents')
    else if (target.resource === 'automation') { if (target.id) requestAutomationNavigation({ taskId: target.id, projectId, workspace }); handleSetMode('automations') }
    else handleSetMode('presets')
  }, [handleSelectSearchResult, handleSetMode, loreItems, projectId, selectWorkspacePath, workspace])

  const openTrajectory = useCallback((target: TrajectoryNavigationTarget) => {
    if (developerMode !== true) return
    setTrajectoryNavigationIntent({ ...target, nonce: ++navNoncesRef.current.trajectory })
    handleSetMode('trajectory')
  }, [developerMode, handleSetMode])

  const aiVisible = rightPanel === 'ai'
  const showAgent = useCallback(() => handleSetRightPanel('ai'), [handleSetRightPanel])
  const toggleAgent = useCallback(() => handleSetRightPanel(aiVisible ? null : 'ai'), [aiVisible, handleSetRightPanel])
  const changeReview = useWritingChangeReview({
    projectId, workspace, contextKey: writingAgentConversation.sessionId, hostActive: mode === 'ide' && !settingsOpen,
    selectedFile, agentVisible: aiVisible, onBeforeOpen: flushBeforeWorkspaceSwitch, onShowAgent: showAgent,
  })
  const documentReview = useDocumentReview({ projectId, agentVisible: (mode === 'ide' && aiVisible) || mode === 'agentchat', onShowAgent: showAgent })
  const reviewFeedback = useMemo<ReviewFeedbackBatch>(() => [changeReview.reviewFeedback, documentReview.feedback].filter((f): f is ReviewFeedbackSelection => Boolean(f)), [changeReview.reviewFeedback, documentReview.feedback])
  const documentReviewController = useMemo(() => ({ comments: documentReview.visibleComments, onCreate: documentReview.addComment, onUpdate: documentReview.editComment, onDelete: documentReview.removeComment }), [documentReview.addComment, documentReview.editComment, documentReview.removeComment, documentReview.visibleComments])
  const removeActiveReviewFeedback = useCallback((sel: ReviewFeedbackSelection, id: string) => { if (sel.source === 'document') documentReview.removeFeedback(id); else changeReview.removeReviewFeedback(id) }, [changeReview.removeReviewFeedback, documentReview.removeFeedback])
  const submitActiveReviewFeedback = useCallback((batch: ReviewFeedbackBatch) => { for (const sel of batch) if (sel.source === 'document') documentReview.submitFeedback(sel); else changeReview.submitReviewFeedback(sel) }, [changeReview.submitReviewFeedback, documentReview.submitFeedback])
  const restoreActiveReviewFeedback = useCallback((batch: ReviewFeedbackBatch) => { for (const sel of batch) if (sel.source === 'document') documentReview.restoreFeedback(sel); else changeReview.restoreReviewFeedback(sel) }, [changeReview.restoreReviewFeedback, documentReview.restoreFeedback])
  const reviewFeedbackNav = useReviewFeedbackNavigation({ workspace, selectedFile, onSelectFile: selectWorkspacePath, onOpenLoreTab: handleOpenLoreTab, onOpenChangeReview: changeReview.openChangeReview })

  const currentBookName = workspaceLoaded
    ? summary?.title?.trim() || books.find((b) => b.path === workspace)?.name?.trim() || workspace.replace(/\/+$/, '').split('/').pop() || t('workbench.noBook')
    : t('common.loading')
  const currentChapter = useMemo(() => (selectedFile ? summary?.chapters?.find((c) => c.path === selectedFile) : undefined), [selectedFile, summary?.chapters])
  const activeTab = openTabs.find((tab) => tabKey(tab) === activeTabKey) ?? null
  const projectFileTree = useMemo(() => buildProjectFileTreeFromNodes(tree), [tree])
  const fileSuggestions = useMemo(() => flattenFileTree(tree), [tree])
  const ideContext = useMemo(() => ({ currentFile: selectedFile || undefined, openFiles: openTabs.flatMap((t) => (t.kind === 'file' ? [t.path] : [])) }), [openTabs, selectedFile])
  const loreReferenceLabels = useMemo(() => Object.fromEntries(loreItems.map((item) => [item.id, item.name])), [loreItems])
  const loreSuggestions = useMemo(() => loreItems.map((item) => ({
    value: item.id, label: item.name,
    description: t('planning.loreDescription', {
      type: loreCategories.find((c) => c.id === item.type)?.name || loreTypeLabel(item.type, t),
      importance: loreImportanceLabel(item.importance, t), loadMode: loreLoadModeLabel(item.load_mode, t),
      tags: item.tags?.length ? ` · ${item.tags.join(i18n.language.startsWith('zh') ? '、' : ', ')}` : '',
      brief: item.brief_description ? t('planning.loreBrief', { brief: item.brief_description }) : '',
    }),
  })), [i18n.language, loreCategories, loreItems, t])
  const loreEmpty = Boolean(workspace) && loreItems.length === 0
  const resourceTarget = useMemo(() => (projectId.trim() ? projectResourceTarget(projectId) : GLOBAL_RESOURCE_TARGET), [projectId])
  const bookCreation = useMemo(() => ({ beforeCreate: flushBeforeWorkspaceSwitch, onCreated: handleBookCreated }), [flushBeforeWorkspaceSwitch, handleBookCreated])
  const toolNavigation = useMemo(() => ({ workspace, open: openToolNavigationTarget }), [openToolNavigationTarget, workspace])
  const trajectoryNavigation = useMemo(() => ({ enabled: developerMode === true, intent: trajectoryNavigationIntent, open: openTrajectory }), [developerMode, openTrajectory, trajectoryNavigationIntent])

  useEffect(() => {
    if (!projectId) return
    const targetId = currentCommandTargetId({ mode, settingsOpen, selectedFile, currentStoryId: activeStoryId, activeLoreId })
    if (targetId) recordRecentCommandId(projectId, targetId)
  }, [activeLoreId, activeStoryId, mode, projectId, selectedFile, settingsOpen])

  const swapReferenceWithPrimary = useCallback(async (target: WritingReferenceTarget) => {
    if (target.kind === 'lore-item') { openToolNavigationTarget({ kind: 'lore_item', id: target.itemId }); return }
    await writingReferencePane.swapWithPrimary(target)
  }, [openToolNavigationTarget, writingReferencePane])
  const activeReferenceTarget = currentReferenceTarget(referencePaneState)
  const swapActiveReferenceTarget = useCallback(() => { if (activeReferenceTarget) void swapReferenceWithPrimary(activeReferenceTarget) }, [activeReferenceTarget, swapReferenceWithPrimary])
  const openFileInReference = useCallback((path: string) => writingReferencePane.openTarget({ kind: 'file', path }), [writingReferencePane])

  const requestChapterIllustration = useCallback((chapterPath: string) => {
    const target = currentChapter?.path || chapterPath || selectedFile || ''
    if (!target) return
    dispatchWritingAgentPrompt([
      '/chapter-illustration', '', `目标章节 / Target chapter: ${target}`, '',
      '请基于这个章节生成一张非剧透插画。只生成图像和 meta.json，不要自动插入正文；生成后等待我手动点击“插入正文”。',
    ].join('\n'), true)
  }, [currentChapter?.path, dispatchWritingAgentPrompt, selectedFile])

  const insertIllustrationIntoEditor = useCallback((illustration: ChapterIllustration) => {
    const apply = () => setIllustrationInsertSignal((cur) => ({ illustration, nonce: (cur?.nonce || 0) + 1 }))
    if (illustration.chapter_path && selectedFile !== illustration.chapter_path) {
      void Promise.resolve(selectWorkspacePath(illustration.chapter_path)).then((ok) => { if (ok !== false) window.setTimeout(apply, 0) })
    } else apply()
  }, [selectWorkspacePath, selectedFile])

  const handleCharacterCardImported = useCallback(async (result: CharacterCardImportResult, targetMode: CharacterCardTargetMode) => {
    await (targetMode === 'new_book' ? refreshAll() : refresh())
    setMode('lore')
    window.setTimeout(() => notifyLoreUpdated({ projectId: result.project_id || projectId, ids: result.item_ids, source: 'character-card-import' }), 0)
    notifyVersionChange(); notifyStructureChange()
  }, [notifyStructureChange, notifyVersionChange, projectId, refresh, refreshAll, setMode])

  const routeHost = useWorkbenchRouteHost({ mode, rightPanel, settingsOpen })
  const presentedRoute = routeHost.route
  const writingAgentActive = presentedRoute === 'ide-writing' && (isMobile || routeHost.rightPanel === 'ai')
  const reviewVisible = Boolean(changeReview.activeReviewThreadID)

  const writingAgentPanel = (
    <StableWritingAgentWorkspace
      key={projectId} projectId={projectId} workspace={workspace} active={writingAgentActive} chrome="panel"
      composerSettings={composerSettings} currentChapter={currentChapter} selectedFile={selectedFile}
      tellers={tellers} imagePresets={imagePresets} references={composerContext.references}
      loreReferences={composerContext.loreReferences} loreReferenceLabels={loreReferenceLabels} loreSuggestions={loreSuggestions}
      styleScenes={composerContext.styleScenes} textSelections={composerContext.textSelections} fileSuggestions={fileSuggestions}
      ideContext={ideContext} onReferenceRemove={composerContext.removeReference} onLoreReferenceAdd={composerContext.addLoreReference}
      onLoreReferenceRemove={composerContext.removeLoreReference} onStyleSceneAdd={composerContext.addStyleScene}
      onStyleSceneRemove={composerContext.removeStyleScene} onTextSelectionRemove={composerContext.removeTextSelection}
      onInsertIllustration={insertIllustrationIntoEditor} reviewFeedback={reviewFeedback}
      onReviewFeedbackOpen={reviewFeedbackNav.open} onReviewFeedbackRemove={removeActiveReviewFeedback}
      onReviewFeedbackSubmitted={submitActiveReviewFeedback} onReviewFeedbackSubmissionFailed={restoreActiveReviewFeedback}
      onOpenChangeReview={(threadID, groupID) => { void changeReview.openChangeReview(threadID, groupID) }}
      onWorkspaceChanged={notifyExternalStructureChange}
      activeSubAgentSession={activeTab?.kind === 'subagent' ? { parentSessionId: activeTab.parentSessionId, sessionKey: activeTab.sessionKey, name: activeTab.title } : null}
      onSubAgentSessionOpen={handleOpenWritingSubAgentSession}
      onConversationStateChange={setWritingAgentConversation}
      sessionRailVisible={railVisible} onSessionRailVisibleChange={updateRailVisibility}
    />
  )

  const writingInfoActions = useMemo(() => (
    <IdeWritingInfoActions
      projectVisible={projectVisible} referencePaneOpen={referencePaneState.open} aiVisible={aiVisible}
      onToggleProjectVisible={handleToggleProjectVisible} onToggleReferencePane={writingReferencePane.togglePane} onToggleAgent={toggleAgent}
    />
  ), [aiVisible, handleToggleProjectVisible, projectVisible, referencePaneState.open, toggleAgent, writingReferencePane.togglePane])

  const sidebar = (
    <WritingSidebar
      sidebarView={sidebarView} loading={loading} projectId={projectId} workspace={workspace} tree={tree}
      chapters={summary?.chapters ?? EMPTY_CHAPTERS} structure={summary?.structure} manuscript={summary?.manuscript}
      summaryAvailable={Boolean(summary)} ideas={summary?.ideas} outline={summary?.outline}
      chapterPlans={summary?.chapter_plans ?? EMPTY_CHAPTER_PLANS} selectedFile={selectedFile}
      loreTabActive={activeTab?.kind === 'lore'} revealRequest={outlineRevealRequest} searchQueryIntent={searchQueryIntent}
      projectExplorerRefreshSignal={projectExplorerRefreshSignal} onSetSidebarView={setSidebarView}
      onSelectOutlineFile={selectWorkspacePath} onOpenLoreTab={handleOpenLoreTab} onOpenInReference={openFileInReference}
      onReferenceFile={composerContext.addReference}
      onRevealFile={async (path) => { if (!projectVisible) handleToggleProjectVisible(); setSidebarView('files'); await Promise.resolve(selectWorkspacePath(path)) }}
      onRenameItem={handleRenameItem} onDeleteItem={handleDeleteItem} onInsertManuscriptItem={handleInsertManuscriptItem}
      onDeleteManuscriptItem={handleDeleteManuscriptItem}
      onRenumberChapters={() => setRenumberBook({ project_id: projectId, name: currentBookName })}
      onExportTxt={projectId ? (initialTargetPath) => setExportBookTarget({ project_id: projectId, name: currentBookName, initialTargetPath }) : undefined}
      manuscriptRenames={manuscriptRenames}
      onRequestBookSettingCreate={(item) => dispatchWritingAgentPrompt(t('planning.bookSettingCreatePrompt', item))}
      onSetChapterConfirmed={handleSetChapterConfirmed} onSelectSearchResult={handleSelectSearchResult}
      onBeforeReplace={flushBeforeWorkspaceSwitch}
      onChangeStructure={() => setStructureBook({ project_id: projectId, name: currentBookName })}
      onExternalContentChange={notifyExternalContentChange} onSelectFile={selectWorkspacePath}
      onCreateItem={handleCreateItem} onCopyItem={handleCopyItem} onMoveItem={handleMoveItem} onRefreshWorkspace={refresh}
    />
  )

  const main = (
    <main className="relative h-full min-w-0 overflow-hidden bg-[var(--nova-bg)]">
      <WritingMainRoute
        visible={presentedRoute === 'ide-writing'} loadingLabel={t('router.loading')} projectId={projectId} workspace={workspace}
        fileTree={projectFileTree} activeReviewThreadID={changeReview.activeReviewThreadID} activeReviewRequest={changeReview.activeReviewRequest}
        submittedReviewCommentIDs={changeReview.submittedReviewCommentIDs} isStreaming={writingAgentConversation.isStreaming}
        selectedFile={selectedFile} fileDocument={fileDocument} fileDocuments={fileDocuments} agentVisible={aiVisible}
        tabs={openTabs} activeTabKey={activeTabKey} activeTab={activeTab} subAgentConversation={writingAgentConversation}
        summary={summary} tabActions={writingInfoActions} saveSignal={saveSignal}
        editorAutoSaveEnabled={editorAutoSaveEnabled} editorAutoSaveDelayMs={editorAutoSaveDelayMs}
        editorSearchIntent={editorSearchIntent?.path === selectedFile && fileDocument?.path === selectedFile ? editorSearchIntent : null}
        illustrationInsertSignal={illustrationInsertSignal} documentReview={documentReviewController}
        documentReviewNavigationTarget={reviewFeedbackNav.target} toolNavigationIntent={toolNavigationIntent}
        readingTypography={readingTypography} loreEmpty={loreEmpty} loreItems={loreItems}
        referencePaneState={referencePaneState} referenceFileLoadStatus={writingReferencePane.fileLoadStatus}
        onToggleAgent={toggleAgent} onCloseReview={changeReview.closeChangeReview}
        onOpenReviewFile={async (path) => { if ((await selectWorkspacePath(path)) !== false) changeReview.closeChangeReview() }}
        onWorkspaceChanged={notifyExternalStructureChange} onFeedbackCommentsChange={changeReview.selectReviewFeedback}
        onActivateTab={handleActivateTab} onCloseTab={handleCloseTab} onToggleTabPin={handleToggleTabPin} onMoveTab={handleMoveTab}
        onEditorFlushHandlerChange={handleEditorFlushChange}
        onOpenLoreLibrary={() => { void flushBeforeWorkspaceSwitch().then((ok) => { if (ok) handleSetMode('lore') }) }}
        onReferenceFile={composerContext.addReference}
        onReferenceLoreItem={(id) => { composerContext.addLoreReference(id); handleSetRightPanel('ai') }}
        onOpenReferenceTarget={writingReferencePane.openTarget} onNavigateReferenceHistory={writingReferencePane.navigateHistory}
        onSwapReferenceWithPrimary={swapReferenceWithPrimary} onCloseReferencePane={writingReferencePane.closePane}
        onRetryReferenceFile={writingReferencePane.retryFileLoad} onRegisterCenterWidthGetter={writingReferencePane.registerCenterWidthGetter}
        onSelectFile={selectWorkspacePath} onSaveCurrentFile={handleSaveCurrentFile} onQuoteSelection={composerContext.addTextSelection}
        onRevealChapter={(path) => { if (!projectVisible) handleToggleProjectVisible(); setSidebarView('outline'); setOutlineRevealRequest((c) => ({ path, nonce: (c?.nonce || 0) + 1 })) }}
        onGenerateIllustration={requestChapterIllustration}
        emptyText={t('router.chooseFile')} emptyLoreTitle={t('loreInit.ideTitle')} emptyLoreDescription={t('loreInit.ideDescription')}
        emptyLoreAction={t('loreInit.ideAction')} onRequestWritingInit={() => dispatchWritingAgentPrompt(t('writingAgent.initPrompt'))}
      />
      <SharedWorkbenchRoutes
        route={presentedRoute} isMounted={routeHost.isMounted} loadingLabel={t('router.loading')}
        resourceTarget={resourceTarget} toolNavigationIntent={toolNavigationIntent}
        interactive={{
          projectId, workspace, active: presentedRoute === 'interactive', imagePresets, loreEmpty, loreItems,
          navigationIntent: interactiveNavigationIntent, onRequestLoreInit: () => handleSetMode('lore'),
          onOpenPresets: () => handleSetMode('presets'), rightPanelVisible: interactiveRightVisible, onToggleRightPanel: toggleInteractiveRightPanel,
        }}
        versions={{ projectId, workspace, refreshSignal: versionRefreshSignal, visible: mode === 'versions' }}
        lore={{
          mode: 'lore', projectId, documentReview: documentReviewController,
          documentReviewNavigationIntent: reviewFeedbackNav.target?.target.kind === 'lore_item' ? reviewFeedbackNav.target : null,
          onFlushHandlerChange: handleLoreFlushChange, toolNavigationIntent,
        }}
        presets={{
          mode: 'teller', projectId, tellers, imagePresets, onTellersChange: setTellers,
          onImagePresetsChange: setImagePresets, toolNavigationIntent,
        }}
        plugin={{
          projectId, route: mode, visible: presentedRoute === 'plugin', loreReferenceLabels, loreSuggestions,
          onFlushHandlerChange: handlePluginFlushChange, onChooseProject: () => handleSetMode('books'),
        }}
        home={{
          workspace, novaDir, books, bookSortMode, onSwitch: handleWorkspaceSwitch, onBeforeSwitch: flushBeforeWorkspaceSwitch,
          onBooksChange: refreshBooks, onOpenCharacterCardImport: () => setCharacterCardDialogOpen(true),
          onBookImported: () => handleSetMode(lastCreationRoute),
        }}
        automations={{ projectId, workspace, onOpenAgentChat: () => handleSetMode('agentchat') }}
        agentChat={{
          retentionKey: workspace, projectId, novaDir, composerSettings, tellers, imagePresets,
          autoSaveEnabled: editorAutoSaveEnabled, autoSaveDelayMs: editorAutoSaveDelayMs, readingTypography,
          onBeforeCreateBook: flushBeforeWorkspaceSwitch, onBookCreated: handleBookCreated, onBooksChange: refreshBooks,
          onFlushHandlerChange: handleAgentChatFlushChange, onWorkspaceChanged: handleReviewedWorkspaceChange,
        }}
      />
    </main>
  )

  return (
    <NovaMotionProvider intensity={motionIntensity}>
      <AgentTraceDisplayProvider value={agentTraceDisplay}>
        <AnalyticsNotice onReadyChange={setAnalyticsReady} />
        <TrajectoryNavigationProvider value={trajectoryNavigation}>
          <ToolNavigationProvider value={toolNavigation}>
            <PluginWorkspaceProvider>
              <WorkbenchShell
                mode={mode} presentedLayout={routeHost.layout} currentBookName={currentBookName} workspace={workspace}
                books={books} summary={summary} projectVisible={projectVisible && !reviewVisible}
                activityBarExpanded={activityBarExpanded} rightPanelRailVisible={railVisible && !reviewVisible}
                centerFocus={reviewVisible} settingsOpen={settingsOpen} developerMode={developerMode === true}
                sidebar={sidebar} main={<BookCreationProvider value={bookCreation}>{main}</BookCreationProvider>}
                rightPanelContent={writingAgentActive ? (agentPortalHost ? agentPortalSlot : writingAgentPanel) : null}
                notice={notice} onSetMode={handleSetMode} onToggleActivityBarExpanded={toggleActivityBarExpanded}
                onSetInteractiveSubmode={setInteractiveSubmode} onToggleSettings={toggleSettings}
                onCloseSettings={closeSettings} onQuickSwitchBook={quickSwitchBook} onDismissNotice={dismissNotice}
              />
              {agentPortalHost ? createPortal(writingAgentPanel, agentPortalHost, 'workbench-agent-panel') : null}
              <BookExportDialog book={exportBookTarget} onClose={() => setExportBookTarget(null)} onBeforeExport={flushBeforeWorkspaceSwitch} />
              <BookStructureDialog book={structureBook} onClose={() => setStructureBook(null)} onBeforeApply={flushBeforeWorkspaceSwitch} onApplied={async () => { await refreshBooks(); await handleWorkspaceSwitch(workspace) }} />
              <ChapterRenumberDialog projectId={renumberBook?.project_id ?? null} bookName={renumberBook?.name} structure={summary?.structure} onClose={() => setRenumberBook(null)} onBeforeApply={flushBeforeWorkspaceSwitch} onRunMutation={runWithDeferredFileEvents} onApplied={handleRenumberApplied} />
              <WorkbenchCommandPalette
                open={commandOpen} onOpenChange={setCommandOpen} mode={mode} settingsOpen={settingsOpen}
                developerMode={developerMode === true} projectId={projectId} workspace={workspace} books={books}
                summary={summary} selectedFile={selectedFile} activeLoreId={activeLoreId} loreItems={loreItems}
                loreCategories={loreCategories} isStreaming={writingAgentConversation.isStreaming}
                onSetMode={handleSetMode} onToggleSettings={toggleSettings} onCloseSettings={closeSettings}
                onQuickSwitchBook={quickSwitchBook} onSave={triggerSave} onContinueWriting={continueWriting}
                onOpenGlobalSearch={openGlobalSearchWithQuery} onToggleWritingSidebar={handleToggleProjectVisible}
                onToggleWritingAgent={toggleAgent} referencePaneOpen={referencePaneState.open}
                canSwapReferencePane={Boolean(activeReferenceTarget)} onToggleReferencePane={writingReferencePane.togglePane}
                onSwapReferencePane={swapActiveReferenceTarget} onOpenFileInReference={openFileInReference}
                onToggleInteractiveRightPanel={toggleInteractiveRightPanel}
                onNavigateInteractive={(intent) => { setInteractiveNavigationIntent({ ...intent, nonce: ++navNoncesRef.current.interactive }); if (settingsOpen) closeSettings(); handleSetMode('interactive') }}
                onBeforeNavigate={flushBeforeWorkspaceSwitch} onSnapshotCreated={notifyVersionChange}
              />
            </PluginWorkspaceProvider>
          </ToolNavigationProvider>
        </TrajectoryNavigationProvider>
        <CharacterCardImportModal
          open={characterCardDialogOpen} onOpenChange={setCharacterCardDialogOpen} workspace={workspace}
          projectId={projectId} currentBookName={currentBookName} novaDir={novaDir} onImported={handleCharacterCardImported}
        />
        <SoftwareUpdateMonitor onCheckResult={applyUpdateCheckResult} />
        <OnboardingGuide
          workspaceReady={workspaceLoaded && booksLoaded && analyticsReady} mode={mode} rightPanel={rightPanel}
          settingsOpen={settingsOpen} workspace={workspace} booksCount={books.length} currentBookName={currentBookName}
          messages={writingAgentConversation.messages} isStreaming={writingAgentConversation.isStreaming}
          onNavigate={handleOnboardingNavigate}
        />
      </AgentTraceDisplayProvider>
    </NovaMotionProvider>
  )
}

export default App

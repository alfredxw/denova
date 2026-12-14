import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import {
  ArrowLeftRight, BarChart3, BookMarked, BookOpen, Bot, Camera, Clock3, Columns2, Database, Eye,
  FileText, Gamepad2, GitBranch, History, Languages, Moon, Package, PanelLeft, PanelRight, PenLine,
  Plus, Puzzle, Route, Save, Search, Settings, SlidersHorizontal, Sparkles, Sun, Terminal,
} from 'lucide-react'
import { toast } from '@/lib/toast'
import { CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandSeparator, CommandShortcut } from '@/components/ui/command'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import { readStoredHiddenActivityIDs } from '@/components/workbench/workbench-activity-order'
import { useInteractiveStore } from '@/features/interactive/stores/interactive-store'
import { getMentionStories } from '@/features/lore/mentions-api'
import { readLoreLensPreferences, updateLoreLensPreferences } from '@/features/lore/lore-lens-preferences'
import { loreTypeLabel } from '@/features/lore/options'
import { requestSettingsSection } from '@/features/onboarding/events'
import { localized } from '@/features/platform/api'
import { usePluginLauncher } from '@/features/platform/PluginWorkspace'
import { usePluginPages } from '@/features/platform/use-plugin-pages'
import { useLocalAccess } from '@/features/remote-access/api'
import { GLOBAL_SETTINGS_TARGET, patchSettings } from '@/features/settings/api'
import { settingsQueryOptions } from '@/features/settings/query'
import { SETTINGS_SECTIONS } from '@/features/settings/settings-sections'
import { createVersion, type BookRecord, type LoreCategory, type LoreItem, type WorkspaceSummary } from '@/lib/api'
import { isComposingKeyboardEvent } from '@/lib/keyboard'
import type { WorkspaceMode } from '@/stores/workspace-store'
import { useRecentCommandIds } from './mru'
import { buildCommandPaletteSections, prepareCommandEntries } from './scorer'
import type { CommandPaletteEntry, CommandPaletteGroupId, CommandPaletteScope, InteractiveNavigationIntent } from './types'

const FALLBACK_SEARCH_VALUE = '__command_palette_fallback_search__'
const EMPTY_LIST: readonly never[] = []
const SCOPE_CHIPS: readonly { scope: Exclude<CommandPaletteScope, 'all'>; prefix: string; labelKey: string }[] = [
  { scope: 'commands', prefix: '>', labelKey: 'command.scope.commands' },
  { scope: 'lore', prefix: '@', labelKey: 'command.scope.lore' },
  { scope: 'content', prefix: '#', labelKey: 'command.scope.content' },
  { scope: 'navigate', prefix: '/', labelKey: 'command.scope.navigate' },
]
const GROUP_LABEL_KEYS: Record<CommandPaletteGroupId, string> = {
  recent: 'command.group.recent', actions: 'command.group.actions', chapters: 'command.group.chapters', lore: 'command.group.lore',
  stories: 'command.group.stories', routes: 'command.group.routes', books: 'command.group.books', settings: 'command.group.settings',
}

export const isMacPlatform = () => typeof navigator !== 'undefined' && /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgent)
export const commandPaletteShortcutLabel = () => (isMacPlatform() ? '⌘K' : 'Ctrl+K')

export function currentCommandTargetId(params: { mode: WorkspaceMode; settingsOpen: boolean; selectedFile: string | null; currentStoryId: string; activeLoreId?: string | null }): string | null {
  if (params.settingsOpen) return null
  if (params.mode === 'ide' && params.selectedFile) return `chapter:${params.selectedFile}`
  if (params.mode === 'interactive' && params.currentStoryId) return `story:${params.currentStoryId}`
  if (params.mode === 'lore' && params.activeLoreId) return `lore:${params.activeLoreId}`
  return `route:${params.mode}`
}

export interface WorkbenchCommandPaletteProps {
  open: boolean; onOpenChange: (open: boolean) => void; mode: WorkspaceMode; settingsOpen: boolean; developerMode: boolean
  projectId: string; workspace: string; books: BookRecord[]; summary: WorkspaceSummary | null; selectedFile: string | null
  activeLoreId?: string | null; loreItems: LoreItem[]; loreCategories: LoreCategory[]; isStreaming: boolean
  onSetMode: (mode: WorkspaceMode) => void; onToggleSettings: () => void; onCloseSettings: () => void
  onQuickSwitchBook: (path: string) => Promise<boolean>; onSave: () => void; onContinueWriting: () => void
  onOpenGlobalSearch: (initialQuery?: string) => void; onToggleWritingSidebar: () => void; onToggleWritingAgent: () => void
  referencePaneOpen?: boolean; canSwapReferencePane?: boolean; onToggleReferencePane?: () => void
  onSwapReferencePane?: () => void; onOpenFileInReference?: (path: string) => void
  onToggleInteractiveRightPanel: () => void; onNavigateInteractive: (intent: Omit<InteractiveNavigationIntent, 'nonce'>) => void
  onBeforeNavigate?: () => Promise<boolean>; onSnapshotCreated?: () => void
}

/** Unified workbench command palette and cross-surface quick switcher across Writing, Game, and Lore. */
export function WorkbenchCommandPalette(props: WorkbenchCommandPaletteProps) {
  const {
    open, onOpenChange, mode, settingsOpen, developerMode, projectId, workspace, books, summary, selectedFile,
    activeLoreId, loreItems, loreCategories, isStreaming, onSetMode, onToggleSettings, onCloseSettings,
    onQuickSwitchBook, onSave, onContinueWriting, onOpenGlobalSearch, onToggleWritingSidebar, onToggleWritingAgent,
    referencePaneOpen = false, canSwapReferencePane = false, onToggleReferencePane, onSwapReferencePane,
    onOpenFileInReference, onToggleInteractiveRightPanel, onNavigateInteractive, onBeforeNavigate, onSnapshotCreated,
  } = props
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const toolNavigation = useToolNavigation()
  const openPluginLauncher = usePluginLauncher()
  const localAccess = useLocalAccess()
  const pluginPages = usePluginPages().data ?? []
  const statisticsEnabled = useQuery(settingsQueryOptions(GLOBAL_SETTINGS_TARGET)).data?.effective.statistics_enabled !== false

  const storeStories = useInteractiveStore((s) => s.stories) ?? EMPTY_LIST
  const storeBranches = useInteractiveStore((s) => s.branches) ?? EMPTY_LIST
  const currentStoryId = useInteractiveStore((s) => s.currentStoryId) ?? ''
  const currentBranchId = useInteractiveStore((s) => s.currentBranchId) ?? 'main'
  const interactiveSubmode = useInteractiveStore((s) => s.submode) ?? 'story'
  const lazyStories = useQuery({ queryKey: ['command-palette-stories', projectId], queryFn: ({ signal }) => getMentionStories(projectId, signal), enabled: open && Boolean(projectId) && !storeStories.length, staleTime: 30_000, retry: false })
  const stories = storeStories.length ? storeStories : (lazyStories.data?.stories ?? [])
  const activeStoryId = currentStoryId || lazyStories.data?.current_story_id || ''

  const [inputValue, setInputValue] = useState('')
  const [selectedValue, setSelectedValue] = useState('')
  const [hiddenActivityIDs, setHiddenActivityIDs] = useState<string[]>([])
  const previousFocusRef = useRef<HTMLElement | null>(null), executedRef = useRef(false), isComposingRef = useRef(false)
  const { recentIds, recordRecent } = useRecentCommandIds(projectId)

  useEffect(() => {
    if (!open) return
    executedRef.current = false
    previousFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    setHiddenActivityIDs(readStoredHiddenActivityIDs()); setInputValue('')
  }, [open])

  const handleCloseAutoFocus = useCallback((event: Event) => {
    const restoreTarget = !executedRef.current ? previousFocusRef.current : null
    previousFocusRef.current = null
    event.preventDefault()
    if (restoreTarget?.isConnected) window.requestAnimationFrame(() => restoreTarget.focus({ preventScroll: true }))
  }, [])

  const isMac = isMacPlatform(), modKey = isMac ? '⌘' : 'Ctrl+'
  const hiddenSet = useMemo(() => new Set(hiddenActivityIDs), [hiddenActivityIDs])
  const categoryNameById = useMemo(() => new Map(loreCategories.map((c) => [c.id, c.name])), [loreCategories])
  const runWithFlush = useCallback(async (action: () => void | Promise<void>) => { if (!onBeforeNavigate || await onBeforeNavigate()) await action() }, [onBeforeNavigate])
  const openRoute = useCallback((nextMode: WorkspaceMode) => { if (settingsOpen) onCloseSettings(); onSetMode(nextMode) }, [onCloseSettings, onSetMode, settingsOpen])

  const entries = useMemo<CommandPaletteEntry[]>(() => {
    if (!open) return []
    const items: CommandPaletteEntry[] = []
    const inWriting = mode === 'ide' && !settingsOpen, inGame = mode === 'interactive' && !settingsOpen
    const addAction = (spec: Omit<CommandPaletteEntry, 'group' | 'scope'>) => items.push({ ...spec, group: 'actions', scope: 'commands' })
    const addDoc = (path: string, title: string, badge: string | undefined, keywords: string[], subtitle = path) => items.push({
      id: `chapter:${path}`, group: 'chapters', scope: 'content', title, subtitle, badge, keywords, icon: <FileText className="h-4 w-4" />, trackRecent: true,
      onSelect: () => { if (settingsOpen) onCloseSettings(); toolNavigation?.open({ kind: 'workspace_file', path }) },
    })

    if (inWriting) {
      addAction({ id: 'action:save-chapter', title: t('command.saveChapter'), shortcut: `${modKey}S`, keywords: ['save', '保存'], icon: <Save className="h-4 w-4" />, onSelect: onSave })
      addAction({ id: 'action:toggle-writing-agent', title: t('command.toggleWritingAgent'), shortcut: isMac ? '⌘⌥B' : 'Ctrl+Alt+B', keywords: ['agent', 'ai', 'chat', '助手', '右侧栏'], icon: <PanelRight className="h-4 w-4" />, onSelect: onToggleWritingAgent })
      addAction({ id: 'action:continue-writing', title: t('command.continueWriting'), shortcut: isMac ? '⌘↵' : 'Ctrl+Enter', disabled: isStreaming, keywords: ['continue', 'write', 'ai', '续写', '继续'], icon: <Sparkles className="h-4 w-4" />, onSelect: onContinueWriting })
      addAction({ id: 'action:global-search', title: t('command.openSearch'), shortcut: isMac ? '⌘⇧F' : 'Ctrl+Shift+F', keywords: ['search', 'find', 'replace', '搜索', '查找', '替换'], icon: <Search className="h-4 w-4" />, onSelect: () => onOpenGlobalSearch() })
      addAction({ id: 'action:toggle-lore-lens', title: t('command.toggleLoreLens'), keywords: ['lore', 'lens', 'entity', '透视', '资料'], icon: <Eye className="h-4 w-4" />, onSelect: () => { const next = !readLoreLensPreferences().loreLensEnabled; updateLoreLensPreferences({ loreLensEnabled: next }); toast.info(t(next ? 'command.loreLensEnabled' : 'command.loreLensDisabled')) } })
      addAction({ id: 'action:toggle-writing-sidebar', title: t('command.toggleWritingSidebar'), keywords: ['sidebar', 'outline', '目录', '左侧栏'], icon: <PanelLeft className="h-4 w-4" />, onSelect: onToggleWritingSidebar })
      if (onToggleReferencePane) addAction({ id: 'action:toggle-reference-pane', title: t('command.toggleReferencePane'), shortcut: `${modKey}\\`, keywords: ['split', 'reference', 'side', 'pane', '分屏', '对照', '参考'], icon: <Columns2 className="h-4 w-4" />, onSelect: onToggleReferencePane })
      if (referencePaneOpen && canSwapReferencePane && onSwapReferencePane) addAction({ id: 'action:swap-reference-pane', title: t('command.swapReferencePane'), keywords: ['swap', 'split', 'reference', 'edit', '互换', '交换', '分屏', '对照'], icon: <ArrowLeftRight className="h-4 w-4" />, onSelect: onSwapReferencePane })
      if (onOpenFileInReference && summary?.outline?.path) { const p = summary.outline.path; addAction({ id: 'action:reference-outline', title: t('command.openOutlineInReference'), keywords: ['split', 'reference', 'outline', '分屏', '对照', '大纲', '长期大纲'], icon: <Columns2 className="h-4 w-4" />, onSelect: () => onOpenFileInReference(p) }) }
      const latestPlan = summary?.chapter_plans?.at(-1)?.path
      if (onOpenFileInReference && latestPlan) addAction({ id: 'action:reference-latest-plan', title: t('command.openLatestPlanInReference'), keywords: ['split', 'reference', 'plan', '分屏', '对照', '细纲', '章纲'], icon: <Columns2 className="h-4 w-4" />, onSelect: () => onOpenFileInReference(latestPlan) })
      if (localAccess && projectId && openPluginLauncher) addAction({ id: 'action:plugin-writing', title: t('command.pluginActions'), keywords: ['plugin', 'extension', '插件'], icon: <Puzzle className="h-4 w-4" />, onSelect: () => openPluginLauncher({ projectId, context: 'writing' }) })
    }
    if (inGame) {
      addAction({ id: 'action:new-story', title: t('command.newStory'), keywords: ['new', 'story', 'game', '新建', '故事', '开局'], icon: <Plus className="h-4 w-4" />, onSelect: () => onNavigateInteractive({ createNew: true, submode: 'story' }) })
      addAction({ id: 'action:toggle-branch-timeline', title: t(interactiveSubmode === 'timeline' ? 'command.backToStory' : 'command.openBranchTimeline'), keywords: ['branch', 'timeline', 'graph', '分支', '图谱', '故事线'], icon: <GitBranch className="h-4 w-4" />, onSelect: () => onNavigateInteractive({ submode: interactiveSubmode === 'timeline' ? 'story' : 'timeline' }) })
      addAction({ id: 'action:toggle-director-panel', title: t('command.toggleDirectorPanel'), shortcut: isMac ? '⌘⌥B' : 'Ctrl+Alt+B', keywords: ['director', 'console', 'panel', '导演', '控制台', '右侧栏'], icon: <PanelRight className="h-4 w-4" />, onSelect: onToggleInteractiveRightPanel })
      if (localAccess && projectId && openPluginLauncher) addAction({ id: 'action:plugin-game', title: t('command.pluginActions'), keywords: ['plugin', 'extension', '插件'], icon: <Puzzle className="h-4 w-4" />, onSelect: () => openPluginLauncher({ projectId, context: 'game' }) })
    }
    if (projectId) {
      addAction({
        id: 'action:create-snapshot', title: t('command.createSnapshot'), keywords: ['snapshot', 'version', 'backup', '快照', '版本', '备份'], icon: <Camera className="h-4 w-4" />,
        onSelect: () => runWithFlush(async () => { await createVersion(projectId); toast.success(t('command.snapshotCreated')); onSnapshotCreated?.() }).catch((e) => { console.error('[command-palette] failed to create snapshot', { projectId, e }); toast.error(t('command.snapshotFailed')) }),
      })
    }
    const patchUser = async (patch: Record<string, string>) => { try { await patchSettings('user', patch) } catch (e) { console.error('[command-palette] failed to update user setting', { patch, e }); toast.error(t('command.settingsFailed')) } }
    const nextTheme = resolvedTheme === 'dark' ? 'light' : 'dark'
    addAction({ id: 'action:toggle-theme', title: t(nextTheme === 'dark' ? 'command.switchThemeDark' : 'command.switchThemeLight'), keywords: ['theme', 'dark', 'light', '主题', '暗色', '深色', '浅色'], icon: nextTheme === 'dark' ? <Moon className="h-4 w-4" /> : <Sun className="h-4 w-4" />, onSelect: () => patchUser({ theme: nextTheme }) })
    const nextLang = i18n.language.startsWith('zh') ? 'en-US' : 'zh-CN'
    addAction({ id: 'action:toggle-language', title: t(nextLang === 'en-US' ? 'command.switchLanguageEn' : 'command.switchLanguageZh'), keywords: ['language', 'locale', 'english', 'chinese', '语言', '中文', '英文'], icon: <Languages className="h-4 w-4" />, onSelect: () => patchUser({ language: nextLang }) })
    addAction({ id: 'action:open-settings', title: t('command.openSettings'), keywords: ['settings', 'preferences', '设置', '偏好'], icon: <Settings className="h-4 w-4" />, onSelect: onToggleSettings })

    if (summary?.ideas) addDoc(summary.ideas.path, summary.ideas.title || t('command.doc.ideas'), t('command.doc.ideas'), ['ideas', '灵感', summary.ideas.path])
    if (summary?.outline) addDoc(summary.outline.path, summary.outline.title || t('command.doc.outline'), t('command.doc.outline'), ['outline', '大纲', '长期大纲', summary.outline.path])
    for (const plan of summary?.chapter_plans ?? []) addDoc(plan.path, plan.title || plan.path, t('command.doc.chapterPlan'), ['plan', '细纲', '章节细纲', plan.path])
    for (const ch of summary?.chapters ?? []) {
      const words = t('common.words', { count: ch.words })
      addDoc(ch.path, ch.display_title || ch.file_name, selectedFile === ch.path && inWriting ? t('common.current') : undefined, [ch.path, ch.file_name, ch.volume, ch.index > 0 ? String(ch.index) : ''].filter(Boolean), ch.volume ? `${ch.volume} · ${words}` : words)
    }
    for (const lore of loreItems) {
      const cat = categoryNameById.get(lore.type) || loreTypeLabel(lore.type, t)
      items.push({ id: `lore:${lore.id}`, group: 'lore', scope: 'lore', title: lore.name, subtitle: lore.brief_description || undefined, badge: cat, keywords: [...(lore.keywords ?? []), ...(lore.tags ?? []), cat, lore.id], icon: <BookMarked className="h-4 w-4" />, trackRecent: true, onSelect: () => void runWithFlush(() => { if (settingsOpen) onCloseSettings(); toolNavigation?.open({ kind: 'lore_item', id: lore.id, name: lore.name }) }) })
    }
    for (const story of stories) {
      items.push({ id: `story:${story.id}`, group: 'stories', scope: 'content', title: story.title, subtitle: t('command.storyTurnCount', { count: story.turn_count }), badge: story.id === activeStoryId ? t('common.current') : undefined, keywords: [story.id, 'story', 'game', '故事', '游戏'], icon: <Gamepad2 className="h-4 w-4" />, trackRecent: true, onSelect: () => void runWithFlush(() => { if (settingsOpen) onCloseSettings(); onNavigateInteractive({ storyId: story.id, submode: 'story' }) }) })
    }
    if (storeStories.length > 0 && currentStoryId && storeBranches.length > 1) {
      const storyTitle = storeStories.find((s) => s.id === currentStoryId)?.title || ''
      for (const b of storeBranches) {
        items.push({ id: `branch:${currentStoryId}:${b.id}`, group: 'stories', scope: 'content', title: b.title || b.id, subtitle: storyTitle || undefined, badge: b.id === currentBranchId ? t('common.current') : t('command.branchPrefix'), keywords: [b.id, 'branch', '分支', storyTitle].filter(Boolean), icon: <GitBranch className="h-4 w-4" />, trackRecent: true, onSelect: () => void runWithFlush(() => { if (settingsOpen) onCloseSettings(); onNavigateInteractive({ storyId: currentStoryId, branchId: b.id, submode: 'story' }) }) })
      }
    }

    const routes: Array<[WorkspaceMode, string, string, CommandPaletteEntry['icon'], string[]]> = [
      ['ide', 'writing', 'workbench.activity.writing', <PenLine className="h-4 w-4" />, ['writing', 'ide', 'editor', '写作', '正文']],
      ['interactive', 'story', 'workbench.activity.game', <Gamepad2 className="h-4 w-4" />, ['game', 'interactive', 'story', '游戏', '互动']],
      ['lore', 'lore', 'workbench.activity.lore', <Database className="h-4 w-4" />, ['lore', 'codex', 'wiki', '资料库', '设定']],
      ['presets', 'teller', 'workbench.activity.teller', <SlidersHorizontal className="h-4 w-4" />, ['presets', 'teller', 'style', '创作方案', '风格']],
      ['versions', 'versions', 'workbench.activity.versions', <History className="h-4 w-4" />, ['versions', 'git', 'history', 'diff', '版本', '快照']],
      ['books', 'books', 'workbench.activity.books', <BookOpen className="h-4 w-4" />, ['books', 'projects', '作品', '书架', '项目']],
      ['agentchat', 'agentchat', 'workbench.activity.agentchat', <Terminal className="h-4 w-4" />, ['agentchat', 'terminal', 'chat', '工作台', '终端']],
      ['skills', 'skills', 'workbench.activity.skills', <Sparkles className="h-4 w-4" />, ['skills', '技能']],
      ['agents', 'agents', 'workbench.activity.agents', <Bot className="h-4 w-4" />, ['agents', 'profiles', '智能体']],
      ['automations', 'automations', 'workbench.activity.automations', <Clock3 className="h-4 w-4" />, ['automations', 'schedule', '自动化', '定时']],
      ['market', 'market', 'workbench.activity.market', <Package className="h-4 w-4" />, ['market', 'extensions', 'plugins', '资源中心', '扩展']],
      ...(statisticsEnabled ? [['statistics', 'statistics', 'workbench.activity.statistics', <BarChart3 className="h-4 w-4" />, ['statistics', 'stats', 'analytics', '统计']] as [WorkspaceMode, string, string, CommandPaletteEntry['icon'], string[]]] : []),
      ...(developerMode ? [['trajectory', 'trajectory', 'workbench.activity.trajectory', <Route className="h-4 w-4" />, ['trajectory', 'trace', 'debug', '轨迹']] as [WorkspaceMode, string, string, CommandPaletteEntry['icon'], string[]]] : []),
    ]
    for (const [id, actId, labelKey, icon, keywords] of routes) {
      items.push({ id: `route:${id}`, group: 'routes', scope: 'navigate', title: t(labelKey), badge: mode === id && !settingsOpen ? t('common.current') : hiddenSet.has(actId) ? t('command.hiddenBadge') : undefined, keywords, icon, trackRecent: true, onSelect: () => void runWithFlush(() => (id === 'interactive' ? onNavigateInteractive({ submode: 'story' }) : openRoute(id))) })
    }
    for (const page of pluginPages) {
      const routeId = `plugin:${page.pluginId}/${page.id}` as const
      items.push({ id: `route:${routeId}`, group: 'routes', scope: 'navigate', title: localized(page.title, i18n.language), badge: mode === routeId && !settingsOpen ? t('common.current') : hiddenSet.has(routeId) ? t('command.hiddenBadge') : undefined, keywords: [page.pluginId, page.id, 'plugin', '插件'], icon: <Puzzle className="h-4 w-4" />, trackRecent: true, onSelect: () => void runWithFlush(() => openRoute(routeId)) })
    }
    for (const book of books) {
      if (book.path !== workspace) items.push({ id: `book:${book.project_id || book.path}`, group: 'books', scope: 'navigate', title: book.name, subtitle: book.author || undefined, keywords: [book.name, book.author, 'book', 'project', '切换', '作品'].filter(Boolean), icon: <BookOpen className="h-4 w-4" />, onSelect: async () => { if (await onQuickSwitchBook(book.path) && settingsOpen) onCloseSettings() } })
    }
    for (const sec of SETTINGS_SECTIONS) {
      const Icon = sec.icon
      items.push({ id: `setting:${sec.id}`, group: 'settings', scope: 'navigate', title: t(sec.titleKey), subtitle: t('workbench.activity.settings'), keywords: [sec.id, 'settings', '设置', ...sec.fieldKeys.map((k) => t(k))], icon: <Icon className="h-4 w-4" />, onSelect: () => requestSettingsSection(sec.id) })
    }
    return items
  }, [
    activeStoryId, books, canSwapReferencePane, categoryNameById, currentBranchId, currentStoryId, developerMode, hiddenSet, i18n.language,
    interactiveSubmode, isMac, isStreaming, localAccess, loreItems, mode, modKey, onCloseSettings, onContinueWriting, onNavigateInteractive,
    onOpenFileInReference, onOpenGlobalSearch, onQuickSwitchBook, onSave, onSnapshotCreated, onSwapReferencePane, onToggleInteractiveRightPanel,
    onToggleReferencePane, onToggleSettings, onToggleWritingAgent, onToggleWritingSidebar, open, openPluginLauncher, openRoute, pluginPages,
    projectId, referencePaneOpen, resolvedTheme, runWithFlush, selectedFile, settingsOpen, statisticsEnabled, storeBranches, storeStories, stories, summary, t, toolNavigation, workspace,
  ])

  const preparedEntries = useMemo(() => prepareCommandEntries(entries), [entries])
  const currentTarget = currentCommandTargetId({ mode, settingsOpen, selectedFile, currentStoryId: activeStoryId, activeLoreId })
  const { scope, query, sections } = useMemo(() => buildCommandPaletteSections(preparedEntries, inputValue, recentIds, currentTarget), [currentTarget, inputValue, preparedEntries, recentIds])
  const showFallbackSearch = Boolean(projectId && query.trim() && (scope === 'all' || scope === 'content'))
  const firstItemValue = sections[0]?.entries[0]?.id ?? (showFallbackSearch ? FALLBACK_SEARCH_VALUE : '')
  useEffect(() => { setSelectedValue(firstItemValue) }, [firstItemValue, inputValue, open])

  const executeEntry = useCallback((entry: CommandPaletteEntry) => {
    if (entry.disabled || isComposingRef.current) return
    executedRef.current = true
    if (entry.trackRecent) recordRecent(entry.id)
    onOpenChange(false)
    void Promise.resolve(entry.onSelect()).catch((error) => console.error('[command-palette] command execution failed', { id: entry.id, error }))
  }, [onOpenChange, recordRecent])

  const executeFallbackSearch = useCallback(() => {
    if (!query.trim() || isComposingRef.current) return
    executedRef.current = true; onOpenChange(false); onOpenGlobalSearch(query.trim())
  }, [onOpenChange, onOpenGlobalSearch, query])

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title={t('command.title')} description={t('command.description')} shouldFilter={false} onCloseAutoFocus={handleCloseAutoFocus}
      className="top-[12vh] w-[calc(100vw-1.5rem)] max-w-xl max-md:top-[calc(var(--nova-mobile-top,0px)+0.75rem)]! max-md:translate-y-0! border-[var(--nova-border)] bg-[var(--nova-menu-bg)] text-[var(--nova-text)] shadow-[var(--nova-shadow)]"
      commandProps={{ loop: true, value: selectedValue, onValueChange: setSelectedValue, onKeyDown: (e) => { if (isComposingKeyboardEvent(e) && e.key === 'Enter') e.stopPropagation() } }}>
      <CommandInput value={inputValue} onValueChange={setInputValue} placeholder={t('command.placeholder')} onCompositionStart={() => { isComposingRef.current = true }} onCompositionEnd={() => { isComposingRef.current = false }} className="text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)]" />
      <CommandList className="max-h-[min(420px,54dvh)]" data-testid="command-palette-list">
        {!sections.length && !showFallbackSearch && <CommandEmpty>{t('command.empty')}</CommandEmpty>}
        {sections.map((sec, idx) => (
          <div key={sec.id}>
            {idx > 0 && <CommandSeparator />}
            <CommandGroup heading={t(GROUP_LABEL_KEYS[sec.id])} data-command-group={sec.id}>
              {sec.entries.map((entry) => (
                <CommandItem key={entry.id} value={entry.id} disabled={entry.disabled} onSelect={() => executeEntry(entry)} className="cursor-pointer gap-2.5 py-2 text-[var(--nova-text)] data-[selected=true]:bg-[var(--nova-menu-item-hover-bg)]">
                  <span className="flex size-4 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">{entry.icon}</span>
                  <span className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate text-sm leading-tight">{entry.title}</span>
                    {entry.subtitle && <span className="truncate text-[11px] leading-tight text-[var(--nova-text-faint)]">{entry.subtitle}</span>}
                  </span>
                  {entry.badge && <span data-slot={entry.shortcut ? undefined : 'command-shortcut'} className="ml-auto shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]">{entry.badge}</span>}
                  {entry.shortcut && <CommandShortcut className={entry.badge ? 'ml-1.5' : undefined}>{entry.shortcut}</CommandShortcut>}
                </CommandItem>
              ))}
            </CommandGroup>
          </div>
        ))}
        {showFallbackSearch && (
          <>
            {sections.length > 0 && <CommandSeparator />}
            <CommandGroup>
              <CommandItem value={FALLBACK_SEARCH_VALUE} onSelect={executeFallbackSearch} className="cursor-pointer gap-2.5 py-2 text-[var(--nova-text)] data-[selected=true]:bg-[var(--nova-menu-item-hover-bg)]">
                <Search className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                <span className="min-w-0 flex-1 truncate text-sm">{t('command.searchInFiles', { query: query.trim() })}</span>
                <CommandShortcut>{isMac ? '⌘⇧F' : 'Ctrl+Shift+F'}</CommandShortcut>
              </CommandItem>
            </CommandGroup>
          </>
        )}
      </CommandList>
      <div className="-mx-1 -mb-1 flex flex-wrap items-center gap-1.5 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[11px] text-[var(--nova-text-faint)]">
        {SCOPE_CHIPS.map((chip) => (
          <button key={chip.scope} type="button" aria-pressed={scope === chip.scope} onClick={() => setInputValue(scope === chip.scope ? query : `${chip.prefix}${query}`)}
            className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 transition-colors ${scope === chip.scope ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
            <kbd className="font-mono text-[10px] opacity-80">{chip.prefix}</kbd><span>{t(chip.labelKey)}</span>
          </button>
        ))}
      </div>
    </CommandDialog>
  )
}

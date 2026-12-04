import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import {
  ArrowLeftRight,
  BarChart3,
  BookMarked,
  BookOpen,
  Bot,
  Camera,
  Clock3,
  Columns2,
  Database,
  Eye,
  FileText,
  Gamepad2,
  GitBranch,
  History,
  Languages,
  Moon,
  Package,
  PanelLeft,
  PanelRight,
  PenLine,
  Plus,
  Puzzle,
  Route,
  Save,
  Search,
  Settings,
  SlidersHorizontal,
  Sparkles,
  Sun,
  Terminal,
} from 'lucide-react'
import { toast } from '@/lib/toast'
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
  CommandShortcut,
} from '@/components/ui/command'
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
import type {
  CommandPaletteEntry,
  CommandPaletteGroupId,
  CommandPaletteScope,
  InteractiveNavigationIntent,
} from './types'

const FALLBACK_SEARCH_VALUE = '__command_palette_fallback_search__'
const EMPTY_STORIES: readonly never[] = []
const EMPTY_BRANCHES: readonly never[] = []

const SCOPE_CHIPS: readonly { scope: Exclude<CommandPaletteScope, 'all'>; prefix: string; labelKey: string }[] = [
  { scope: 'commands', prefix: '>', labelKey: 'command.scope.commands' },
  { scope: 'lore', prefix: '@', labelKey: 'command.scope.lore' },
  { scope: 'content', prefix: '#', labelKey: 'command.scope.content' },
  { scope: 'navigate', prefix: '/', labelKey: 'command.scope.navigate' },
]

const GROUP_LABEL_KEYS: Record<CommandPaletteGroupId, string> = {
  recent: 'command.group.recent',
  actions: 'command.group.actions',
  chapters: 'command.group.chapters',
  lore: 'command.group.lore',
  stories: 'command.group.stories',
  routes: 'command.group.routes',
  books: 'command.group.books',
  settings: 'command.group.settings',
}

export function isMacPlatform(): boolean {
  if (typeof navigator === 'undefined') return false
  return /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgent)
}

export function commandPaletteShortcutLabel(): string {
  return isMacPlatform() ? '⌘K' : 'Ctrl+K'
}

export function currentCommandTargetId(params: {
  mode: WorkspaceMode
  settingsOpen: boolean
  selectedFile: string | null
  currentStoryId: string
  activeLoreId?: string | null
}): string | null {
  if (params.settingsOpen) return null
  if (params.mode === 'ide' && params.selectedFile) return `chapter:${params.selectedFile}`
  if (params.mode === 'interactive' && params.currentStoryId) return `story:${params.currentStoryId}`
  if (params.mode === 'lore' && params.activeLoreId) return `lore:${params.activeLoreId}`
  return `route:${params.mode}`
}

export interface WorkbenchCommandPaletteProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  mode: WorkspaceMode
  settingsOpen: boolean
  developerMode: boolean
  projectId: string
  workspace: string
  books: BookRecord[]
  summary: WorkspaceSummary | null
  selectedFile: string | null
  activeLoreId?: string | null
  loreItems: LoreItem[]
  loreCategories: LoreCategory[]
  isStreaming: boolean
  onSetMode: (mode: WorkspaceMode) => void
  onToggleSettings: () => void
  onCloseSettings: () => void
  onQuickSwitchBook: (path: string) => Promise<boolean>
  onSave: () => void
  onContinueWriting: () => void
  onOpenGlobalSearch: (initialQuery?: string) => void
  onToggleWritingSidebar: () => void
  onToggleWritingAgent: () => void
  referencePaneOpen?: boolean
  canSwapReferencePane?: boolean
  onToggleReferencePane?: () => void
  onSwapReferencePane?: () => void
  onOpenFileInReference?: (path: string) => void
  onToggleInteractiveRightPanel: () => void
  onNavigateInteractive: (intent: Omit<InteractiveNavigationIntent, 'nonce'>) => void
  onBeforeNavigate?: () => Promise<boolean>
  onSnapshotCreated?: () => void
}

/** Unified workbench command palette and cross-surface quick switcher across Writing, Game, and Lore. */
export function WorkbenchCommandPalette({
  open,
  onOpenChange,
  mode,
  settingsOpen,
  developerMode,
  projectId,
  workspace,
  books,
  summary,
  selectedFile,
  activeLoreId,
  loreItems,
  loreCategories,
  isStreaming,
  onSetMode,
  onToggleSettings,
  onCloseSettings,
  onQuickSwitchBook,
  onSave,
  onContinueWriting,
  onOpenGlobalSearch,
  onToggleWritingSidebar,
  onToggleWritingAgent,
  referencePaneOpen = false,
  canSwapReferencePane = false,
  onToggleReferencePane,
  onSwapReferencePane,
  onOpenFileInReference,
  onToggleInteractiveRightPanel,
  onNavigateInteractive,
  onBeforeNavigate,
  onSnapshotCreated,
}: WorkbenchCommandPaletteProps) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const toolNavigation = useToolNavigation()
  const openPluginLauncher = usePluginLauncher()
  const localAccess = useLocalAccess()
  const pluginPages = usePluginPages().data ?? []
  const settingsQuery = useQuery(settingsQueryOptions(GLOBAL_SETTINGS_TARGET))
  const statisticsEnabled = settingsQuery.data?.effective.statistics_enabled !== false

  const storeStories = useInteractiveStore((state) => state.stories) ?? EMPTY_STORIES
  const storeBranches = useInteractiveStore((state) => state.branches) ?? EMPTY_BRANCHES
  const currentStoryId = useInteractiveStore((state) => state.currentStoryId) ?? ''
  const currentBranchId = useInteractiveStore((state) => state.currentBranchId) ?? 'main'
  const interactiveSubmode = useInteractiveStore((state) => state.submode) ?? 'story'

  const lazyStoriesQuery = useQuery({
    queryKey: ['command-palette-stories', projectId],
    queryFn: ({ signal }) => getMentionStories(projectId, signal),
    enabled: open && Boolean(projectId) && storeStories.length === 0,
    staleTime: 30_000,
    retry: false,
  })
  const stories = storeStories.length > 0 ? storeStories : (lazyStoriesQuery.data?.stories ?? [])
  const activeStoryId = currentStoryId || lazyStoriesQuery.data?.current_story_id || ''

  const [inputValue, setInputValue] = useState('')
  const [selectedValue, setSelectedValue] = useState('')
  const [hiddenActivityIDs, setHiddenActivityIDs] = useState<string[]>([])
  const previousFocusRef = useRef<HTMLElement | null>(null)
  const executedRef = useRef(false)
  const isComposingRef = useRef(false)

  const { recentIds, recordRecent } = useRecentCommandIds(projectId)

  useEffect(() => {
    if (!open) return
    executedRef.current = false
    previousFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    setHiddenActivityIDs(readStoredHiddenActivityIDs())
    setInputValue('')
  }, [open])

  const handleCloseAutoFocus = useCallback((event: Event) => {
    const restoreTarget = !executedRef.current ? previousFocusRef.current : null
    previousFocusRef.current = null
    // Always suppress Radix's default focus bounce: executed actions focus their destination,
    // while Esc/backdrop dismiss explicitly returns focus to the pre-open editor/input.
    event.preventDefault()
    if (restoreTarget && restoreTarget.isConnected) {
      window.requestAnimationFrame(() => {
        restoreTarget.focus({ preventScroll: true })
      })
    }
  }, [])

  const modKey = isMacPlatform() ? '⌘' : 'Ctrl+'
  const hiddenSet = useMemo(() => new Set(hiddenActivityIDs), [hiddenActivityIDs])
  const categoryNameById = useMemo(
    () => new Map(loreCategories.map((category) => [category.id, category.name])),
    [loreCategories],
  )

  const runWithFlush = useCallback(async (action: () => void | Promise<void>) => {
    if (onBeforeNavigate && !(await onBeforeNavigate())) return
    await action()
  }, [onBeforeNavigate])

  const openRoute = useCallback((nextMode: WorkspaceMode) => {
    if (settingsOpen) onCloseSettings()
    onSetMode(nextMode)
  }, [onCloseSettings, onSetMode, settingsOpen])

  const entries = useMemo<CommandPaletteEntry[]>(() => {
    if (!open) return []
    const items: CommandPaletteEntry[] = []
    const inWriting = mode === 'ide' && !settingsOpen
    const inGame = mode === 'interactive' && !settingsOpen

    // 1. Mode-aware context actions first so only relevant commands surface for the active workspace.
    if (inWriting) {
      items.push(
        {
          id: 'action:save-chapter',
          group: 'actions',
          scope: 'commands',
          title: t('command.saveChapter'),
          shortcut: `${modKey}S`,
          keywords: ['save', '保存'],
          icon: <Save className="h-4 w-4" />,
          onSelect: onSave,
        },
        {
          id: 'action:toggle-writing-agent',
          group: 'actions',
          scope: 'commands',
          title: t('command.toggleWritingAgent'),
          shortcut: isMacPlatform() ? '⌘⌥B' : 'Ctrl+Alt+B',
          keywords: ['agent', 'ai', 'chat', '助手', '右侧栏'],
          icon: <PanelRight className="h-4 w-4" />,
          onSelect: onToggleWritingAgent,
        },
        {
          id: 'action:continue-writing',
          group: 'actions',
          scope: 'commands',
          title: t('command.continueWriting'),
          shortcut: isMacPlatform() ? '⌘↵' : 'Ctrl+Enter',
          disabled: isStreaming,
          keywords: ['continue', 'write', 'ai', '续写', '继续'],
          icon: <Sparkles className="h-4 w-4" />,
          onSelect: onContinueWriting,
        },
        {
          id: 'action:global-search',
          group: 'actions',
          scope: 'commands',
          title: t('command.openSearch'),
          shortcut: isMacPlatform() ? '⌘⇧F' : 'Ctrl+Shift+F',
          keywords: ['search', 'find', 'replace', '搜索', '查找', '替换'],
          icon: <Search className="h-4 w-4" />,
          onSelect: () => onOpenGlobalSearch(),
        },
        {
          id: 'action:toggle-lore-lens',
          group: 'actions',
          scope: 'commands',
          title: t('command.toggleLoreLens'),
          keywords: ['lore', 'lens', 'entity', '透视', '资料'],
          icon: <Eye className="h-4 w-4" />,
          onSelect: () => {
            const next = !readLoreLensPreferences().loreLensEnabled
            updateLoreLensPreferences({ loreLensEnabled: next })
            toast.info(t(next ? 'command.loreLensEnabled' : 'command.loreLensDisabled'))
          },
        },
        {
          id: 'action:toggle-writing-sidebar',
          group: 'actions',
          scope: 'commands',
          title: t('command.toggleWritingSidebar'),
          keywords: ['sidebar', 'outline', '目录', '左侧栏'],
          icon: <PanelLeft className="h-4 w-4" />,
          onSelect: onToggleWritingSidebar,
        },
      )
      if (onToggleReferencePane) {
        items.push({
          id: 'action:toggle-reference-pane',
          group: 'actions',
          scope: 'commands',
          title: t('command.toggleReferencePane'),
          shortcut: `${modKey}\\`,
          keywords: ['split', 'reference', 'side', 'pane', '分屏', '对照', '参考'],
          icon: <Columns2 className="h-4 w-4" />,
          onSelect: onToggleReferencePane,
        })
      }
      if (referencePaneOpen && canSwapReferencePane && onSwapReferencePane) {
        items.push({
          id: 'action:swap-reference-pane',
          group: 'actions',
          scope: 'commands',
          title: t('command.swapReferencePane'),
          keywords: ['swap', 'split', 'reference', 'edit', '互换', '交换', '分屏', '对照'],
          icon: <ArrowLeftRight className="h-4 w-4" />,
          onSelect: onSwapReferencePane,
        })
      }
      if (onOpenFileInReference && summary?.outline?.path) {
        const outlinePath = summary.outline.path
        items.push({
          id: 'action:reference-outline',
          group: 'actions',
          scope: 'commands',
          title: t('command.openOutlineInReference'),
          keywords: ['split', 'reference', 'outline', '分屏', '对照', '大纲', '长期大纲'],
          icon: <Columns2 className="h-4 w-4" />,
          onSelect: () => onOpenFileInReference(outlinePath),
        })
      }
      const latestPlanPath = summary?.chapter_plans?.[summary.chapter_plans.length - 1]?.path
      if (onOpenFileInReference && latestPlanPath) {
        items.push({
          id: 'action:reference-latest-plan',
          group: 'actions',
          scope: 'commands',
          title: t('command.openLatestPlanInReference'),
          keywords: ['split', 'reference', 'plan', '分屏', '对照', '细纲', '章纲'],
          icon: <Columns2 className="h-4 w-4" />,
          onSelect: () => onOpenFileInReference(latestPlanPath),
        })
      }
      if (localAccess && projectId && openPluginLauncher) {
        items.push({
          id: 'action:plugin-writing',
          group: 'actions',
          scope: 'commands',
          title: t('command.pluginActions'),
          keywords: ['plugin', 'extension', '插件'],
          icon: <Puzzle className="h-4 w-4" />,
          onSelect: () => openPluginLauncher({ projectId, context: 'writing' }),
        })
      }
    }

    if (inGame) {
      items.push(
        {
          id: 'action:new-story',
          group: 'actions',
          scope: 'commands',
          title: t('command.newStory'),
          keywords: ['new', 'story', 'game', '新建', '故事', '开局'],
          icon: <Plus className="h-4 w-4" />,
          onSelect: () => onNavigateInteractive({ createNew: true, submode: 'story' }),
        },
        {
          id: 'action:toggle-branch-timeline',
          group: 'actions',
          scope: 'commands',
          title: t(interactiveSubmode === 'timeline' ? 'command.backToStory' : 'command.openBranchTimeline'),
          keywords: ['branch', 'timeline', 'graph', '分支', '图谱', '故事线'],
          icon: <GitBranch className="h-4 w-4" />,
          onSelect: () => onNavigateInteractive({ submode: interactiveSubmode === 'timeline' ? 'story' : 'timeline' }),
        },
        {
          id: 'action:toggle-director-panel',
          group: 'actions',
          scope: 'commands',
          title: t('command.toggleDirectorPanel'),
          shortcut: isMacPlatform() ? '⌘⌥B' : 'Ctrl+Alt+B',
          keywords: ['director', 'console', 'panel', '导演', '控制台', '右侧栏'],
          icon: <PanelRight className="h-4 w-4" />,
          onSelect: onToggleInteractiveRightPanel,
        },
      )
      if (localAccess && projectId && openPluginLauncher) {
        items.push({
          id: 'action:plugin-game',
          group: 'actions',
          scope: 'commands',
          title: t('command.pluginActions'),
          keywords: ['plugin', 'extension', '插件'],
          icon: <Puzzle className="h-4 w-4" />,
          onSelect: () => openPluginLauncher({ projectId, context: 'game' }),
        })
      }
    }

    // Global commands available from every workbench view.
    if (projectId) {
      items.push({
        id: 'action:create-snapshot',
        group: 'actions',
        scope: 'commands',
        title: t('command.createSnapshot'),
        keywords: ['snapshot', 'version', 'backup', '快照', '版本', '备份'],
        icon: <Camera className="h-4 w-4" />,
        onSelect: async () => {
          try {
            await runWithFlush(async () => {
              await createVersion(projectId)
              toast.success(t('command.snapshotCreated'))
              onSnapshotCreated?.()
            })
          } catch (error) {
            console.error('[command-palette] failed to create version snapshot', { projectId, error })
            toast.error(t('command.snapshotFailed'))
          }
        },
      })
    }

    const nextTheme = resolvedTheme === 'dark' ? 'light' : 'dark'
    items.push({
      id: 'action:toggle-theme',
      group: 'actions',
      scope: 'commands',
      title: t(nextTheme === 'dark' ? 'command.switchThemeDark' : 'command.switchThemeLight'),
      keywords: ['theme', 'dark', 'light', '主题', '暗色', '深色', '浅色'],
      icon: nextTheme === 'dark' ? <Moon className="h-4 w-4" /> : <Sun className="h-4 w-4" />,
      onSelect: async () => {
        try {
          await patchSettings('user', { theme: nextTheme })
        } catch (error) {
          console.error('[command-palette] failed to switch theme', { nextTheme, error })
          toast.error(t('command.settingsFailed'))
        }
      },
    })

    const nextLanguage = i18n.language.startsWith('zh') ? 'en-US' : 'zh-CN'
    items.push({
      id: 'action:toggle-language',
      group: 'actions',
      scope: 'commands',
      title: t(nextLanguage === 'en-US' ? 'command.switchLanguageEn' : 'command.switchLanguageZh'),
      keywords: ['language', 'locale', 'english', 'chinese', '语言', '中文', '英文'],
      icon: <Languages className="h-4 w-4" />,
      onSelect: async () => {
        try {
          await patchSettings('user', { language: nextLanguage })
        } catch (error) {
          console.error('[command-palette] failed to switch language', { nextLanguage, error })
          toast.error(t('command.settingsFailed'))
        }
      },
    })

    items.push({
      id: 'action:open-settings',
      group: 'actions',
      scope: 'commands',
      title: t('command.openSettings'),
      keywords: ['settings', 'preferences', '设置', '偏好'],
      icon: <Settings className="h-4 w-4" />,
      onSelect: onToggleSettings,
    })

    // 2. Writing planning docs & chapters.
    if (summary?.ideas) {
      const ideasPath = summary.ideas.path
      items.push({
        id: `chapter:${ideasPath}`,
        group: 'chapters',
        scope: 'content',
        title: summary.ideas.title || t('command.doc.ideas'),
        subtitle: ideasPath,
        badge: t('command.doc.ideas'),
        keywords: ['ideas', '灵感', ideasPath],
        icon: <FileText className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          if (settingsOpen) onCloseSettings()
          toolNavigation?.open({ kind: 'workspace_file', path: ideasPath })
        },
      })
    }
    if (summary?.outline) {
      const outlinePath = summary.outline.path
      items.push({
        id: `chapter:${outlinePath}`,
        group: 'chapters',
        scope: 'content',
        title: summary.outline.title || t('command.doc.outline'),
        subtitle: outlinePath,
        badge: t('command.doc.outline'),
        keywords: ['outline', '大纲', '长期大纲', outlinePath],
        icon: <FileText className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          if (settingsOpen) onCloseSettings()
          toolNavigation?.open({ kind: 'workspace_file', path: outlinePath })
        },
      })
    }
    for (const plan of summary?.chapter_plans ?? []) {
      items.push({
        id: `chapter:${plan.path}`,
        group: 'chapters',
        scope: 'content',
        title: plan.title || plan.path,
        subtitle: plan.path,
        badge: t('command.doc.chapterPlan'),
        keywords: ['plan', '细纲', '章节细纲', plan.path],
        icon: <FileText className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          if (settingsOpen) onCloseSettings()
          toolNavigation?.open({ kind: 'workspace_file', path: plan.path })
        },
      })
    }
    for (const chapter of summary?.chapters ?? []) {
      items.push({
        id: `chapter:${chapter.path}`,
        group: 'chapters',
        scope: 'content',
        title: chapter.display_title || chapter.file_name,
        subtitle: chapter.volume ? `${chapter.volume} · ${t('command.wordCount', { count: chapter.words })}` : t('command.wordCount', { count: chapter.words }),
        badge: selectedFile === chapter.path && inWriting ? t('command.currentBadge') : undefined,
        keywords: [
          chapter.path,
          chapter.file_name,
          chapter.volume,
          chapter.index > 0 ? String(chapter.index) : '',
        ].filter(Boolean),
        icon: <FileText className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          if (settingsOpen) onCloseSettings()
          toolNavigation?.open({ kind: 'workspace_file', path: chapter.path })
        },
      })
    }

    // 3. Lore entries (searchable by name, keywords/aliases, tags, category, and brief description).
    for (const lore of loreItems) {
      const categoryLabel = categoryNameById.get(lore.type) || loreTypeLabel(lore.type, t)
      items.push({
        id: `lore:${lore.id}`,
        group: 'lore',
        scope: 'lore',
        title: lore.name,
        subtitle: lore.brief_description || undefined,
        badge: categoryLabel,
        keywords: [
          ...(lore.keywords ?? []),
          ...(lore.tags ?? []),
          categoryLabel,
          lore.id,
        ],
        icon: <BookMarked className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          void runWithFlush(() => {
            if (settingsOpen) onCloseSettings()
            toolNavigation?.open({ kind: 'lore_item', id: lore.id, name: lore.name })
          })
        },
      })
    }

    // 4. Game stories & branches.
    for (const story of stories) {
      const isCurrentStory = story.id === activeStoryId
      items.push({
        id: `story:${story.id}`,
        group: 'stories',
        scope: 'content',
        title: story.title,
        subtitle: t('command.storyTurnCount', { count: story.turn_count }),
        badge: isCurrentStory ? t('command.currentBadge') : undefined,
        keywords: [story.id, 'story', 'game', '故事', '游戏'],
        icon: <Gamepad2 className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          void runWithFlush(() => {
            if (settingsOpen) onCloseSettings()
            onNavigateInteractive({ storyId: story.id, submode: 'story' })
          })
        },
      })
    }
    if (storeStories.length > 0 && currentStoryId && storeBranches.length > 1) {
      const currentStoryTitle = storeStories.find((story) => story.id === currentStoryId)?.title || ''
      for (const branch of storeBranches) {
        items.push({
          id: `branch:${currentStoryId}:${branch.id}`,
          group: 'stories',
          scope: 'content',
          title: branch.title || branch.id,
          subtitle: currentStoryTitle || undefined,
          badge: branch.id === currentBranchId ? t('command.currentBadge') : t('command.branchPrefix'),
          keywords: [branch.id, 'branch', '分支', currentStoryTitle].filter(Boolean),
          icon: <GitBranch className="h-4 w-4" />,
          trackRecent: true,
          onSelect: () => {
            void runWithFlush(() => {
              if (settingsOpen) onCloseSettings()
              onNavigateInteractive({ storyId: currentStoryId, branchId: branch.id, submode: 'story' })
            })
          },
        })
      }
    }

    // 5. All primary workbench routes (including items hidden via sidebar customization & plugin pages).
    const routeSpecs: Array<{
      id: WorkspaceMode
      activityId: string
      label: string
      icon: CommandPaletteEntry['icon']
      keywords: string[]
    }> = [
      { id: 'ide', activityId: 'writing', label: t('workbench.activity.writing'), icon: <PenLine className="h-4 w-4" />, keywords: ['writing', 'ide', 'editor', '写作', '正文'] },
      { id: 'interactive', activityId: 'story', label: t('workbench.activity.game'), icon: <Gamepad2 className="h-4 w-4" />, keywords: ['game', 'interactive', 'story', '游戏', '互动'] },
      { id: 'lore', activityId: 'lore', label: t('workbench.activity.lore'), icon: <Database className="h-4 w-4" />, keywords: ['lore', 'codex', 'wiki', '资料库', '设定'] },
      { id: 'presets', activityId: 'teller', label: t('workbench.activity.teller'), icon: <SlidersHorizontal className="h-4 w-4" />, keywords: ['presets', 'teller', 'style', '创作方案', '风格'] },
      { id: 'versions', activityId: 'versions', label: t('workbench.activity.versions'), icon: <History className="h-4 w-4" />, keywords: ['versions', 'git', 'history', 'diff', '版本', '快照'] },
      { id: 'books', activityId: 'books', label: t('workbench.activity.books'), icon: <BookOpen className="h-4 w-4" />, keywords: ['books', 'projects', '作品', '书架', '项目'] },
      { id: 'agentchat', activityId: 'agentchat', label: t('workbench.activity.agentchat'), icon: <Terminal className="h-4 w-4" />, keywords: ['agentchat', 'terminal', 'chat', '工作台', '终端'] },
      { id: 'skills', activityId: 'skills', label: t('workbench.activity.skills'), icon: <Sparkles className="h-4 w-4" />, keywords: ['skills', '技能'] },
      { id: 'agents', activityId: 'agents', label: t('workbench.activity.agents'), icon: <Bot className="h-4 w-4" />, keywords: ['agents', 'profiles', '智能体'] },
      { id: 'automations', activityId: 'automations', label: t('workbench.activity.automations'), icon: <Clock3 className="h-4 w-4" />, keywords: ['automations', 'schedule', '自动化', '定时'] },
      { id: 'market', activityId: 'market', label: t('workbench.activity.market'), icon: <Package className="h-4 w-4" />, keywords: ['market', 'extensions', 'plugins', '资源中心', '扩展'] },
      ...(statisticsEnabled ? [{ id: 'statistics' as const, activityId: 'statistics', label: t('workbench.activity.statistics'), icon: <BarChart3 className="h-4 w-4" />, keywords: ['statistics', 'stats', 'analytics', '统计'] }] : []),
      ...(developerMode ? [{ id: 'trajectory' as const, activityId: 'trajectory', label: t('workbench.activity.trajectory'), icon: <Route className="h-4 w-4" />, keywords: ['trajectory', 'trace', 'debug', '轨迹'] }] : []),
    ]

    for (const route of routeSpecs) {
      const hidden = hiddenSet.has(route.activityId)
      const active = mode === route.id && !settingsOpen
      items.push({
        id: `route:${route.id}`,
        group: 'routes',
        scope: 'navigate',
        title: route.label,
        badge: active ? t('command.currentBadge') : hidden ? t('command.hiddenBadge') : undefined,
        keywords: route.keywords,
        icon: route.icon,
        trackRecent: true,
        onSelect: () => {
          void runWithFlush(() => {
            if (route.id === 'interactive') {
              onNavigateInteractive({ submode: 'story' })
              return
            }
            openRoute(route.id)
          })
        },
      })
    }

    for (const page of pluginPages) {
      const routeId = `plugin:${page.pluginId}/${page.id}` as const
      const hidden = hiddenSet.has(routeId)
      items.push({
        id: `route:${routeId}`,
        group: 'routes',
        scope: 'navigate',
        title: localized(page.title, i18n.language),
        badge: mode === routeId && !settingsOpen ? t('command.currentBadge') : hidden ? t('command.hiddenBadge') : undefined,
        keywords: [page.pluginId, page.id, 'plugin', '插件'],
        icon: <Puzzle className="h-4 w-4" />,
        trackRecent: true,
        onSelect: () => {
          void runWithFlush(() => openRoute(routeId))
        },
      })
    }

    // 6. Books / Projects switching.
    for (const book of books) {
      if (book.path === workspace) continue
      items.push({
        id: `book:${book.project_id || book.path}`,
        group: 'books',
        scope: 'navigate',
        title: book.name,
        subtitle: book.author || undefined,
        keywords: [book.name, book.author, 'book', 'project', '切换', '作品'].filter(Boolean),
        icon: <BookOpen className="h-4 w-4" />,
        onSelect: async () => {
          const switched = await onQuickSwitchBook(book.path)
          if (switched && settingsOpen) onCloseSettings()
        },
      })
    }

    // 7. Settings sections (field labels double as keywords for instant settings jump).
    for (const section of SETTINGS_SECTIONS) {
      const Icon = section.icon
      items.push({
        id: `setting:${section.id}`,
        group: 'settings',
        scope: 'navigate',
        title: t(section.titleKey),
        subtitle: t('workbench.activity.settings'),
        keywords: [section.id, 'settings', '设置', ...section.fieldKeys.map((key) => t(key))],
        icon: <Icon className="h-4 w-4" />,
        onSelect: () => requestSettingsSection(section.id),
      })
    }

    return items
  }, [
    activeStoryId,
    books,
    canSwapReferencePane,
    categoryNameById,
    currentBranchId,
    currentStoryId,
    developerMode,
    hiddenSet,
    i18n.language,
    interactiveSubmode,
    isStreaming,
    localAccess,
    loreItems,
    mode,
    modKey,
    onCloseSettings,
    onContinueWriting,
    onNavigateInteractive,
    onOpenFileInReference,
    onOpenGlobalSearch,
    onQuickSwitchBook,
    onSave,
    onSnapshotCreated,
    onSwapReferencePane,
    onToggleInteractiveRightPanel,
    onToggleReferencePane,
    onToggleSettings,
    onToggleWritingAgent,
    onToggleWritingSidebar,
    open,
    openPluginLauncher,
    openRoute,
    pluginPages,
    projectId,
    referencePaneOpen,
    resolvedTheme,
    runWithFlush,
    selectedFile,
    settingsOpen,
    statisticsEnabled,
    storeBranches,
    storeStories,
    stories,
    summary,
    t,
    toolNavigation,
    workspace,
  ])

  const preparedEntries = useMemo(() => prepareCommandEntries(entries), [entries])
  const currentTarget = currentCommandTargetId({
    mode,
    settingsOpen,
    selectedFile,
    currentStoryId: activeStoryId,
    activeLoreId,
  })
  const { scope, query, sections } = useMemo(
    () => buildCommandPaletteSections(preparedEntries, inputValue, recentIds, currentTarget),
    [currentTarget, inputValue, preparedEntries, recentIds],
  )

  const showFallbackSearch = Boolean(
    projectId
    && query.trim()
    && (scope === 'all' || scope === 'content'),
  )

  const firstItemValue = sections[0]?.entries[0]?.id ?? (showFallbackSearch ? FALLBACK_SEARCH_VALUE : '')
  useEffect(() => {
    setSelectedValue(firstItemValue)
  }, [firstItemValue, inputValue, open])

  const executeEntry = useCallback((entry: CommandPaletteEntry) => {
    if (entry.disabled || isComposingRef.current) return
    executedRef.current = true
    if (entry.trackRecent) recordRecent(entry.id)
    onOpenChange(false)
    void Promise.resolve(entry.onSelect()).catch((error) => {
      console.error('[command-palette] command execution failed', { id: entry.id, error })
    })
  }, [onOpenChange, recordRecent])

  const executeFallbackSearch = useCallback(() => {
    if (!query.trim() || isComposingRef.current) return
    executedRef.current = true
    onOpenChange(false)
    onOpenGlobalSearch(query.trim())
  }, [onOpenChange, onOpenGlobalSearch, query])

  const toggleScopePrefix = useCallback((prefix: string, targetScope: Exclude<CommandPaletteScope, 'all'>) => {
    setInputValue(scope === targetScope ? query : `${prefix}${query}`)
  }, [query, scope])

  return (
    <CommandDialog
      open={open}
      onOpenChange={onOpenChange}
      title={t('command.title')}
      description={t('command.description')}
      shouldFilter={false}
      onCloseAutoFocus={handleCloseAutoFocus}
      className="top-[12vh] w-[calc(100vw-1.5rem)] max-w-xl max-md:top-[calc(var(--nova-mobile-top,0px)+0.75rem)]! max-md:translate-y-0! border-[var(--nova-border)] bg-[var(--nova-menu-bg)] text-[var(--nova-text)] shadow-[var(--nova-shadow)]"
      commandProps={{
        loop: true,
        value: selectedValue,
        onValueChange: setSelectedValue,
        onKeyDown: (event) => {
          if (isComposingKeyboardEvent(event)) {
            if (event.key === 'Enter') event.stopPropagation()
          }
        },
      }}
    >
      <CommandInput
        value={inputValue}
        onValueChange={setInputValue}
        onCompositionStart={() => { isComposingRef.current = true }}
        onCompositionEnd={() => { isComposingRef.current = false }}
        placeholder={t('command.placeholder')}
        className="text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)]"
      />
      <CommandList className="max-h-[min(420px,54dvh)]" data-testid="command-palette-list">
        {sections.length === 0 && !showFallbackSearch && (
          <CommandEmpty>{t('command.empty')}</CommandEmpty>
        )}
        {sections.map((section, sectionIndex) => (
          <div key={section.id}>
            {sectionIndex > 0 && <CommandSeparator />}
            <CommandGroup heading={t(GROUP_LABEL_KEYS[section.id])} data-command-group={section.id}>
              {section.entries.map((entry) => (
                <CommandItem
                  key={entry.id}
                  value={entry.id}
                  disabled={entry.disabled}
                  onSelect={() => executeEntry(entry)}
                  className="cursor-pointer gap-2.5 py-2 text-[var(--nova-text)] data-[selected=true]:bg-[var(--nova-menu-item-hover-bg)]"
                >
                  <span className="flex size-4 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">
                    {entry.icon}
                  </span>
                  <span className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate text-sm leading-tight">{entry.title}</span>
                    {entry.subtitle && (
                      <span className="truncate text-[11px] leading-tight text-[var(--nova-text-faint)]">
                        {entry.subtitle}
                      </span>
                    )}
                  </span>
                  {entry.badge && (
                    <span
                      data-slot={entry.shortcut ? undefined : 'command-shortcut'}
                      className="ml-auto shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]"
                    >
                      {entry.badge}
                    </span>
                  )}
                  {entry.shortcut && (
                    <CommandShortcut className={entry.badge ? 'ml-1.5' : undefined}>
                      {entry.shortcut}
                    </CommandShortcut>
                  )}
                </CommandItem>
              ))}
            </CommandGroup>
          </div>
        ))}
        {showFallbackSearch && (
          <>
            {sections.length > 0 && <CommandSeparator />}
            <CommandGroup>
              <CommandItem
                value={FALLBACK_SEARCH_VALUE}
                onSelect={executeFallbackSearch}
                className="cursor-pointer gap-2.5 py-2 text-[var(--nova-text)] data-[selected=true]:bg-[var(--nova-menu-item-hover-bg)]"
              >
                <Search className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                <span className="min-w-0 flex-1 truncate text-sm">
                  {t('command.searchInFiles', { query: query.trim() })}
                </span>
                <CommandShortcut>{isMacPlatform() ? '⌘⇧F' : 'Ctrl+Shift+F'}</CommandShortcut>
              </CommandItem>
            </CommandGroup>
          </>
        )}
      </CommandList>
      <div className="-mx-1 -mb-1 flex flex-wrap items-center gap-1.5 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[11px] text-[var(--nova-text-faint)]">
        {SCOPE_CHIPS.map((chip) => {
          const active = scope === chip.scope
          return (
            <button
              key={chip.scope}
              type="button"
              aria-pressed={active}
              onClick={() => toggleScopePrefix(chip.prefix, chip.scope)}
              className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 transition-colors ${
                active
                  ? 'bg-[var(--nova-active)] text-[var(--nova-text)]'
                  : 'hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
              }`}
            >
              <kbd className="font-mono text-[10px] opacity-80">{chip.prefix}</kbd>
              <span>{t(chip.labelKey)}</span>
            </button>
          )
        })}
      </div>
    </CommandDialog>
  )
}

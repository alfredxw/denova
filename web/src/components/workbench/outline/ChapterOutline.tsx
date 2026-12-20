import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, FileText } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import type { FileNode } from '@/hooks/useWorkspace'
import type { ChapterStructure, ChapterSummary, DocumentPreview, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptNode, ManuscriptPathRename } from '@/lib/api'
import { BookSettingsShortcuts } from '@/components/workbench/BookSettingsShortcuts'
import { flattenFileTree } from '@/components/workbench/workbench-utils'
import { ChapterBulkConfirmButton } from './ChapterBulkConfirmButton'
import {
  ChapterOutlineList,
  type ChapterOutlineListHandle,
  type ChapterOutlineVolume,
} from './ChapterOutlineList'
import {
  ManuscriptCreateDialog,
  ManuscriptCreateMenu,
  type ManuscriptCreateRequest,
} from './ManuscriptCreateDialog'
import { OutlineFileActions, type OutlineFileMenuOperations } from './OutlineFileActions'
import { ManuscriptStructureMenu } from './ManuscriptStructureMenu'
import { remapManuscriptPath } from './manuscript-paths'

export interface OutlineRevealRequest {
  path: string
  nonce: number
}

interface ChapterOutlineProps {
  projectId: string
  workspace?: string
  tree: FileNode[]
  chapters: ChapterSummary[]
  structure?: ChapterStructure
  manuscript?: ManuscriptNode[]
  ideas?: DocumentPreview
  outline?: DocumentPreview
  chapterPlans: DocumentPreview[]
  selectedFile: string | null
  loreTabActive?: boolean
  revealRequest?: OutlineRevealRequest | null
  onSelectFile: (path: string) => void | Promise<void>
  onOpenLoreTab?: () => void | Promise<boolean | void>
  onOpenInReference?: (path: string) => void
  onReferenceFile?: (path: string) => void
  onRevealFile?: (path: string) => void | Promise<void>
  onRenameItem?: (path: string, newName: string) => Promise<void>
  onDeleteItem?: (path: string) => Promise<void>
  onDeleteManuscriptItem?: (path: string, renumber: boolean) => Promise<ManuscriptMutationResult | void>
  onCopyItem?: (from: string, to: string) => Promise<void>
  onCreateItem?: (path: string, type: 'file' | 'dir') => Promise<void>
  onInsertManuscriptItem?: (input: ManuscriptInsertInput) => Promise<ManuscriptMutationResult>
  onRenumberChapters?: () => void
  onExportTxt?: (initialTargetPath?: string) => void
  manuscriptRenames?: { renames: readonly ManuscriptPathRename[]; nonce: number } | null
  onChangeStructure?: () => void
  onRequestBookSettingCreate?: (item: { path: string; title: string }) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onSetChaptersConfirmed?: (paths: string[], confirmed: boolean) => void | Promise<void>
}

const BOOK_SETTINGS_HEADER_PINNED_KEY = 'nova.outline.book-settings-header-pinned'

// A fixed threshold also works when content is less than two viewport heights tall.
const BACK_TO_TOP_THRESHOLD_PX = 320

/**
 * Writing outline with a pinnable book-settings frame and windowed chapter navigation.
 * External chapter selections are located automatically without mounting the full book.
 */
export function ChapterOutline({
  projectId,
  workspace,
  tree,
  chapters,
  structure = 'volumes',
  manuscript,
  ideas,
  outline,
  chapterPlans,
  selectedFile,
  loreTabActive,
  revealRequest,
  onSelectFile,
  onOpenLoreTab,
  onOpenInReference,
  onReferenceFile,
  onRevealFile,
  onRenameItem,
  onDeleteItem,
  onDeleteManuscriptItem,
  onCopyItem,
  onCreateItem,
  onInsertManuscriptItem,
  onRenumberChapters,
  onExportTxt,
  manuscriptRenames,
  onChangeStructure,
  onRequestBookSettingCreate,
  onSetChapterConfirmed,
  onSetChaptersConfirmed,
}: ChapterOutlineProps) {
  const { t } = useTranslation()
  const [headerPinned, setHeaderPinned] = useState(readBookSettingsHeaderPinned)
  const [collapsedVolumes, setCollapsedVolumes] = useState<Set<string>>(() => new Set())
  const [chapterPlanHistoryExpanded, setChapterPlanHistoryExpanded] = useState(false)
  const [createRequest, setCreateRequest] = useState<ManuscriptCreateRequest | null>(null)
  useEffect(() => {
    if (!manuscriptRenames?.renames.length) return
    setCollapsedVolumes((previous) => {
      if (previous.size === 0) return previous
      const next = new Set<string>()
      for (const key of previous) next.add(remapManuscriptPath(key, manuscriptRenames.renames))
      return next
    })
  }, [manuscriptRenames])
  const volumes = useMemo(() => groupChaptersByVolume(chapters, t, manuscript, structure), [chapters, t, manuscript, structure])
  const containers = useMemo(() => {
    const all: ChapterOutlineVolume[] = []
    const visit = (groups: ChapterOutlineVolume[]) => { for (const group of groups) { if (!group.hidden && group.key !== 'chapters') all.push(group); visit(group.children || []) } }
    visit(volumes)
    return all
  }, [volumes])
  const latestChapterPlan = chapterPlans[chapterPlans.length - 1]
  const historicalChapterPlans = useMemo(() => chapterPlans.slice(0, -1), [chapterPlans])
  const latestChapter = chapters[chapters.length - 1]

  useEffect(() => {
    try {
      window.localStorage.setItem(BOOK_SETTINGS_HEADER_PINNED_KEY, String(headerPinned))
    } catch (error) {
      console.warn('Failed to save the book-settings header pin preference', error)
    }
  }, [headerPinned])

  useEffect(() => {
    if (selectedFile && historicalChapterPlans.some((plan) => plan.path === selectedFile)) {
      setChapterPlanHistoryExpanded(true)
    }
  }, [historicalChapterPlans, selectedFile])

  const toggleVolume = useCallback((key: string) => {
    setCollapsedVolumes(prev => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }, [])
  const allVolumesCollapsed = containers.length > 0 && containers.every((volume) => collapsedVolumes.has(volume.key))
  const toggleAllVolumes = useCallback(() => {
    setCollapsedVolumes((previous) => {
      const shouldExpand = containers.length > 0 && containers.every((volume) => previous.has(volume.key))
      return shouldExpand ? new Set() : new Set(containers.map((volume) => volume.key))
    })
  }, [containers])

  // Keep row callbacks stable so selecting one chapter cannot invalidate every mounted row.
  const callbackRef = useRef({
    onSelectFile,
    onOpenLoreTab,
    onOpenInReference,
    onReferenceFile,
    onRevealFile,
    onRenameItem,
    onDeleteItem,
    onDeleteManuscriptItem,
    onCopyItem,
    onCreateItem,
    onInsertManuscriptItem,
    onExportTxt,
    onRequestBookSettingCreate,
    onSetChapterConfirmed,
    onSetChaptersConfirmed,
  })
  callbackRef.current = {
    onSelectFile,
    onOpenLoreTab,
    onOpenInReference,
    onReferenceFile,
    onRevealFile,
    onRenameItem,
    onDeleteItem,
    onDeleteManuscriptItem,
    onCopyItem,
    onCreateItem,
    onInsertManuscriptItem,
    onExportTxt,
    onRequestBookSettingCreate,
    onSetChapterConfirmed,
    onSetChaptersConfirmed,
  }

  const listRef = useRef<ChapterOutlineListHandle>(null)
  const panelSelectionRef = useRef(false)
  const lastAutoLocatedRef = useRef<string | null>(null)
  const locateFrameRef = useRef<number | null>(null)
  const [listScrolled, setListScrolled] = useState(false)
  const [backToTopVisible, setBackToTopVisible] = useState(false)

  const handleSelectFileFromPanel = useCallback((path: string) => {
    panelSelectionRef.current = true
    void callbackRef.current.onSelectFile(path)
  }, [])

  const handleSetChapterConfirmed = useCallback((path: string, confirmed: boolean) => {
    return callbackRef.current.onSetChapterConfirmed(path, confirmed)
  }, [])
  const handleSetChaptersConfirmed = useCallback((paths: string[], confirmed: boolean) => {
    return callbackRef.current.onSetChaptersConfirmed?.(paths, confirmed) ?? Promise.resolve()
  }, [])
  const handleOpenInReference = useCallback((path: string) => {
    callbackRef.current.onOpenInReference?.(path)
  }, [])
  const handleReferenceFile = useCallback((path: string) => {
    callbackRef.current.onReferenceFile?.(path)
  }, [])
  const handleRevealFile = useCallback((path: string) => {
    return callbackRef.current.onRevealFile?.(path)
  }, [])
  const handleRenameItem = useCallback((path: string, newName: string) => {
    return callbackRef.current.onRenameItem?.(path, newName) ?? Promise.resolve()
  }, [])
  const handleDeleteItem = useCallback((path: string) => {
    return callbackRef.current.onDeleteItem?.(path) ?? Promise.resolve()
  }, [])
  const handleDeleteManuscriptItem = useCallback(async (path: string, renumber: boolean) => {
    const result = await callbackRef.current.onDeleteManuscriptItem?.(path, renumber)
    if (result?.renames?.length) {
      setCollapsedVolumes((previous) => {
        if (previous.size === 0) return previous
        const next = new Set<string>()
        for (const key of previous) {
          if (key === path || key.startsWith(`${path}/`)) continue
          next.add(remapManuscriptPath(key, result.renames))
        }
        return next
      })
    }
  }, [])
  const handleCopyItem = useCallback((from: string, to: string) => {
    return callbackRef.current.onCopyItem?.(from, to) ?? Promise.resolve()
  }, [])
  const handleCreateItem = useCallback((path: string, type: 'file' | 'dir') => {
    return callbackRef.current.onCreateItem?.(path, type) ?? Promise.resolve()
  }, [])
  const handleInsertManuscriptItem = useCallback((input: ManuscriptInsertInput) => {
    return callbackRef.current.onInsertManuscriptItem!(input)
  }, [])
  const handleOpenLoreTab = useCallback(() => callbackRef.current.onOpenLoreTab?.(), [])
  const handleRequestBookSettingCreate = useCallback((item: { path: string; title: string }) => {
    callbackRef.current.onRequestBookSettingCreate?.(item)
  }, [])
  const handleExportTxtNode = useCallback((targetPath: string) => {
    callbackRef.current.onExportTxt?.(targetPath)
  }, [])
  const handleExportTxtBook = useCallback(() => {
    callbackRef.current.onExportTxt?.()
  }, [])

  const chapterVolumeByPath = useMemo(() => {
    const result = new Map<string, string>()
    for (const volume of volumes) {
      for (const chapter of volume.chapters) result.set(chapter.path, chapter.path.slice(0, chapter.path.lastIndexOf('/')))
    }
    return result
  }, [volumes])
  const defaultVolumePath = (selectedFile && chapterVolumeByPath.get(selectedFile))
    || latestChapter?.volume_path
    || 'chapters'

  const handleCreatedChapter = useCallback((path: string, type: 'file' | 'dir', result?: ManuscriptMutationResult) => {
    if (result?.renames?.length) {
      setCollapsedVolumes((previous) => {
        if (previous.size === 0) return previous
        const next = new Set<string>()
        for (const key of previous) next.add(remapManuscriptPath(key, result.renames))
        return next
      })
    }
    if (type === 'dir') { setCollapsedVolumes((previous) => new Set([...previous].filter((parent) => !path.startsWith(parent)))); return }
    panelSelectionRef.current = false
    lastAutoLocatedRef.current = null
    return callbackRef.current.onSelectFile(path)
  }, [])
  const handleCreateChapterInVolume = useCallback((volumePath: string) => {
    setCreateRequest({ kind: structure === 'sections' && volumePath.split('/').length === 3 ? 'section' : 'chapter', parentPath: volumePath })
  }, [structure])
  const titleByPathRef = useRef<Map<string, string>>(new Map())
  titleByPathRef.current = useMemo(() => {
    const map = new Map<string, string>()
    for (const chapter of chapters) map.set(chapter.path, chapter.display_title)
    for (const container of containers) map.set(container.key, container.label)
    return map
  }, [chapters, containers])
  const openInsertRequest = useCallback((anchorPath: string, position: 'before' | 'after') => {
    const isSection = structure === 'sections' && anchorPath.split('/').length === 4
    setCreateRequest({
      kind: isSection ? 'section' : 'chapter',
      anchorPath,
      anchorTitle: titleByPathRef.current.get(anchorPath) || '',
      position,
    })
  }, [structure])
  const handleInsertBefore = useCallback((anchorPath: string) => openInsertRequest(anchorPath, 'before'), [openInsertRequest])
  const handleInsertAfter = useCallback((anchorPath: string) => openInsertRequest(anchorPath, 'after'), [openInsertRequest])

  const cancelScheduledLocate = useCallback(() => {
    if (locateFrameRef.current === null) return
    cancelAnimationFrame(locateFrameRef.current)
    locateFrameRef.current = null
  }, [])

  const locateChapter = useCallback((path: string) => {
    const volumeKey = chapterVolumeByPath.get(path)
    if (!volumeKey) return
    setCollapsedVolumes((prev) => {
      return new Set([...prev].filter((key) => key !== volumeKey && !volumeKey.startsWith(`${key}/`)))
    })
    // A collapsed volume needs one render before Virtuoso can resolve the row index.
    cancelScheduledLocate()
    locateFrameRef.current = requestAnimationFrame(() => {
      locateFrameRef.current = requestAnimationFrame(() => {
        locateFrameRef.current = null
        listRef.current?.scrollToChapter(path)
      })
    })
  }, [cancelScheduledLocate, chapterVolumeByPath])

  useEffect(() => cancelScheduledLocate, [cancelScheduledLocate])

  const handleScrollTopChange = useCallback((scrollTop: number) => {
    setListScrolled(scrollTop > 0)
    setBackToTopVisible(scrollTop > BACK_TO_TOP_THRESHOLD_PX)
  }, [])

  const selectedIsChapter = selectedFile !== null && chapterVolumeByPath.has(selectedFile)

  // 章节切换来自面板外部（编辑器 tab、搜索、切回大纲 tab 重挂载等）时，自动把当前章节滚到视野中央
  useEffect(() => {
    const fromPanel = panelSelectionRef.current
    panelSelectionRef.current = false
    if (!selectedFile || chapters.length === 0 || !selectedIsChapter) return
    if (revealRequest?.path === selectedFile) return
    if (fromPanel) {
      lastAutoLocatedRef.current = selectedFile
      return
    }
    if (lastAutoLocatedRef.current === selectedFile) return
    lastAutoLocatedRef.current = selectedFile
    locateChapter(selectedFile)
  }, [chapters.length, locateChapter, revealRequest?.path, selectedFile, selectedIsChapter])

  const latestChapterPath = latestChapter?.path ?? null

  useEffect(() => {
    if (!revealRequest?.path) return
    locateChapter(revealRequest.path)
  }, [locateChapter, revealRequest?.nonce, revealRequest?.path])

  const scrollToTop = useCallback(() => listRef.current?.scrollToTop(), [])
  const locateLatestChapter = useCallback(() => {
    if (latestChapterPath) locateChapter(latestChapterPath)
  }, [latestChapterPath, locateChapter])
  const toggleHeaderPinned = useCallback(() => setHeaderPinned((pinned) => !pinned), [])

  const stableOpenInReference = onOpenInReference ? handleOpenInReference : undefined
  const stableReferenceFile = onReferenceFile ? handleReferenceFile : undefined
  const stableRevealFile = onRevealFile ? handleRevealFile : undefined
  const stableRenameItem = onRenameItem ? handleRenameItem : undefined
  const stableDeleteItem = onDeleteItem ? handleDeleteItem : undefined
  const stableDeleteManuscriptItem = onDeleteManuscriptItem ? handleDeleteManuscriptItem : undefined
  const stableInsertBefore = onInsertManuscriptItem ? handleInsertBefore : undefined
  const stableInsertAfter = onInsertManuscriptItem ? handleInsertAfter : undefined
  const stableExportTxtNode = onExportTxt ? handleExportTxtNode : undefined
  const stableExportTxtBook = onExportTxt ? handleExportTxtBook : undefined
  const stableCopyItem = onCopyItem ? handleCopyItem : undefined
  const canCreateOrInsert = Boolean(onCreateItem || onInsertManuscriptItem)
  const existingPaths = useMemo(() => flattenFileTree(tree), [tree])
  const existingPathsRef = useRef(existingPaths)
  existingPathsRef.current = existingPaths
  const getExistingPaths = useCallback(() => existingPathsRef.current, [])
  const chapterFileOperations = useMemo<OutlineFileMenuOperations>(() => ({
    projectId,
    workspace,
    getExistingPaths,
    onCopyItem: stableCopyItem,
  }), [getExistingPaths, projectId, stableCopyItem, workspace])
  const chapterCountLabel = useCallback((count: number) => t(structure === 'sections' ? 'bookStructure.sectionCount' : 'common.chapters', { count }), [structure, t])
  const bookSettingsHeaderFrame = (
    <div
      data-testid="book-settings-header-frame"
      className={`shrink-0 border-b bg-[var(--nova-surface)] p-2 ${
        headerPinned && listScrolled ? 'border-[var(--nova-border)]' : 'border-transparent'
      }`}
    >
      <BookSettingsShortcuts
        projectId={projectId}
        tree={tree}
        outline={outline}
        ideas={ideas}
        chapterPlans={chapterPlans}
        selectedFile={selectedFile}
        loreTabActive={loreTabActive}
        headerPinned={headerPinned}
        onSelectFile={handleSelectFileFromPanel}
        onOpenLoreTab={onOpenLoreTab ? handleOpenLoreTab : undefined}
        latestChapterAvailable={Boolean(latestChapterPath)}
        backToTopAvailable={backToTopVisible}
        onLocateLatestChapter={locateLatestChapter}
        onBackToTop={scrollToTop}
        onToggleHeaderPinned={toggleHeaderPinned}
        onOpenInReference={stableOpenInReference}
        onReferenceFile={stableReferenceFile}
        onRevealFile={stableRevealFile}
        onRenameItem={stableRenameItem}
        onDeleteItem={stableDeleteItem}
        onRequestCreate={onRequestBookSettingCreate ? handleRequestBookSettingCreate : undefined}
      />
    </div>
  )

  const navigationHeader = (
    <>
      {!headerPinned ? bookSettingsHeaderFrame : null}
      <div className="p-2">
        <div className="space-y-3">
          {chapterPlans.length === 0 ? (
            <section className="flex items-center justify-between gap-2 px-1 py-1 text-[11px] font-medium text-[var(--nova-text-faint)]">
              <span>{t('planning.chapterPlans')}</span>
              <span>{t('planning.chapterPlansEmpty')}</span>
            </section>
          ) : (
            <section className="space-y-1">
              {latestChapterPlan ? (
                <div className="space-y-1">
                  <div className="px-1 text-[11px] font-medium text-[var(--nova-text-faint)]">
                    {t('planning.currentChapterPlan')}
                  </div>
                  <PlanningListItem
                    document={latestChapterPlan}
                    selected={selectedFile === latestChapterPlan.path}
                    onSelectFile={handleSelectFileFromPanel}
                    onOpenInReference={stableOpenInReference}
                    onReferenceFile={stableReferenceFile}
                    onRevealFile={stableRevealFile}
                    onRenameItem={stableRenameItem}
                    onDeleteItem={stableDeleteItem}
                  />
                </div>
              ) : null}
              {historicalChapterPlans.length > 0 ? (
                <>
                  <button
                    type="button"
                    className="nova-nav-item flex w-full items-center gap-2 rounded-[var(--nova-radius)] px-2 py-1.5 text-left text-[11px] text-[var(--nova-text-muted)]"
                    aria-label={`${t('planning.chapterPlanHistory')} ${t('planning.chapterPlanCount', { count: historicalChapterPlans.length })}`}
                    aria-expanded={chapterPlanHistoryExpanded}
                    onClick={() => setChapterPlanHistoryExpanded((expanded) => !expanded)}
                  >
                    {chapterPlanHistoryExpanded ? (
                      <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                    )}
                    <span className="min-w-0 flex-1 truncate">{t('planning.chapterPlanHistory')}</span>
                    <span className="shrink-0 text-[var(--nova-text-faint)]">{t('planning.chapterPlanCount', { count: historicalChapterPlans.length })}</span>
                  </button>
                  {chapterPlanHistoryExpanded ? (
                    <div className="space-y-1 pl-4">
                      {historicalChapterPlans.map((plan) => (
                        <PlanningListItem
                          key={plan.path}
                          document={plan}
                          selected={selectedFile === plan.path}
                          onSelectFile={handleSelectFileFromPanel}
                          onOpenInReference={stableOpenInReference}
                          onReferenceFile={stableReferenceFile}
                          onRevealFile={stableRevealFile}
                          onRenameItem={stableRenameItem}
                          onDeleteItem={stableDeleteItem}
                        />
                      ))}
                    </div>
                  ) : null}
                </>
              ) : null}
            </section>
          )}

          <section className="space-y-1.5">
            <div className="flex items-center justify-between gap-2 px-1 text-[11px] font-medium text-[var(--nova-text-faint)]">
              <span className="shrink-0">{t('bookStructure.manuscript')}</span>
              <div className="flex items-center gap-1">
                {onSetChaptersConfirmed ? (
                  <ChapterBulkConfirmButton
                    chapters={chapters}
                    scope="book"
                    onSetChaptersConfirmed={handleSetChaptersConfirmed}
                    className="mr-0.5"
                  />
                ) : null}
                {containers.length > 0 ? (
                  <TooltipIconButton
                    label={t(allVolumesCollapsed ? 'common.expandAll' : 'common.collapseAll')}
                    tooltipSide="bottom"
                    className="shrink-0"
                    onClick={toggleAllVolumes}
                  >
                    {allVolumesCollapsed ? <ChevronsUpDown className="h-3.5 w-3.5" /> : <ChevronsDownUp className="h-3.5 w-3.5" />}
                  </TooltipIconButton>
                ) : null}
                {canCreateOrInsert ? <ManuscriptCreateMenu structure={structure} onSelect={setCreateRequest} /> : null}
                {projectId && (stableExportTxtBook || onRenumberChapters || onChangeStructure) ? (
                  <ManuscriptStructureMenu
                    onExportTxt={stableExportTxtBook}
                    onRenumberChapters={onRenumberChapters}
                    onChangeStructure={onChangeStructure}
                  />
                ) : null}
              </div>
            </div>
            {volumes.length === 0 ? <PlanningEmptyState text={t('planning.noChapters')} /> : null}
          </section>
        </div>
      </div>
    </>
  )

  return (
    <div className="flex h-full min-h-0 flex-col">
      {headerPinned ? bookSettingsHeaderFrame : null}
      <ChapterOutlineList
        ref={listRef}
        header={navigationHeader}
        navigationLabel={t('planning.outlineNavigation')}
        volumes={volumes}
        collapsedVolumes={collapsedVolumes}
        selectedFile={selectedFile}
        chapterCountLabel={chapterCountLabel}
        onToggleVolume={toggleVolume}
        onScrollTopChange={handleScrollTopChange}
        onSelectFile={handleSelectFileFromPanel}
        onSetChapterConfirmed={handleSetChapterConfirmed}
        onSetChaptersConfirmed={onSetChaptersConfirmed ? handleSetChaptersConfirmed : undefined}
        onOpenInReference={stableOpenInReference}
        onReferenceFile={stableReferenceFile}
        onRevealFile={stableRevealFile}
        onRenameItem={stableRenameItem}
        onDeleteItem={stableDeleteItem}
        onDeleteManuscriptItem={stableDeleteManuscriptItem}
        onCreateChapterInVolume={canCreateOrInsert ? handleCreateChapterInVolume : undefined}
        onInsertBefore={stableInsertBefore}
        onInsertAfter={stableInsertAfter}
        onExportTxt={stableExportTxtNode}
        isSectionsStructure={structure === 'sections'}
        fileOperations={chapterFileOperations}
      />
      {canCreateOrInsert ? (
        <ManuscriptCreateDialog
          projectId={projectId}
          request={createRequest}
          chapters={chapters}
          structure={structure}
          containers={containers}
          defaultParentPath={defaultVolumePath}
          onOpenChange={(open) => { if (!open) setCreateRequest(null) }}
          onCreateItem={onCreateItem ? handleCreateItem : undefined}
          onInsertItem={onInsertManuscriptItem ? handleInsertManuscriptItem : undefined}
          onCreated={handleCreatedChapter}
        />
      ) : null}
    </div>
  )
}

const PlanningListItem = memo(function PlanningListItem({
  document,
  selected,
  onSelectFile,
  onOpenInReference,
  onReferenceFile,
  onRevealFile,
  onRenameItem,
  onDeleteItem,
}: {
  document: DocumentPreview
  selected: boolean
  onSelectFile: (path: string) => void | Promise<void>
  onOpenInReference?: (path: string) => void
  onReferenceFile?: (path: string) => void
  onRevealFile?: (path: string) => void | Promise<void>
  onRenameItem?: (path: string, newName: string) => Promise<void>
  onDeleteItem?: (path: string) => Promise<void>
}) {
  return (
    <OutlineFileActions
      path={document.path}
      onOpenInReference={onOpenInReference}
      onReferenceFile={onReferenceFile}
      onRevealFile={onRevealFile}
      onRenameItem={onRenameItem}
      onDeleteItem={onDeleteItem}
    >
      <button
        type="button"
        className={`nova-nav-item w-full border px-2 py-1 pr-8 text-left !text-sm !leading-normal ${
          selected
            ? 'is-active border-[var(--nova-border)]'
            : 'border-transparent bg-[var(--nova-surface)]'
        }`}
        onClick={(event) => {
          if (event.altKey && onOpenInReference) {
            event.preventDefault()
            onOpenInReference(document.path)
            return
          }
          void onSelectFile(document.path)
        }}
      >
        <div className="flex min-w-0 items-center gap-2">
          <FileText className={`h-3.5 w-3.5 shrink-0 ${selected ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
          <span className="min-w-0 flex-1 truncate font-medium">{document.title}</span>
        </div>
      </button>
    </OutlineFileActions>
  )
})

function PlanningEmptyState({ text }: { text: string }) {
  return (
    <div className="rounded border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2 text-[11px] text-[var(--nova-text-faint)]">
      {text}
    </div>
  )
}

function groupChaptersByVolume(chapters: ChapterSummary[], t: (key: string) => string, nodes?: ManuscriptNode[], structure?: ChapterStructure): ChapterOutlineVolume[] {
  if (nodes) {
    if (nodes.length === 0) return []
    const byPath = new Map(chapters.map((chapter) => [chapter.path, chapter]))
    const build = (node: ManuscriptNode, depth: number, parents: string[]): ChapterOutlineVolume => {
      const children = (node.children || []).filter((child) => child.directory).map((child) => build(child, depth + 1, [...parents, node.title]))
      const directChapters = (node.children || []).flatMap((child) => byPath.get(child.path) ? [byPath.get(child.path)!] : [])
      return { key: node.path, label: node.title, index: node.index, depth, children, directChapters, order: node.children?.map((child) => child.path), chapters: [...directChapters, ...children.flatMap((child) => child.chapters)], breadcrumb: [...parents, node.title].join(' / ') }
    }
    if (structure === 'chapters' && nodes.every((node) => !node.directory)) return [{ key: 'chapters', label: '', chapters, hidden: true }]
    return nodes.flatMap((node) => node.directory ? [build(node, 0, [])] : byPath.has(node.path) ? [{ key: node.path, label: '', chapters: [byPath.get(node.path)!], hidden: true }] : [])
  }
  const map = new Map<string, ChapterOutlineVolume>()
  for (const chapter of chapters) {
    const key = chapter.volume_path || chapter.volume || 'chapters'
    const label = chapter.volume || t('planning.unvolumed')
    const existing = map.get(key)
    if (existing) {
      existing.chapters.push(chapter)
    } else {
      map.set(key, { key, label, chapters: [chapter] })
    }
  }
  return Array.from(map.values())
}

function readBookSettingsHeaderPinned() {
  if (typeof window === 'undefined') return true
  try {
    return window.localStorage.getItem(BOOK_SETTINGS_HEADER_PINNED_KEY) !== 'false'
  } catch (error) {
    console.warn('Failed to read the book-settings header pin preference', error)
    return true
  }
}

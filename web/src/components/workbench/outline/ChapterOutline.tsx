import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, Download, Ellipsis, FileText, ListOrdered, ListTree } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { BookSettingsShortcuts } from '@/components/workbench/BookSettingsShortcuts'
import { flattenFileTree } from '@/components/workbench/workbench-utils'
import type { FileNode } from '@/hooks/useWorkspace'
import type { ChapterStructure, ChapterSummary, DocumentPreview, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptNode, ManuscriptPathRename } from '@/lib/api'
import { ChapterOutlineList, type ChapterOutlineListHandle, type ChapterOutlineVolume } from './ChapterOutlineList'
import { ManuscriptCreateDialog, ManuscriptCreateMenu, type ManuscriptCreateRequest } from './ManuscriptCreateDialog'
import { OutlineFileActions, type OutlineFileActionHandlers, type OutlineFileMenuOperations } from './OutlineFileActions'
import { remapManuscriptPath } from './manuscript-paths'
import '@/components/file-tree/FileTreeMenu.css'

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
}

const BOOK_SETTINGS_HEADER_PINNED_KEY = 'nova.outline.book-settings-header-pinned'
const BACK_TO_TOP_THRESHOLD_PX = 320

/** Writing outline with a pinnable book-settings frame and windowed chapter navigation. */
export function ChapterOutline(props: ChapterOutlineProps) {
  const {
    projectId, workspace, tree, chapters, structure = 'volumes', manuscript, ideas, outline,
    chapterPlans, selectedFile, loreTabActive, revealRequest, manuscriptRenames, onRenumberChapters, onChangeStructure,
  } = props
  const { t } = useTranslation()
  const [headerPinned, setHeaderPinned] = useState(() => {
    try { return typeof window === 'undefined' || window.localStorage.getItem(BOOK_SETTINGS_HEADER_PINNED_KEY) !== 'false' } catch { return true }
  })
  const [collapsedVolumes, setCollapsedVolumes] = useState<Set<string>>(() => new Set())
  const [planHistoryOpen, setPlanHistoryOpen] = useState(false)
  const [createRequest, setCreateRequest] = useState<ManuscriptCreateRequest | null>(null)
  const [listScrolled, setListScrolled] = useState(false)
  const [backToTopVisible, setBackToTopVisible] = useState(false)

  const propsRef = useRef(props)
  propsRef.current = props
  const listRef = useRef<ChapterOutlineListHandle>(null)
  const panelSelectionRef = useRef(false)
  const lastAutoLocatedRef = useRef<string | null>(null)
  const locateFrameRef = useRef<number | null>(null)

  const remapCollapsed = useCallback((renames: readonly ManuscriptPathRename[], deletedPath?: string) => {
    if (!renames.length) return
    setCollapsedVolumes((prev) => {
      if (prev.size === 0) return prev
      const next = new Set<string>()
      for (const key of prev) {
        if (deletedPath && (key === deletedPath || key.startsWith(`${deletedPath}/`))) continue
        next.add(remapManuscriptPath(key, renames))
      }
      return next
    })
  }, [])

  useEffect(() => { if (manuscriptRenames?.renames.length) remapCollapsed(manuscriptRenames.renames) }, [manuscriptRenames, remapCollapsed])
  useEffect(() => { try { window.localStorage.setItem(BOOK_SETTINGS_HEADER_PINNED_KEY, String(headerPinned)) } catch { /* ignore */ } }, [headerPinned])

  const volumes = useMemo(() => groupChaptersByVolume(chapters, t, manuscript, structure), [chapters, t, manuscript, structure])
  const containers = useMemo(() => {
    const all: ChapterOutlineVolume[] = []
    const visit = (groups: ChapterOutlineVolume[]) => { for (const g of groups) { if (!g.hidden && g.key !== 'chapters') all.push(g); visit(g.children || []) } }
    visit(volumes)
    return all
  }, [volumes])
  const latestChapterPlan = chapterPlans[chapterPlans.length - 1]
  const historicalPlans = useMemo(() => chapterPlans.slice(0, -1), [chapterPlans])
  const latestChapter = chapters[chapters.length - 1]

  useEffect(() => {
    if (selectedFile && historicalPlans.some((plan) => plan.path === selectedFile)) setPlanHistoryOpen(true)
  }, [historicalPlans, selectedFile])

  const toggleVolume = useCallback((key: string) => {
    setCollapsedVolumes((prev) => { const next = new Set(prev); if (next.has(key)) next.delete(key); else next.add(key); return next })
  }, [])
  const allCollapsed = containers.length > 0 && containers.every((v) => collapsedVolumes.has(v.key))
  const toggleAllVolumes = useCallback(() => {
    setCollapsedVolumes((prev) => (containers.length > 0 && containers.every((v) => prev.has(v.key)) ? new Set() : new Set(containers.map((v) => v.key))))
  }, [containers])

  const chapterVolumeByPath = useMemo(() => {
    const map = new Map<string, string>()
    for (const v of volumes) for (const ch of v.chapters) map.set(ch.path, ch.path.slice(0, ch.path.lastIndexOf('/')))
    return map
  }, [volumes])
  const titleByPathRef = useRef<Map<string, string>>(new Map())
  titleByPathRef.current = useMemo(() => {
    const map = new Map<string, string>()
    for (const ch of chapters) map.set(ch.path, ch.display_title)
    for (const c of containers) map.set(c.key, c.label)
    return map
  }, [chapters, containers])

  const openInsertRequest = useCallback((anchorPath: string, position: 'before' | 'after') => {
    setCreateRequest({ kind: structure === 'sections' && anchorPath.split('/').length === 4 ? 'section' : 'chapter', anchorPath, anchorTitle: titleByPathRef.current.get(anchorPath) || '', position })
  }, [structure])

  const canCreateOrInsert = Boolean(props.onCreateItem || props.onInsertManuscriptItem)
  const hasOpenRef = Boolean(props.onOpenInReference)
  const hasRefFile = Boolean(props.onReferenceFile)
  const hasReveal = Boolean(props.onRevealFile)
  const hasRename = Boolean(props.onRenameItem)
  const hasDelete = Boolean(props.onDeleteItem)
  const hasDeleteMs = Boolean(props.onDeleteManuscriptItem)
  const hasInsertMs = Boolean(props.onInsertManuscriptItem)
  const hasExport = Boolean(props.onExportTxt)
  const hasCopy = Boolean(props.onCopyItem)

  const rowHandlers = useMemo<OutlineFileActionHandlers>(() => ({
    onOpenInReference: hasOpenRef ? (path) => propsRef.current.onOpenInReference?.(path) : undefined,
    onReferenceFile: hasRefFile ? (path) => propsRef.current.onReferenceFile?.(path) : undefined,
    onRevealFile: hasReveal ? (path) => propsRef.current.onRevealFile?.(path) : undefined,
    onRenameItem: hasRename ? (path, name) => propsRef.current.onRenameItem?.(path, name) ?? Promise.resolve() : undefined,
    onDeleteItem: hasDelete ? (path) => propsRef.current.onDeleteItem?.(path) ?? Promise.resolve() : undefined,
    onDeleteWithRenumber: hasDeleteMs ? async (path, renumber) => {
      const result = await propsRef.current.onDeleteManuscriptItem?.(path, renumber)
      if (result?.renames?.length) remapCollapsed(result.renames, path)
    } : undefined,
    onCreateChapter: canCreateOrInsert ? (volumePath) => setCreateRequest({ kind: structure === 'sections' && volumePath.split('/').length === 3 ? 'section' : 'chapter', parentPath: volumePath }) : undefined,
    onInsertBefore: hasInsertMs ? (anchorPath) => openInsertRequest(anchorPath, 'before') : undefined,
    onInsertAfter: hasInsertMs ? (anchorPath) => openInsertRequest(anchorPath, 'after') : undefined,
    onExportTxt: hasExport ? (targetPath) => propsRef.current.onExportTxt?.(targetPath) : undefined,
  }), [canCreateOrInsert, hasDelete, hasDeleteMs, hasExport, hasInsertMs, hasOpenRef, hasRefFile, hasRename, hasReveal, openInsertRequest, remapCollapsed, structure])

  const existingPathsRef = useRef<string[]>([])
  existingPathsRef.current = useMemo(() => flattenFileTree(tree), [tree])
  const fileOperations = useMemo<OutlineFileMenuOperations>(() => ({
    projectId,
    workspace,
    getExistingPaths: () => existingPathsRef.current,
    onCopyItem: hasCopy ? (from, to) => propsRef.current.onCopyItem?.(from, to) ?? Promise.resolve() : undefined,
  }), [hasCopy, projectId, workspace])

  const handleSelectFile = useCallback((path: string) => { panelSelectionRef.current = true; void propsRef.current.onSelectFile(path) }, [])
  const handleSetConfirmed = useCallback((path: string, confirmed: boolean) => propsRef.current.onSetChapterConfirmed(path, confirmed), [])
  const handleCreated = useCallback((path: string, type: 'file' | 'dir', result?: ManuscriptMutationResult) => {
    if (result?.renames?.length) remapCollapsed(result.renames)
    if (type === 'dir') { setCollapsedVolumes((prev) => new Set([...prev].filter((parent) => !path.startsWith(parent)))); return }
    panelSelectionRef.current = false
    lastAutoLocatedRef.current = null
    return propsRef.current.onSelectFile(path)
  }, [remapCollapsed])

  const cancelLocate = useCallback(() => { if (locateFrameRef.current !== null) { cancelAnimationFrame(locateFrameRef.current); locateFrameRef.current = null } }, [])
  const locateChapter = useCallback((path: string) => {
    const volumeKey = chapterVolumeByPath.get(path)
    if (!volumeKey) return
    setCollapsedVolumes((prev) => new Set([...prev].filter((key) => key !== volumeKey && !volumeKey.startsWith(`${key}/`))))
    cancelLocate()
    locateFrameRef.current = requestAnimationFrame(() => {
      locateFrameRef.current = requestAnimationFrame(() => { locateFrameRef.current = null; listRef.current?.scrollToChapter(path) })
    })
  }, [cancelLocate, chapterVolumeByPath])
  useEffect(() => cancelLocate, [cancelLocate])

  const selectedIsChapter = selectedFile !== null && chapterVolumeByPath.has(selectedFile)
  useEffect(() => {
    const fromPanel = panelSelectionRef.current
    panelSelectionRef.current = false
    if (!selectedFile || chapters.length === 0 || !selectedIsChapter || revealRequest?.path === selectedFile) return
    if (fromPanel) { lastAutoLocatedRef.current = selectedFile; return }
    if (lastAutoLocatedRef.current === selectedFile) return
    lastAutoLocatedRef.current = selectedFile
    locateChapter(selectedFile)
  }, [chapters.length, locateChapter, revealRequest?.path, selectedFile, selectedIsChapter])

  useEffect(() => { if (revealRequest?.path) locateChapter(revealRequest.path) }, [locateChapter, revealRequest?.nonce, revealRequest?.path])

  const handleScrollTopChange = useCallback((top: number) => { setListScrolled(top > 0); setBackToTopVisible(top > BACK_TO_TOP_THRESHOLD_PX) }, [])
  const scrollToTop = useCallback(() => listRef.current?.scrollToTop(), [])
  const latestChapterPath = latestChapter?.path ?? null
  const locateLatestChapter = useCallback(() => { if (latestChapterPath) locateChapter(latestChapterPath) }, [latestChapterPath, locateChapter])
  const toggleHeaderPinned = useCallback(() => setHeaderPinned((p) => !p), [])
  const chapterCountLabel = useCallback((count: number) => t(structure === 'sections' ? 'bookStructure.sectionCount' : 'common.chapters', { count }), [structure, t])

  const bookSettingsFrame = (
    <div data-testid="book-settings-header-frame" className={`shrink-0 border-b bg-[var(--nova-surface)] p-2 ${headerPinned && listScrolled ? 'border-[var(--nova-border)]' : 'border-transparent'}`}>
      <BookSettingsShortcuts
        projectId={projectId} tree={tree} outline={outline} ideas={ideas} chapterPlans={chapterPlans}
        selectedFile={selectedFile} loreTabActive={loreTabActive} headerPinned={headerPinned}
        onSelectFile={handleSelectFile}
        onOpenLoreTab={props.onOpenLoreTab ? () => propsRef.current.onOpenLoreTab?.() : undefined}
        latestChapterAvailable={Boolean(latestChapterPath)} backToTopAvailable={backToTopVisible}
        onLocateLatestChapter={locateLatestChapter} onBackToTop={scrollToTop} onToggleHeaderPinned={toggleHeaderPinned}
        handlers={rowHandlers}
        onRequestCreate={props.onRequestBookSettingCreate ? (item) => propsRef.current.onRequestBookSettingCreate?.(item) : undefined}
      />
    </div>
  )

  const defaultVolumePath = (selectedFile && chapterVolumeByPath.get(selectedFile)) || latestChapter?.volume_path || 'chapters'
  const header = (
    <>
      {!headerPinned ? bookSettingsFrame : null}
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
                  <div className="px-1 text-[11px] font-medium text-[var(--nova-text-faint)]">{t('planning.currentChapterPlan')}</div>
                  <PlanningListItem document={latestChapterPlan} selected={selectedFile === latestChapterPlan.path} onSelectFile={handleSelectFile} handlers={rowHandlers} />
                </div>
              ) : null}
              {historicalPlans.length > 0 ? (
                <>
                  <button
                    type="button"
                    className="nova-nav-item flex w-full items-center gap-2 rounded-[var(--nova-radius)] px-2 py-1.5 text-left text-[11px] text-[var(--nova-text-muted)]"
                    aria-label={`${t('planning.chapterPlanHistory')} ${t('planning.chapterPlanCount', { count: historicalPlans.length })}`}
                    aria-expanded={planHistoryOpen}
                    onClick={() => setPlanHistoryOpen((open) => !open)}
                  >
                    {planHistoryOpen ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                    <span className="min-w-0 flex-1 truncate">{t('planning.chapterPlanHistory')}</span>
                    <span className="shrink-0 text-[var(--nova-text-faint)]">{t('planning.chapterPlanCount', { count: historicalPlans.length })}</span>
                  </button>
                  {planHistoryOpen ? (
                    <div className="space-y-1 pl-4">
                      {historicalPlans.map((plan) => (
                        <PlanningListItem key={plan.path} document={plan} selected={selectedFile === plan.path} onSelectFile={handleSelectFile} handlers={rowHandlers} />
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
                {containers.length > 0 ? (
                  <TooltipIconButton label={t(allCollapsed ? 'common.expandAll' : 'common.collapseAll')} tooltipSide="bottom" className="shrink-0" onClick={toggleAllVolumes}>
                    {allCollapsed ? <ChevronsUpDown className="h-3.5 w-3.5" /> : <ChevronsDownUp className="h-3.5 w-3.5" />}
                  </TooltipIconButton>
                ) : null}
                {canCreateOrInsert ? <ManuscriptCreateMenu structure={structure} onSelect={setCreateRequest} /> : null}
                {projectId && (hasExport || onRenumberChapters || onChangeStructure) ? (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild><TooltipIconButton label={t('bookStructure.actions')} tooltipSide="bottom"><Ellipsis /></TooltipIconButton></DropdownMenuTrigger>
                    <DropdownMenuContent align="end" className="nova-file-tree-menu-surface nova-file-tree-menu-radix">
                      <DropdownMenuGroup>
                        {hasExport ? <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => propsRef.current.onExportTxt?.()}><Download />{t('home.exportTxt')}</DropdownMenuItem> : null}
                        {onRenumberChapters ? <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onRenumberChapters}><ListOrdered />{t('bookStructure.renumber')}</DropdownMenuItem> : null}
                        {onChangeStructure ? <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onChangeStructure}><ListTree />{t('bookStructure.change')}</DropdownMenuItem> : null}
                      </DropdownMenuGroup>
                    </DropdownMenuContent>
                  </DropdownMenu>
                ) : null}
              </div>
            </div>
            {volumes.length === 0 ? (
              <div className="rounded border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2 text-[11px] text-[var(--nova-text-faint)]">
                {t('planning.noChapters')}
              </div>
            ) : null}
          </section>
        </div>
      </div>
    </>
  )

  return (
    <div className="flex h-full min-h-0 flex-col">
      {headerPinned ? bookSettingsFrame : null}
      <ChapterOutlineList
        ref={listRef}
        header={header}
        navigationLabel={t('planning.outlineNavigation')}
        volumes={volumes}
        collapsedVolumes={collapsedVolumes}
        selectedFile={selectedFile}
        chapterCountLabel={chapterCountLabel}
        onToggleVolume={toggleVolume}
        onScrollTopChange={handleScrollTopChange}
        onSelectFile={handleSelectFile}
        onSetChapterConfirmed={handleSetConfirmed}
        handlers={rowHandlers}
        isSectionsStructure={structure === 'sections'}
        fileOperations={fileOperations}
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
          onCreateItem={props.onCreateItem ? (path, type) => propsRef.current.onCreateItem!(path, type) : undefined}
          onInsertItem={props.onInsertManuscriptItem ? (input) => propsRef.current.onInsertManuscriptItem!(input) : undefined}
          onCreated={handleCreated}
        />
      ) : null}
    </div>
  )
}

const PlanningListItem = memo(function PlanningListItem({ document, selected, onSelectFile, handlers }: {
  document: DocumentPreview; selected: boolean; onSelectFile: (path: string) => void | Promise<void>; handlers: OutlineFileActionHandlers
}) {
  return (
    <OutlineFileActions
      path={document.path}
      onOpenInReference={handlers.onOpenInReference}
      onReferenceFile={handlers.onReferenceFile}
      onRevealFile={handlers.onRevealFile}
      onRenameItem={handlers.onRenameItem}
      onDeleteItem={handlers.onDeleteItem}
    >
      <button
        type="button"
        className={`nova-nav-item w-full border px-2 py-1 pr-8 text-left !text-sm !leading-normal ${selected ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)]'}`}
        onClick={(event) => {
          if (event.altKey && handlers.onOpenInReference) { event.preventDefault(); handlers.onOpenInReference(document.path); return }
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

function groupChaptersByVolume(chapters: ChapterSummary[], t: (key: string) => string, nodes?: ManuscriptNode[], structure?: ChapterStructure): ChapterOutlineVolume[] {
  if (nodes) {
    if (nodes.length === 0) return []
    const byPath = new Map(chapters.map((chapter) => [chapter.path, chapter]))
    const build = (node: ManuscriptNode, depth: number, parents: string[]): ChapterOutlineVolume => {
      const children = (node.children || []).filter((child) => child.directory).map((child) => build(child, depth + 1, [...parents, node.title]))
      const directChapters = (node.children || []).flatMap((child) => (byPath.has(child.path) ? [byPath.get(child.path)!] : []))
      return { key: node.path, label: node.title, index: node.index, depth, children, directChapters, order: node.children?.map((c) => c.path), chapters: [...directChapters, ...children.flatMap((c) => c.chapters)], breadcrumb: [...parents, node.title].join(' / ') }
    }
    if (structure === 'chapters' && nodes.every((node) => !node.directory)) return [{ key: 'chapters', label: '', chapters, hidden: true }]
    return nodes.flatMap((node) => (node.directory ? [build(node, 0, [])] : byPath.has(node.path) ? [{ key: node.path, label: '', chapters: [byPath.get(node.path)!], hidden: true }] : []))
  }
  const map = new Map<string, ChapterOutlineVolume>()
  for (const chapter of chapters) {
    const key = chapter.volume_path || chapter.volume || 'chapters'
    const existing = map.get(key)
    if (existing) existing.chapters.push(chapter)
    else map.set(key, { key, label: chapter.volume || t('planning.unvolumed'), chapters: [chapter] })
  }
  return Array.from(map.values())
}

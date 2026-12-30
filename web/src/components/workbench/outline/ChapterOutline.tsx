import { memo, useCallback, useEffect, useMemo, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { BookOpen, CheckCircle2, ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, Circle, Download, Ellipsis, FilePlus2, FileText, FolderPlus, ListOrdered, ListTree, Loader2, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Virtuoso, type Components, type VirtuosoHandle } from 'react-virtuoso'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { BookSettingsShortcuts } from '@/components/workbench/BookSettingsShortcuts'
import { flattenFileTree, formatNumber } from '@/components/workbench/workbench-utils'
import { fetchProjectSettings } from '@/features/settings/api'
import type { FileNode } from '@/hooks/useWorkspace'
import type { ChapterStructure, ChapterSummary, DocumentPreview, InsertPosition, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptNode, ManuscriptPathRename } from '@/lib/api'
import { ChapterBulkConfirmButton } from './ChapterBulkConfirmButton'
import { OutlineFileActions, type OutlineFileActionHandlers, type OutlineFileMenuOperations } from './OutlineFileActions'
import { allocateChapterPath, allocateVolumePath, InvalidManuscriptFormatError, remapManuscriptPath } from './manuscript-paths'
import '@/components/file-tree/FileTreeMenu.css'

export interface OutlineRevealRequest { path: string; nonce: number }
export interface ChapterOutlineProps {
  projectId: string; workspace?: string; tree: FileNode[]; chapters: ChapterSummary[]; structure?: ChapterStructure
  manuscript?: ManuscriptNode[]; ideas?: DocumentPreview; outline?: DocumentPreview; chapterPlans: DocumentPreview[]
  selectedFile: string | null; loreTabActive?: boolean; revealRequest?: OutlineRevealRequest | null
  onSelectFile: (path: string) => void | Promise<void>; onOpenLoreTab?: () => void | Promise<boolean | void>
  onOpenInReference?: (path: string) => void; onReferenceFile?: (path: string) => void
  onRevealFile?: (path: string) => void | Promise<void>; onRenameItem?: (path: string, newName: string) => Promise<void>
  onDeleteItem?: (path: string) => Promise<void>; onDeleteManuscriptItem?: (path: string, renumber: boolean) => Promise<ManuscriptMutationResult | void>
  onCopyItem?: (from: string, to: string) => Promise<void>; onCreateItem?: (path: string, type: 'file' | 'dir') => Promise<void>
  onInsertManuscriptItem?: (input: ManuscriptInsertInput) => Promise<ManuscriptMutationResult>
  onRenumberChapters?: () => void; onExportTxt?: (initialTargetPath?: string) => void
  manuscriptRenames?: { renames: readonly ManuscriptPathRename[]; nonce: number } | null
  onChangeStructure?: () => void; onRequestBookSettingCreate?: (item: { path: string; title: string }) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onSetChaptersConfirmed?: (paths: string[], confirmed: boolean) => void | Promise<void>
}
interface OutlineVolume {
  index?: number; key: string; label: string; chapters: ChapterSummary[]; children?: OutlineVolume[]
  directChapters?: ChapterSummary[]; depth?: number; hidden?: boolean; order?: string[]; breadcrumb?: string
}
interface ManuscriptCreateRequest { kind: 'chapter' | 'volume' | 'section'; parentPath?: string; anchorPath?: string; anchorTitle?: string; position?: InsertPosition }
type OutlineRow = { kind: 'volume'; key: string; volume: OutlineVolume; expanded: boolean } | { kind: 'chapter'; depth: number; key: string; chapter: ChapterSummary }
interface OutlineListContext {
  header: ReactNode; selectedFile: string | null; chapterCountLabel: (count: number) => string; onToggleVolume: (key: string) => void
  onSelectFile: (path: string) => void; onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onSetChaptersConfirmed?: (paths: string[], confirmed: boolean) => void | Promise<void>
  handlers: OutlineFileActionHandlers; isSectionsStructure: boolean; fileOperations: OutlineFileMenuOperations
}

const PINNED_KEY = 'nova.outline.book-settings-header-pinned'
const OUTLINE_COMPONENTS: Components<OutlineRow, OutlineListContext> = { Header: ({ context }) => <>{context.header}</>, Footer: () => <div className="h-2" aria-hidden="true" /> }
const CREATE_TITLES: Record<ManuscriptCreateRequest['kind'], string> = { section: 'bookStructure.section', volume: 'planning.create.volume', chapter: 'planning.create.chapter' }
const parentDir = (path: string) => path.slice(0, path.lastIndexOf('/'))

/** Writing outline with a pinnable book-settings frame and windowed chapter navigation. */
export const ChapterOutline = memo(function ChapterOutline(props: ChapterOutlineProps) {
  const { projectId, workspace, tree, chapters, structure = 'volumes', manuscript, ideas, outline, chapterPlans, selectedFile, loreTabActive, revealRequest, manuscriptRenames, onRenumberChapters, onChangeStructure, onSetChaptersConfirmed } = props
  const { t } = useTranslation()
  const [headerPinned, setHeaderPinned] = useState(() => { try { return typeof window === 'undefined' || window.localStorage.getItem(PINNED_KEY) !== 'false' } catch { return true } })
  const [collapsedVolumes, setCollapsedVolumes] = useState<Set<string>>(() => new Set())
  const [planHistoryOpen, setPlanHistoryOpen] = useState(false)
  const [createRequest, setCreateRequest] = useState<ManuscriptCreateRequest | null>(null)
  const [listScrolled, setListScrolled] = useState(false)
  const [backToTopVisible, setBackToTopVisible] = useState(false)
  const virtuosoRef = useRef<VirtuosoHandle>(null)
  const scrollerRef = useRef<HTMLElement | null>(null)
  const panelSelectionRef = useRef(false)
  const lastAutoLocatedRef = useRef<string | null>(null)
  const locateFrameRef = useRef<number | null>(null)

  const remapCollapsed = useCallback((renames: readonly ManuscriptPathRename[], deletedPath?: string) => {
    if (!renames.length) return
    setCollapsedVolumes((prev) => {
      if (prev.size === 0) return prev
      const next = new Set<string>()
      for (const key of prev) if (!deletedPath || (key !== deletedPath && !key.startsWith(`${deletedPath}/`))) next.add(remapManuscriptPath(key, renames))
      return next
    })
  }, [])
  useEffect(() => { if (manuscriptRenames?.renames.length) remapCollapsed(manuscriptRenames.renames) }, [manuscriptRenames, remapCollapsed])
  useEffect(() => { try { window.localStorage.setItem(PINNED_KEY, String(headerPinned)) } catch { /* ignore */ } }, [headerPinned])

  const volumes = useMemo(() => groupChaptersByVolume(chapters, t, manuscript, structure), [chapters, t, manuscript, structure])
  const containers = useMemo(() => {
    const all: OutlineVolume[] = []
    const visit = (groups: OutlineVolume[]) => { for (const g of groups) { if (!g.hidden && g.key !== 'chapters') all.push(g); visit(g.children || []) } }
    visit(volumes)
    return all
  }, [volumes])
  const rows = useMemo(() => flattenVisibleRows(volumes, collapsedVolumes), [collapsedVolumes, volumes])
  const rowIndexRef = useRef<Map<string, number>>(new Map())
  rowIndexRef.current = useMemo(() => new Map(rows.flatMap((row, i) => (row.kind === 'chapter' ? [[row.chapter.path, i]] : []))), [rows])

  const latestChapterPlan = chapterPlans.at(-1)
  const historicalPlans = useMemo(() => chapterPlans.slice(0, -1), [chapterPlans])
  const latestChapter = chapters.at(-1)
  useEffect(() => { if (selectedFile && historicalPlans.some((p) => p.path === selectedFile)) setPlanHistoryOpen(true) }, [historicalPlans, selectedFile])

  const chapterVolumeByPath = useMemo(() => new Map(volumes.flatMap((v) => v.chapters.map((ch) => [ch.path, parentDir(ch.path)] as const))), [volumes])
  const titleByPath = useMemo(() => new Map([...chapters.map((ch) => [ch.path, ch.display_title] as const), ...containers.map((c) => [c.key, c.label] as const)]), [chapters, containers])
  const existingPaths = useMemo(() => flattenFileTree(tree), [tree])
  const existingPathsRef = useRef(existingPaths); existingPathsRef.current = existingPaths
  const canCreateOrInsert = Boolean(props.onCreateItem || props.onInsertManuscriptItem)

  const baseHandlers = useMemo<OutlineFileActionHandlers>(() => ({
    onOpenInReference: props.onOpenInReference, onReferenceFile: props.onReferenceFile, onRevealFile: props.onRevealFile, onRenameItem: props.onRenameItem, onDeleteItem: props.onDeleteItem,
  }), [props.onDeleteItem, props.onOpenInReference, props.onReferenceFile, props.onRenameItem, props.onRevealFile])
  const openInsert = useCallback((anchorPath: string, position: 'before' | 'after') =>
    setCreateRequest({ kind: structure === 'sections' && anchorPath.split('/').length === 4 ? 'section' : 'chapter', anchorPath, anchorTitle: titleByPath.get(anchorPath) || '', position }),
  [structure, titleByPath])
  const rowHandlers = useMemo<OutlineFileActionHandlers>(() => ({
    ...baseHandlers,
    onDeleteWithRenumber: props.onDeleteManuscriptItem ? async (path, renumber) => { const res = await props.onDeleteManuscriptItem!(path, renumber); if (res?.renames?.length) remapCollapsed(res.renames, path) } : undefined,
    onCreateChapter: canCreateOrInsert ? (volumePath) => setCreateRequest({ kind: structure === 'sections' && volumePath.split('/').length === 3 ? 'section' : 'chapter', parentPath: volumePath }) : undefined,
    onInsertBefore: props.onInsertManuscriptItem ? (anchor) => openInsert(anchor, 'before') : undefined,
    onInsertAfter: props.onInsertManuscriptItem ? (anchor) => openInsert(anchor, 'after') : undefined,
    onExportTxt: props.onExportTxt,
  }), [baseHandlers, canCreateOrInsert, openInsert, props.onDeleteManuscriptItem, props.onExportTxt, props.onInsertManuscriptItem, remapCollapsed, structure])
  const fileOperations = useMemo<OutlineFileMenuOperations>(() => ({
    projectId, workspace, getExistingPaths: () => existingPathsRef.current, onCopyItem: props.onCopyItem,
  }), [projectId, props.onCopyItem, workspace])
  const onSelectFileProp = props.onSelectFile
  const handleSelectFile = useCallback((path: string) => { panelSelectionRef.current = true; void onSelectFileProp(path) }, [onSelectFileProp])

  const locateChapter = useCallback((path: string) => {
    const volumeKey = chapterVolumeByPath.get(path)
    if (!volumeKey) return
    setCollapsedVolumes((prev) => new Set([...prev].filter((key) => key !== volumeKey && !volumeKey.startsWith(`${key}/`))))
    if (locateFrameRef.current !== null) cancelAnimationFrame(locateFrameRef.current)
    locateFrameRef.current = requestAnimationFrame(() => {
      locateFrameRef.current = requestAnimationFrame(() => {
        locateFrameRef.current = null
        const visible = Array.from(scrollerRef.current?.querySelectorAll<HTMLElement>('[data-chapter-path]') ?? []).find((el) => el.dataset.chapterPath === path)
        if (visible) { visible.scrollIntoView({ block: 'center', behavior: 'auto' }); return }
        const index = rowIndexRef.current.get(path)
        if (index !== undefined) virtuosoRef.current?.scrollToIndex({ index, align: 'center', behavior: 'auto' })
      })
    })
  }, [chapterVolumeByPath])
  useEffect(() => () => { if (locateFrameRef.current !== null) cancelAnimationFrame(locateFrameRef.current) }, [])

  useEffect(() => {
    const fromPanel = panelSelectionRef.current
    panelSelectionRef.current = false
    if (!selectedFile || !chapters.length || !chapterVolumeByPath.has(selectedFile) || revealRequest?.path === selectedFile) return
    if (fromPanel || lastAutoLocatedRef.current === selectedFile) { lastAutoLocatedRef.current = selectedFile; return }
    lastAutoLocatedRef.current = selectedFile
    locateChapter(selectedFile)
  }, [chapterVolumeByPath, chapters.length, locateChapter, revealRequest?.path, selectedFile])
  useEffect(() => { if (revealRequest?.path) locateChapter(revealRequest.path) }, [locateChapter, revealRequest?.nonce, revealRequest?.path])

  const allCollapsed = containers.length > 0 && containers.every((v) => collapsedVolumes.has(v.key))
  const latestChapterPath = latestChapter?.path ?? null
  const renderPlanItem = (doc: DocumentPreview) => {
    const selected = selectedFile === doc.path
    return (
      <OutlineFileActions key={doc.path} path={doc.path} {...baseHandlers}>
        <button type="button" className={`nova-nav-item w-full border px-2 py-1 pr-8 text-left !text-sm !leading-normal ${selected ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)]'}`} onClick={(e) => { if (e.altKey && baseHandlers.onOpenInReference) { e.preventDefault(); baseHandlers.onOpenInReference(doc.path); return } handleSelectFile(doc.path) }}>
          <div className="flex min-w-0 items-center gap-2"><FileText className={`h-3.5 w-3.5 shrink-0 ${selected ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} /><span className="min-w-0 flex-1 truncate font-medium">{doc.title}</span></div>
        </button>
      </OutlineFileActions>
    )
  }

  const bookSettingsFrame = (
    <div data-testid="book-settings-header-frame" className={`shrink-0 border-b bg-[var(--nova-surface)] p-2 ${headerPinned && listScrolled ? 'border-[var(--nova-border)]' : 'border-transparent'}`}>
      <BookSettingsShortcuts
        projectId={projectId} tree={tree} outline={outline} ideas={ideas} chapterPlans={chapterPlans} selectedFile={selectedFile} loreTabActive={loreTabActive} headerPinned={headerPinned}
        onSelectFile={handleSelectFile} onOpenLoreTab={props.onOpenLoreTab} latestChapterAvailable={Boolean(latestChapterPath)} backToTopAvailable={backToTopVisible}
        onLocateLatestChapter={() => { if (latestChapterPath) locateChapter(latestChapterPath) }} onBackToTop={() => scrollerRef.current?.scrollTo({ top: 0, behavior: 'auto' })}
        onToggleHeaderPinned={() => setHeaderPinned((p) => !p)} handlers={baseHandlers} onRequestCreate={props.onRequestBookSettingCreate}
      />
    </div>
  )

  const header = (
    <>
      {!headerPinned && bookSettingsFrame}
      <div className="space-y-3 p-2">
        {chapterPlans.length === 0 ? (
          <section className="flex items-center justify-between gap-2 px-1 py-1 text-[11px] font-medium text-[var(--nova-text-faint)]"><span>{t('planning.chapterPlans')}</span><span>{t('planning.chapterPlansEmpty')}</span></section>
        ) : (
          <section className="space-y-1">
            {latestChapterPlan && <div className="space-y-1"><div className="px-1 text-[11px] font-medium text-[var(--nova-text-faint)]">{t('planning.currentChapterPlan')}</div>{renderPlanItem(latestChapterPlan)}</div>}
            {historicalPlans.length > 0 && (
              <>
                <button type="button" aria-expanded={planHistoryOpen} onClick={() => setPlanHistoryOpen((o) => !o)} aria-label={`${t('planning.chapterPlanHistory')} ${t('planning.chapterPlanCount', { count: historicalPlans.length })}`} className="nova-nav-item flex w-full items-center gap-2 rounded-[var(--nova-radius)] px-2 py-1.5 text-left text-[11px] text-[var(--nova-text-muted)]">
                  {planHistoryOpen ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                  <span className="min-w-0 flex-1 truncate">{t('planning.chapterPlanHistory')}</span>
                  <span className="shrink-0 text-[var(--nova-text-faint)]">{t('planning.chapterPlanCount', { count: historicalPlans.length })}</span>
                </button>
                {planHistoryOpen && <div className="space-y-1 pl-4">{historicalPlans.map(renderPlanItem)}</div>}
              </>
            )}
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
                  onSetChaptersConfirmed={onSetChaptersConfirmed}
                  className="mr-0.5"
                />
              ) : null}
              {containers.length > 0 && (
                <TooltipIconButton label={t(allCollapsed ? 'common.expandAll' : 'common.collapseAll')} tooltipSide="bottom" className="shrink-0" onClick={() => setCollapsedVolumes((prev) => (containers.every((v) => prev.has(v.key)) ? new Set() : new Set(containers.map((v) => v.key))))}>
                  {allCollapsed ? <ChevronsUpDown className="h-3.5 w-3.5" /> : <ChevronsDownUp className="h-3.5 w-3.5" />}
                </TooltipIconButton>
              )}
              {canCreateOrInsert && (
                <DropdownMenu>
                  <DropdownMenuTrigger asChild><Button type="button" variant="ghost" size="icon-xs" aria-label={t('planning.create.openMenu')}><Plus /></Button></DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="nova-file-tree-menu-surface nova-file-tree-menu-radix"><DropdownMenuGroup>
                    {structure !== 'chapters' && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => setCreateRequest({ kind: 'volume' })}><FolderPlus />{t('planning.create.volume')}</DropdownMenuItem>}
                    <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => setCreateRequest({ kind: 'chapter' })}><FilePlus2 />{t('planning.create.chapter')}</DropdownMenuItem>
                    {structure === 'sections' && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => setCreateRequest({ kind: 'section' })}><FilePlus2 />{t('bookStructure.section')}</DropdownMenuItem>}
                  </DropdownMenuGroup></DropdownMenuContent>
                </DropdownMenu>
              )}
              {projectId && (props.onExportTxt || onRenumberChapters || onChangeStructure) && (
                <DropdownMenu>
                  <DropdownMenuTrigger asChild><TooltipIconButton label={t('bookStructure.actions')} tooltipSide="bottom"><Ellipsis /></TooltipIconButton></DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="nova-file-tree-menu-surface nova-file-tree-menu-radix"><DropdownMenuGroup>
                    {props.onExportTxt && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => props.onExportTxt?.()}><Download />{t('home.exportTxt')}</DropdownMenuItem>}
                    {onRenumberChapters && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onRenumberChapters}><ListOrdered />{t('bookStructure.renumber')}</DropdownMenuItem>}
                    {onChangeStructure && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={onChangeStructure}><ListTree />{t('bookStructure.change')}</DropdownMenuItem>}
                  </DropdownMenuGroup></DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          </div>
          {volumes.length === 0 && <div className="rounded border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2 text-[11px] text-[var(--nova-text-faint)]">{t('planning.noChapters')}</div>}
        </section>
      </div>
    </>
  )

  const chapterCountLabel = useCallback((count: number) => t(structure === 'sections' ? 'bookStructure.sectionCount' : 'common.chapters', { count }), [structure, t])
  const handleToggleVolume = useCallback((key: string) => setCollapsedVolumes((prev) => { const next = new Set(prev); if (next.has(key)) next.delete(key); else next.add(key); return next }), [])
  const handleSetChaptersConfirmed = useCallback((paths: string[], confirmed: boolean) => {
    return props.onSetChaptersConfirmed?.(paths, confirmed) ?? Promise.resolve()
  }, [props.onSetChaptersConfirmed])
  const listContext = useMemo<OutlineListContext>(() => ({
    header, selectedFile, chapterCountLabel, onToggleVolume: handleToggleVolume,
    onSelectFile: handleSelectFile, onSetChapterConfirmed: props.onSetChapterConfirmed,
    onSetChaptersConfirmed: onSetChaptersConfirmed ? handleSetChaptersConfirmed : undefined,
    handlers: rowHandlers, isSectionsStructure: structure === 'sections', fileOperations,
  }), [chapterCountLabel, fileOperations, handleSelectFile, handleSetChaptersConfirmed, handleToggleVolume, header, onSetChaptersConfirmed, props.onSetChapterConfirmed, rowHandlers, selectedFile, structure])

  return (
    <div className="flex h-full min-h-0 flex-col">
      {headerPinned && bookSettingsFrame}
      <Virtuoso
        ref={virtuosoRef} scrollerRef={(el) => { scrollerRef.current = el instanceof HTMLElement ? el : null }}
        data={rows} context={listContext} components={OUTLINE_COMPONENTS} computeItemKey={(_i, r) => r.key} itemContent={renderOutlineRow}
        initialItemCount={Math.min(rows.length, 24)} overscan={{ main: 240, reverse: 120 }} increaseViewportBy={{ top: 160, bottom: 320 }}
        onScroll={(e) => { const top = e.currentTarget.scrollTop; setListScrolled(top > 0); setBackToTopVisible(top > 320) }}
        role="navigation" aria-label={t('planning.outlineNavigation')} className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden [overflow-anchor:none]"
      />
      {canCreateOrInsert && (
        <ManuscriptCreateDialog
          projectId={projectId} request={createRequest} chapters={chapters} structure={structure} containers={containers}
          defaultParentPath={(selectedFile && chapterVolumeByPath.get(selectedFile)) || latestChapter?.volume_path || 'chapters'}
          onOpenChange={(open) => { if (!open) setCreateRequest(null) }} onCreateItem={props.onCreateItem} onInsertItem={props.onInsertManuscriptItem}
          onCreated={(path, type, result) => {
            if (result?.renames?.length) remapCollapsed(result.renames)
            if (type === 'dir') { setCollapsedVolumes((prev) => new Set([...prev].filter((parent) => !path.startsWith(parent)))); return }
            panelSelectionRef.current = false; lastAutoLocatedRef.current = null
            return props.onSelectFile(path)
          }}
        />
      )}
    </div>
  )
})

function renderOutlineRow(_index: number, row: OutlineRow, ctx: OutlineListContext) {
  if (row.kind === 'volume') {
    const { volume, expanded } = row
    const countLabel = ctx.chapterCountLabel(volume.chapters.length)
    const isChapterDir = ctx.isSectionsStructure && volume.depth === 1
    return (
      <div className="pb-1 pr-2 pt-1.5" style={{ paddingLeft: 8 + (volume.depth || 0) * 16 }}>
        <OutlineFileActions
          path={volume.key} onCreateChapter={ctx.handlers.onCreateChapter} createChapterLabel={volume.depth === 1 ? 'bookStructure.section' : 'planning.create.chapter'}
          onInsertBefore={isChapterDir ? ctx.handlers.onInsertBefore : undefined} insertBeforeLabel="bookStructure.insertChapterBefore"
          onInsertAfter={isChapterDir ? ctx.handlers.onInsertAfter : undefined} insertAfterLabel="bookStructure.insertChapterAfter"
          onExportTxt={ctx.handlers.onExportTxt} onRenameItem={ctx.handlers.onRenameItem} onDeleteItem={ctx.handlers.onDeleteItem}
          onDeleteWithRenumber={ctx.handlers.onDeleteWithRenumber} deleteRenumberLabel={isChapterDir ? 'bookStructure.deleteRenumberChapters' : 'bookStructure.deleteRenumberVolume'}
          fileOperations={ctx.fileOperations}
        >
          <button type="button" aria-label={`${volume.label} ${countLabel}`} aria-expanded={expanded} onClick={() => ctx.onToggleVolume(volume.key)} className="nova-nav-item flex w-full items-center gap-2 border border-transparent bg-[var(--nova-surface)] px-2 py-1.5 pr-16 max-md:pr-24 text-left">
            {expanded ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />}
            <BookOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{volume.label}</span>
            <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{countLabel}</span>
          </button>
          {ctx.onSetChaptersConfirmed ? (
            <ChapterBulkConfirmButton
              chapters={volume.chapters}
              scope="volume"
              onSetChaptersConfirmed={ctx.onSetChaptersConfirmed}
              className="absolute right-8 top-1/2 z-10 -translate-y-1/2 max-md:right-[52px]"
            />
          ) : null}
        </OutlineFileActions>
      </div>
    )
  }
  return (
    <div className="pb-1 pr-2" style={{ paddingLeft: 8 + row.depth * 16 }}>
      <ChapterOutlineItem chapter={row.chapter} active={ctx.selectedFile === row.chapter.path} onSelectFile={ctx.onSelectFile} onSetChapterConfirmed={ctx.onSetChapterConfirmed} handlers={ctx.handlers} isSection={ctx.isSectionsStructure && (row.chapter.ancestors?.length ?? 0) >= 2} fileOperations={ctx.fileOperations} />
    </div>
  )
}

const ChapterOutlineItem = memo(function ChapterOutlineItem({ chapter, active, onSelectFile, onSetChapterConfirmed, handlers, isSection, fileOperations }: {
  chapter: ChapterSummary; active: boolean; onSelectFile: (path: string) => void | Promise<void>
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>; handlers: OutlineFileActionHandlers; isSection: boolean; fileOperations: OutlineFileMenuOperations
}) {
  const { t } = useTranslation()
  const [saving, setSaving] = useState(false)
  const toggleConfirmed = async () => {
    if (saving || chapter.words === 0) return
    setSaving(true)
    try { await onSetChapterConfirmed(chapter.path, !chapter.confirmed) }
    catch (error) { console.error('Failed to update chapter confirmation state', error) }
    finally { setSaving(false) }
  }
  const ConfirmIcon = saving ? Loader2 : chapter.confirmed ? CheckCircle2 : Circle
  const toggleTitle = saving ? t('common.loading') : chapter.confirmed ? t('planning.markDraft') : t((chapter.ancestors?.length ?? 0) >= 2 ? 'bookStructure.confirmSection' : 'planning.confirmChapter')

  return (
    <OutlineFileActions
      path={chapter.path} triggerPlacement="top" {...handlers} onCreateChapter={undefined} fileOperations={fileOperations}
      deleteRenumberLabel={isSection ? 'bookStructure.deleteRenumberSections' : 'bookStructure.deleteRenumberChapters'}
      insertBeforeLabel={isSection ? 'bookStructure.insertSectionBefore' : 'bookStructure.insertChapterBefore'}
      insertAfterLabel={isSection ? 'bookStructure.insertSectionAfter' : 'bookStructure.insertChapterAfter'}
    >
      <div className={`nova-nav-item relative w-full border text-left ${active ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)]'}`} data-chapter-path={chapter.path}>
        <button type="button" className="w-full px-3 py-2 text-left" onClick={(e: MouseEvent<HTMLButtonElement>) => { if (e.altKey && handlers.onOpenInReference) { e.preventDefault(); handlers.onOpenInReference(chapter.path); return } void onSelectFile(chapter.path) }}>
          <div className="flex w-full min-w-0 items-center gap-2 pr-14 max-md:pr-24 text-left">
            <BookOpen className={`h-3.5 w-3.5 shrink-0 ${active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
            <span className="min-w-0 flex-1 truncate text-xs font-medium">{chapter.display_title}</span>
          </div>
          <div className="mt-1 flex min-w-0 items-center justify-between gap-2 max-md:pr-24 text-[11px] text-[var(--nova-text-faint)]">
            <span className="min-w-0 truncate">{t('common.words', { count: formatNumber(chapter.words) })}</span>
            <span className="shrink-0 whitespace-nowrap rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">{t(chapter.words === 0 ? 'bookStructure.status.empty' : chapter.confirmed ? 'bookStructure.status.confirmed' : 'bookStructure.status.draft')}</span>
          </div>
        </button>
        <button type="button" disabled={chapter.words === 0} aria-label={toggleTitle} aria-busy={saving} aria-disabled={saving || chapter.words === 0} onClick={() => void toggleConfirmed()} className={`absolute right-8 top-1 max-md:right-[52px] inline-flex h-6 w-6 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-faint)] hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-ring)] ${saving ? 'opacity-70' : ''}`}>
          <ConfirmIcon className={`h-3.5 w-3.5 ${saving ? 'animate-spin' : ''}`} />
        </button>
      </div>
    </OutlineFileActions>
  )
})

function ManuscriptCreateDialog({ projectId, structure, request, chapters, containers, defaultParentPath, onOpenChange, onCreateItem, onInsertItem, onCreated }: {
  projectId: string; structure: ChapterStructure; request: ManuscriptCreateRequest | null; chapters: ChapterSummary[]; containers: OutlineVolume[]; defaultParentPath: string
  onOpenChange: (open: boolean) => void; onCreateItem?: (path: string, type: 'file' | 'dir') => Promise<void>
  onInsertItem?: (input: ManuscriptInsertInput) => Promise<ManuscriptMutationResult>; onCreated: (path: string, type: 'file' | 'dir', result?: ManuscriptMutationResult) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [title, setTitle] = useState('')
  const [parentPath, setParentPath] = useState('')
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const kind = request?.kind || 'chapter', position: InsertPosition = request?.position || 'append'
  const isAnchored = Boolean(request?.anchorPath && (position === 'before' || position === 'after'))
  const root = kind === 'volume' || (kind === 'chapter' && structure === 'chapters') || isAnchored
  const bySegments = (n: number) => containers.filter((item) => item.key.split('/').length === n)
  const parents = bySegments(kind === 'section' ? 3 : 2)

  let shiftCount = 0
  if (request && kind !== 'volume' && onInsertItem) {
    const ordered = kind === 'section' ? chapters.filter((ch) => parentDir(ch.path) === parentPath).map((ch) => ch.path)
      : structure === 'sections' ? bySegments(3).map((i) => i.key) : chapters.map((ch) => ch.path)
    if (isAnchored && request.anchorPath) {
      const idx = ordered.indexOf(request.anchorPath)
      if (idx >= 0) shiftCount = Math.max(0, ordered.length - (position === 'before' ? idx : idx + 1))
    } else if (parentPath && kind !== 'section' && structure !== 'chapters') {
      const vols = bySegments(2).map((i) => i.key), idx = vols.indexOf(parentPath)
      if (idx >= 0 && idx < vols.length - 1) { const following = new Set(vols.slice(idx + 1)); shiftCount = ordered.filter((p) => following.has(p.split('/').slice(0, 2).join('/'))).length }
    }
  }

  useEffect(() => {
    if (!request) return
    setTitle(''); setError('')
    setParentPath(isAnchored ? (request.anchorPath ? parentDir(request.anchorPath) : '')
      : root ? 'chapters' : request.parentPath || parents.find((i) => defaultParentPath === i.key || defaultParentPath.startsWith(`${i.key}/`))?.key || parents[0]?.key || '')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [request])

  const submit = async () => {
    if (!title.trim() || !parentPath || submitting) return
    setSubmitting(true); setError('')
    try {
      const type = kind === 'volume' || (kind === 'chapter' && structure === 'sections') ? 'dir' : 'file'
      if (kind !== 'volume' && onInsertItem) {
        const result = await onInsertItem({ kind, title: title.trim(), parent_path: isAnchored ? undefined : parentPath, anchor_path: isAnchored ? request?.anchorPath : undefined, position })
        onOpenChange(false)
        if (result.created_path) await onCreated(result.created_path, type, result)
        return
      }
      if (!onCreateItem) return
      const settings = await fetchProjectSettings(projectId)
      const path = kind === 'volume'
        ? allocateVolumePath({ volumePaths: bySegments(2).map((i) => i.key), title, format: settings.effective.volume_dir_format })
        : allocateChapterPath({
          chapters: kind === 'section' ? chapters.filter((ch) => parentDir(ch.path) === parentPath)
            : structure === 'sections' ? bySegments(3).flatMap((i) => ['md', 'txt'].map((ext) => ({ path: `${i.key}.${ext}`, index: i.index || 0 }))) : chapters,
          title, volumePath: parentPath, format: kind === 'section' ? 's{order:05}-{chapter}-{title}.md' : settings.effective.chapter_filename_format,
          chapterLabel: (order) => t(kind === 'section' ? 'bookStructure.sectionOrdinal' : 'planning.create.chapterOrdinal', { order }),
        }).replace(type === 'dir' ? /\.(md|txt)$/i : /$^/, '')
      await onCreateItem(path, type)
      onOpenChange(false); await onCreated(path, type)
    } catch (cause) {
      console.error('Creating manuscript item failed', { projectId, kind, position, cause })
      setError(cause instanceof InvalidManuscriptFormatError ? t('planning.create.invalidFormat') : cause instanceof Error ? cause.message : String(cause))
    } finally { setSubmitting(false) }
  }

  return (
    <Dialog open={request !== null} onOpenChange={(open) => { if (!submitting) onOpenChange(open) }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t(isAnchored ? `bookStructure.insert${kind === 'section' ? 'Section' : 'Chapter'}${position === 'before' ? 'Before' : 'After'}` : CREATE_TITLES[kind])}</DialogTitle>
          <DialogDescription className={isAnchored && request?.anchorTitle ? 'truncate' : 'sr-only'}>{isAnchored && request?.anchorTitle ? request.anchorTitle : t('bookStructure.manuscript')}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="manuscript-title">{t('bookStructure.itemTitle')}</FieldLabel>
            <Input id="manuscript-title" value={title} autoFocus disabled={submitting} onChange={(e) => setTitle(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void submit() } }} />
          </Field>
          {!root && (
            <Field>
              <FieldLabel>{t('bookStructure.parent')}</FieldLabel>
              <Select value={parentPath} onValueChange={setParentPath} disabled={submitting}>
                <SelectTrigger className="w-full" aria-label={t('bookStructure.parent')}><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>{parents.map((p) => <SelectItem key={p.key} value={p.key}>{p.breadcrumb || p.label}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
              {parents.length === 0 && <p className="text-sm text-muted-foreground">{t('bookStructure.noParent')}</p>}
            </Field>
          )}
          {shiftCount > 0 && <p className="text-xs text-muted-foreground">{t(kind === 'section' ? 'bookStructure.insertShiftSections' : 'bookStructure.insertShiftChapters', { count: shiftCount })}</p>}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={submitting} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
          <Button disabled={!title.trim() || !parentPath || submitting} onClick={() => void submit()}>{t(submitting ? 'common.saving' : isAnchored ? 'bookStructure.insertAction' : 'common.create')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function groupChaptersByVolume(chapters: ChapterSummary[], t: (key: string) => string, nodes?: ManuscriptNode[], structure?: ChapterStructure): OutlineVolume[] {
  if (nodes) {
    if (nodes.length === 0) return []
    const byPath = new Map(chapters.map((c) => [c.path, c]))
    const build = (node: ManuscriptNode, depth: number, parents: string[]): OutlineVolume => {
      const children = (node.children || []).filter((c) => c.directory).map((c) => build(c, depth + 1, [...parents, node.title]))
      const directChapters = (node.children || []).flatMap((c) => (byPath.has(c.path) ? [byPath.get(c.path)!] : []))
      return { key: node.path, label: node.title, index: node.index, depth, children, directChapters, order: node.children?.map((c) => c.path), chapters: [...directChapters, ...children.flatMap((c) => c.chapters)], breadcrumb: [...parents, node.title].join(' / ') }
    }
    if (structure === 'chapters' && nodes.every((n) => !n.directory)) return [{ key: 'chapters', label: '', chapters, hidden: true }]
    return nodes.flatMap((n) => (n.directory ? [build(n, 0, [])] : byPath.has(n.path) ? [{ key: n.path, label: '', chapters: [byPath.get(n.path)!], hidden: true }] : []))
  }
  const map = new Map<string, OutlineVolume>()
  for (const ch of chapters) { const key = ch.volume_path || ch.volume || 'chapters'; const existing = map.get(key); if (existing) existing.chapters.push(ch); else map.set(key, { key, label: ch.volume || t('planning.unvolumed'), chapters: [ch] }) }
  return Array.from(map.values())
}

function flattenVisibleRows(volumes: OutlineVolume[], collapsedVolumes: ReadonlySet<string>) {
  const rows: OutlineRow[] = []
  const visit = (groups: OutlineVolume[]) => {
    for (const v of groups) {
      const expanded = !collapsedVolumes.has(v.key)
      if (!v.hidden) rows.push({ kind: 'volume', key: `volume:${v.key}`, volume: v, expanded })
      if (!expanded && !v.hidden) continue
      const entries = [...(v.children || []).map((g) => ({ path: g.key, group: g })), ...(v.directChapters ?? v.chapters).map((c) => ({ path: c.path, chapter: c }))]
      if (v.order) { const pos = new Map(v.order.map((p, i) => [p, i])); entries.sort((a, b) => (pos.get(a.path) ?? 0) - (pos.get(b.path) ?? 0)) }
      for (const e of entries) if ('group' in e) visit([e.group]); else rows.push({ kind: 'chapter', key: `chapter:${e.chapter.path}`, chapter: e.chapter, depth: v.hidden ? 0 : (v.depth || 0) + 1 })
    }
  }
  visit(volumes)
  return rows
}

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
import { useIsMobile } from '@/hooks/useIsMobile'
import type { FileNode } from '@/hooks/useWorkspace'
import type { ChapterStructure, ChapterSummary, DocumentPreview, InsertPosition, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptNode, ManuscriptPathRename } from '@/lib/api'
import { OutlineFileActions, type OutlineFileActionHandlers, type OutlineFileMenuOperations } from './OutlineFileActions'
import { allocateChapterPath, allocateVolumePath, InvalidManuscriptFormatError } from './manuscript-paths'
import { ancestorVolumeKeys, useOutlineDisclosure } from './outline-disclosure'
import '@/components/file-tree/FileTreeMenu.css'

export interface OutlineRevealRequest { path: string; nonce: number }
export interface ChapterOutlineProps {
  projectId: string; workspace?: string; tree: FileNode[]; chapters: ChapterSummary[]; structure?: ChapterStructure
  manuscript?: ManuscriptNode[]; ideas?: DocumentPreview; outline?: DocumentPreview; chapterPlans: DocumentPreview[]
  selectedFile: string | null; loreTabActive?: boolean; revealRequest?: OutlineRevealRequest | null
  mobileOpenNonce?: number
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
  handlers: OutlineFileActionHandlers; isSectionsStructure: boolean; fileOperations: OutlineFileMenuOperations
  isMobile: boolean; currentVolumeLabel: string; currentVolumeBadge: string
}

const PINNED_KEY = 'nova.outline.book-settings-header-pinned'
const BACK_TO_TOP_THRESHOLD_PX = 320
const LOCATE_RETRY_WINDOW_MS = 500
function currentTimeMs() {
  return typeof performance !== 'undefined' ? performance.now() : Date.now()
}
const OUTLINE_COMPONENTS: Components<OutlineRow, OutlineListContext> = { Header: ({ context }) => <>{context.header}</>, Footer: () => <div className="h-2" aria-hidden="true" /> }
const CREATE_TITLES: Record<ManuscriptCreateRequest['kind'], string> = { section: 'bookStructure.section', volume: 'planning.create.volume', chapter: 'planning.create.chapter' }
const parentDir = (path: string) => path.slice(0, path.lastIndexOf('/'))

/** Writing outline with a pinnable book-settings frame and windowed chapter navigation. */
export const ChapterOutline = memo(function ChapterOutline(props: ChapterOutlineProps) {
  const { projectId, workspace, tree, chapters, structure = 'volumes', manuscript, ideas, outline, chapterPlans, selectedFile, loreTabActive, revealRequest, manuscriptRenames, onRenumberChapters, onChangeStructure } = props
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const [headerPinned, setHeaderPinned] = useState(() => { try { return typeof window === 'undefined' || window.localStorage.getItem(PINNED_KEY) !== 'false' } catch { return true } })
  const [planHistoryOpen, setPlanHistoryOpen] = useState(false)
  const [createRequest, setCreateRequest] = useState<ManuscriptCreateRequest | null>(null)
  const [listScrolled, setListScrolled] = useState(false)
  const [backToTopVisible, setBackToTopVisible] = useState(false)
  const [scrollerElement, setScrollerElement] = useState<HTMLElement | null>(null)
  const virtuosoRef = useRef<VirtuosoHandle>(null)
  const scrollerRef = useRef<HTMLElement | null>(null)
  const readyRef = useRef(false)
  const panelSelectionRef = useRef(false)
  const lastAutoLocatedRef = useRef<string | null>(null)
  const activeLocateRef = useRef<{ signature: string; cancel: () => void } | null>(null)
  const suppressScrollCancelRef = useRef(false)
  const lastMobileOpenNonceRef = useRef<number | null>(null)

  useEffect(() => { try { window.localStorage.setItem(PINNED_KEY, String(headerPinned)) } catch { /* ignore */ } }, [headerPinned])

  const volumes = useMemo(() => groupChaptersByVolume(chapters, t, manuscript, structure), [chapters, t, manuscript, structure])
  const containers = useMemo(() => {
    const all: OutlineVolume[] = []
    const visit = (groups: OutlineVolume[]) => { for (const g of groups) { if (!g.hidden && g.key !== 'chapters') all.push(g); visit(g.children || []) } }
    visit(volumes)
    return all
  }, [volumes])
  const containerKeys = useMemo(() => containers.map((container) => container.key), [containers])
  const disclosure = useOutlineDisclosure({
    projectId,
    workspace,
    mobile: isMobile,
    containerKeys,
    selectedFile,
    manuscriptRenames,
  })
  const collapsedVolumes = disclosure.collapsedVolumes
  const collapsedVolumesRef = useRef<ReadonlySet<string>>(collapsedVolumes)
  collapsedVolumesRef.current = collapsedVolumes
  const containerKeysRef = useRef(containerKeys)
  containerKeysRef.current = containerKeys
  const selectedFileRef = useRef(selectedFile)
  selectedFileRef.current = selectedFile
  const isMobileRef = useRef(isMobile)
  isMobileRef.current = isMobile

  const chapterVolumeByPath = useMemo(() => {
    const result = new Map<string, string>()
    for (const volume of volumes) {
      for (const chapter of volume.chapters) result.set(chapter.path, chapter.path.slice(0, chapter.path.lastIndexOf('/')))
    }
    return result
  }, [volumes])
  const chapterVolumeByPathRef = useRef(chapterVolumeByPath)
  chapterVolumeByPathRef.current = chapterVolumeByPath

  const rows = useMemo(() => flattenVisibleRows(volumes, collapsedVolumes), [collapsedVolumes, volumes])
  const rowIndexRef = useRef<Map<string, number>>(new Map())
  rowIndexRef.current = useMemo(
    () => new Map(rows.flatMap<[string, number]>((row, i) => (row.kind === 'chapter' ? [[row.chapter.path, i]] : []))),
    [rows],
  )
  const rowIndexByVolumeRef = useRef<Map<string, number>>(new Map())
  rowIndexByVolumeRef.current = useMemo(
    () => new Map(rows.flatMap<[string, number]>((row, i) => (row.kind === 'volume' ? [[row.volume.key, i]] : []))),
    [rows],
  )

  // A drawer slide or layout pass can briefly leave the virtualized scroller at zero height.
  // Observe real layout measurements and require two consecutive stable non-zero heights.
  useEffect(() => {
    readyRef.current = false
    if (!scrollerElement) return
    const scroller = scrollerElement
    let frame: number | null = null
    let framesLeft = 90
    let lastHeight = 0
    let stableMeasurements = 0
    const schedule = () => {
      if (readyRef.current || frame !== null || framesLeft <= 0) return
      frame = requestAnimationFrame(measure)
    }
    const measure = () => {
      frame = null
      if (!scroller.isConnected) return
      const height = scroller.clientHeight
      if (height > 0) {
        if (height === lastHeight) stableMeasurements += 1
        else {
          lastHeight = height
          stableMeasurements = 1
        }
        if (stableMeasurements >= 2) {
          readyRef.current = true
          return
        }
      } else {
        lastHeight = 0
        stableMeasurements = 0
        readyRef.current = false
      }
      if (framesLeft > 0) {
        framesLeft -= 1
        schedule()
      }
    }
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(() => {
      const height = scroller.clientHeight
      if (height <= 0) {
        readyRef.current = false
        lastHeight = 0
        stableMeasurements = 0
        framesLeft = 90
      } else if (!readyRef.current) {
        framesLeft = Math.max(framesLeft, 2)
      }
      schedule()
    }) : null
    observer?.observe(scroller)
    schedule()
    return () => {
      if (frame !== null) cancelAnimationFrame(frame)
      observer?.disconnect()
      readyRef.current = false
    }
  }, [scrollerElement])

  const isReady = useCallback(() => {
    const scroller = scrollerRef.current
    return Boolean(readyRef.current && scroller && scroller.isConnected && scroller.clientHeight > 0)
  }, [])

  const scrollToIndexCentered = useCallback((index: number) => {
    if (!isReady()) return false
    const virtuoso = virtuosoRef.current
    if (!virtuoso) return false
    virtuoso.scrollToIndex({ index, align: 'center', behavior: 'auto' })
    return true
  }, [isReady])

  const scrollToMountedElement = useCallback((selector: string, attribute: string, value: string) => {
    if (!isReady()) return false
    const scroller = scrollerRef.current
    if (!scroller) return false
    const element = Array.from(scroller.querySelectorAll<HTMLElement>(selector))
      .find((candidate) => candidate.getAttribute(attribute) === value)
    if (!element) return false
    const scrollerRect = scroller.getBoundingClientRect()
    const elementRect = element.getBoundingClientRect()
    const centeredTop = elementRect.top - scrollerRect.top + scroller.scrollTop - (scroller.clientHeight - elementRect.height) / 2
    scroller.scrollTo({ top: Math.max(0, centeredTop), behavior: 'auto' })
    return true
  }, [isReady])

  const cancelScheduledLocate = useCallback(() => {
    const active = activeLocateRef.current
    if (!active) return
    activeLocateRef.current = null
    active.cancel()
  }, [])

  const locateTarget = useCallback((target: { kind: 'chapter'; path: string } | { kind: 'volume'; key: string }) => {
    const signature = target.kind === 'chapter' ? `chapter:${target.path}` : `volume:${target.key}`
    if (activeLocateRef.current?.signature === signature) return
    cancelScheduledLocate()
    const startedAt = currentTimeMs()
    let frame: number | null = null
    let finished = false
    const cleanup = () => {
      if (frame === null) return
      cancelAnimationFrame(frame)
      frame = null
    }
    const cancel = () => {
      if (finished) return
      finished = true
      cleanup()
    }
    const finish = (located: boolean) => {
      if (finished) return
      finished = true
      cleanup()
      if (activeLocateRef.current?.cancel === cancel) activeLocateRef.current = null
      if (!located) return
      if (target.kind === 'chapter') lastAutoLocatedRef.current = target.path
      else lastAutoLocatedRef.current = null
    }
    const attempt = () => {
      if (finished) return
      frame = null
      if (isReady()) {
        suppressScrollCancelRef.current = true
        let located = false
        try {
          if (target.kind === 'chapter') {
            const index = rowIndexRef.current.get(target.path)
            located = index !== undefined
              ? scrollToIndexCentered(index)
              : scrollToMountedElement('[data-chapter-path]', 'data-chapter-path', target.path)
          } else {
            const index = rowIndexByVolumeRef.current.get(target.key)
            located = index !== undefined
              ? scrollToIndexCentered(index)
              : scrollToMountedElement('[data-outline-volume-key]', 'data-outline-volume-key', target.key)
          }
        } finally {
          suppressScrollCancelRef.current = false
        }
        if (located) {
          finish(true)
          return
        }
      }
      if (currentTimeMs() - startedAt >= LOCATE_RETRY_WINDOW_MS) {
        finish(false)
        return
      }
      frame = requestAnimationFrame(attempt)
    }
    activeLocateRef.current = { signature, cancel }
    attempt()
  }, [cancelScheduledLocate, isReady, scrollToIndexCentered, scrollToMountedElement])

  const locateChapter = useCallback((path: string) => {
    if (!chapterVolumeByPathRef.current.has(path)) return
    const ancestors = ancestorVolumeKeys(containerKeysRef.current, path)
    const expandable: string[] = []
    if (isMobileRef.current) {
      // Respect an explicit user collapse: target the volume header instead of
      // overriding it, and locate the chapter again after the user expands it.
      for (const key of ancestors) {
        if (!collapsedVolumesRef.current.has(key)) continue
        if (disclosure.isExplicitlyCollapsed(key)) {
          disclosure.expandForReveal(expandable)
          locateTarget({ kind: 'volume', key })
          return
        }
        expandable.push(key)
      }
      disclosure.expandForReveal(expandable)
    } else {
      disclosure.expandForReveal(ancestors, { includeExplicit: true })
    }
    locateTarget({ kind: 'chapter', path })
  }, [disclosure.expandForReveal, disclosure.isExplicitlyCollapsed, locateTarget])

  useEffect(() => cancelScheduledLocate, [cancelScheduledLocate])

  const handleScrollTopChange = useCallback((scrollTop: number) => {
    if (activeLocateRef.current && !suppressScrollCancelRef.current && scrollTop > 0) cancelScheduledLocate()
    setListScrolled(scrollTop > 0)
    setBackToTopVisible(scrollTop > BACK_TO_TOP_THRESHOLD_PX)
  }, [cancelScheduledLocate])

  const latestChapterPlan = chapterPlans.at(-1)
  const historicalPlans = useMemo(() => chapterPlans.slice(0, -1), [chapterPlans])
  const latestChapter = chapters.at(-1)
  useEffect(() => { if (selectedFile && historicalPlans.some((p) => p.path === selectedFile)) setPlanHistoryOpen(true) }, [historicalPlans, selectedFile])

  const titleByPath = useMemo(() => new Map([...chapters.map((ch) => [ch.path, ch.display_title] as const), ...containers.map((c) => [c.key, c.label] as const)]), [chapters, containers])
  const existingPaths = useMemo(() => flattenFileTree(tree), [tree])
  const existingPathsRef = useRef(existingPaths); existingPathsRef.current = existingPaths
  const canCreateOrInsert = Boolean(props.onCreateItem || props.onInsertManuscriptItem)

  const handleDeleteWithRenumber = useCallback(async (path: string, renumber: boolean) => {
    const result = await props.onDeleteManuscriptItem?.(path, renumber)
    disclosure.forgetSubtree(path)
    if (result?.renames?.length) disclosure.applyPathRenames(result.renames)
    return result
  }, [disclosure.applyPathRenames, disclosure.forgetSubtree, props.onDeleteManuscriptItem])
  const baseHandlers = useMemo<OutlineFileActionHandlers>(() => ({
    onOpenInReference: props.onOpenInReference, onReferenceFile: props.onReferenceFile, onRevealFile: props.onRevealFile, onRenameItem: props.onRenameItem, onDeleteItem: props.onDeleteItem,
  }), [props.onDeleteItem, props.onOpenInReference, props.onReferenceFile, props.onRenameItem, props.onRevealFile])
  const openInsert = useCallback((anchorPath: string, position: 'before' | 'after') =>
    setCreateRequest({ kind: structure === 'sections' && anchorPath.split('/').length === 4 ? 'section' : 'chapter', anchorPath, anchorTitle: titleByPath.get(anchorPath) || '', position }),
  [structure, titleByPath])
  const rowHandlers = useMemo<OutlineFileActionHandlers>(() => ({
    ...baseHandlers,
    onDeleteWithRenumber: props.onDeleteManuscriptItem ? handleDeleteWithRenumber : undefined,
    onCreateChapter: canCreateOrInsert ? (volumePath) => setCreateRequest({ kind: structure === 'sections' && volumePath.split('/').length === 3 ? 'section' : 'chapter', parentPath: volumePath }) : undefined,
    onInsertBefore: props.onInsertManuscriptItem ? (anchor) => openInsert(anchor, 'before') : undefined,
    onInsertAfter: props.onInsertManuscriptItem ? (anchor) => openInsert(anchor, 'after') : undefined,
    onExportTxt: props.onExportTxt,
  }), [baseHandlers, canCreateOrInsert, handleDeleteWithRenumber, openInsert, props.onDeleteManuscriptItem, props.onExportTxt, props.onInsertManuscriptItem, structure])
  const fileOperations = useMemo<OutlineFileMenuOperations>(() => ({
    projectId, workspace, getExistingPaths: () => existingPathsRef.current, onCopyItem: props.onCopyItem,
  }), [projectId, props.onCopyItem, workspace])
  const onSelectFileProp = props.onSelectFile
  const handleSelectFile = useCallback((path: string) => { panelSelectionRef.current = true; void onSelectFileProp(path) }, [onSelectFileProp])

  const selectedIsChapter = selectedFile !== null && chapterVolumeByPath.has(selectedFile)

  // External chapter selection (editor tab, search, remounted outline) locates the chapter in view.
  useEffect(() => {
    const fromPanel = panelSelectionRef.current
    panelSelectionRef.current = false
    if (!selectedFile || chapters.length === 0 || !selectedIsChapter) {
      cancelScheduledLocate()
      return
    }
    if (revealRequest?.path === selectedFile) return
    if (fromPanel) {
      cancelScheduledLocate()
      lastAutoLocatedRef.current = selectedFile
      return
    }
    if (lastAutoLocatedRef.current === selectedFile) return
    locateChapter(selectedFile)
  }, [cancelScheduledLocate, chapters.length, locateChapter, revealRequest?.path, selectedFile, selectedIsChapter])

  useEffect(() => { if (revealRequest?.path) locateChapter(revealRequest.path) }, [locateChapter, revealRequest?.nonce, revealRequest?.path])

  // Each mobile drawer open requests one fresh locate, even when the chapter was already located.
  useEffect(() => {
    if (!isMobile || props.mobileOpenNonce === undefined) return
    if (lastMobileOpenNonceRef.current === props.mobileOpenNonce) return
    lastMobileOpenNonceRef.current = props.mobileOpenNonce
    if (!selectedFile || !selectedIsChapter) return
    lastAutoLocatedRef.current = null
    locateChapter(selectedFile)
  }, [isMobile, locateChapter, props.mobileOpenNonce, selectedFile, selectedIsChapter])

  // Once a user expands the previously collapsed current volume, bring the chapter back into view.
  useEffect(() => {
    if (!isMobile || !selectedFile || !selectedIsChapter) return
    if (lastAutoLocatedRef.current === selectedFile) return
    const ancestors = ancestorVolumeKeys(containerKeys, selectedFile)
    const blocked = ancestors.some((key) => collapsedVolumes.has(key) && disclosure.isExplicitlyCollapsed(key))
    if (blocked) return
    locateChapter(selectedFile)
  }, [collapsedVolumes, containerKeys, disclosure.isExplicitlyCollapsed, isMobile, locateChapter, selectedFile, selectedIsChapter])

  const handleToggleVolume = useCallback((key: string) => {
    const wasCollapsed = collapsedVolumesRef.current.has(key)
    disclosure.toggleVolume(key)
    const target = selectedFileRef.current
    if (!wasCollapsed && target && (target === key || target.startsWith(`${key}/`))) {
      lastAutoLocatedRef.current = null
    }
  }, [disclosure.toggleVolume])
  const toggleAllVolumes = useCallback(() => {
    const shouldExpand = containers.length > 0 && containers.every((v) => collapsedVolumesRef.current.has(v.key))
    if (!shouldExpand) {
      const target = selectedFileRef.current
      if (target && containers.some((v) => target === v.key || target.startsWith(`${v.key}/`))) {
        lastAutoLocatedRef.current = null
      }
    }
    disclosure.setAllCollapsed(!shouldExpand, containerKeysRef.current)
  }, [containers, disclosure.setAllCollapsed])

  const allCollapsed = containers.length > 0 && containers.every((v) => collapsedVolumes.has(v.key))
  const latestChapterPath = latestChapter?.path ?? null
  const currentVolumeLabel = t('outline.currentChapterVolume')
  const currentVolumeBadge = t('common.current')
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
              {containers.length > 0 && (
                <TooltipIconButton label={t(allCollapsed ? 'common.expandAll' : 'common.collapseAll')} tooltipSide="bottom" className="shrink-0" onClick={toggleAllVolumes}>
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
  const listContext = useMemo<OutlineListContext>(() => ({
    header, selectedFile, chapterCountLabel, onToggleVolume: handleToggleVolume,
    onSelectFile: handleSelectFile, onSetChapterConfirmed: props.onSetChapterConfirmed, handlers: rowHandlers, isSectionsStructure: structure === 'sections', fileOperations,
    isMobile, currentVolumeLabel, currentVolumeBadge,
  }), [chapterCountLabel, currentVolumeBadge, currentVolumeLabel, fileOperations, handleSelectFile, handleToggleVolume, header, isMobile, props.onSetChapterConfirmed, rowHandlers, selectedFile, structure])
  const handleScrollerRef = useCallback((element: HTMLElement | Window | null) => {
    const next = element instanceof HTMLElement ? element : null
    scrollerRef.current = next
    setScrollerElement((current) => (current === next ? current : next))
  }, [])

  return (
    <div
      className="flex h-full min-h-0 flex-col"
      onWheel={cancelScheduledLocate}
      onTouchMove={cancelScheduledLocate}
      onKeyDown={(event) => {
        if (event.key === 'ArrowUp' || event.key === 'ArrowDown' || event.key === 'PageUp' || event.key === 'PageDown' || event.key === 'Home' || event.key === 'End') {
          cancelScheduledLocate()
        }
      }}
    >
      {headerPinned && bookSettingsFrame}
      <Virtuoso
        ref={virtuosoRef} scrollerRef={handleScrollerRef}
        data={rows} context={listContext} components={OUTLINE_COMPONENTS} computeItemKey={(_i, r) => r.key} itemContent={renderOutlineRow}
        initialItemCount={Math.min(rows.length, 24)} overscan={{ main: 240, reverse: 120 }} increaseViewportBy={{ top: 160, bottom: 320 }}
        onScroll={(e) => handleScrollTopChange(e.currentTarget.scrollTop)}
        role="navigation" aria-label={t('planning.outlineNavigation')} className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden [overflow-anchor:none]"
      />
      {canCreateOrInsert && (
        <ManuscriptCreateDialog
          projectId={projectId} request={createRequest} chapters={chapters} structure={structure} containers={containers}
          defaultParentPath={(selectedFile && chapterVolumeByPath.get(selectedFile)) || latestChapter?.volume_path || 'chapters'}
          onOpenChange={(open) => { if (!open) setCreateRequest(null) }} onCreateItem={props.onCreateItem} onInsertItem={props.onInsertManuscriptItem}
          onCreated={(path, type, result) => {
            if (result?.renames?.length) disclosure.applyPathRenames(result.renames)
            if (type === 'dir') {
              disclosure.expandForReveal(ancestorVolumeKeys(containerKeysRef.current, path))
              return
            }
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
    const isCurrentVolume = Boolean(ctx.isMobile && ctx.selectedFile && volume.chapters.some((chapter) => chapter.path === ctx.selectedFile))
    const ariaLabel = `${volume.label} ${countLabel}${isCurrentVolume && ctx.currentVolumeLabel ? ` ${ctx.currentVolumeLabel}` : ''}`
    return (
      <div className="pb-1 pr-2 pt-1.5" style={{ paddingLeft: 8 + (volume.depth || 0) * 16 }} data-outline-volume-key={volume.key}>
        <OutlineFileActions
          path={volume.key} onCreateChapter={ctx.handlers.onCreateChapter} createChapterLabel={volume.depth === 1 ? 'bookStructure.section' : 'planning.create.chapter'}
          onInsertBefore={isChapterDir ? ctx.handlers.onInsertBefore : undefined} insertBeforeLabel="bookStructure.insertChapterBefore"
          onInsertAfter={isChapterDir ? ctx.handlers.onInsertAfter : undefined} insertAfterLabel="bookStructure.insertChapterAfter"
          onExportTxt={ctx.handlers.onExportTxt} onRenameItem={ctx.handlers.onRenameItem} onDeleteItem={ctx.handlers.onDeleteItem}
          onDeleteWithRenumber={ctx.handlers.onDeleteWithRenumber} deleteRenumberLabel={isChapterDir ? 'bookStructure.deleteRenumberChapters' : 'bookStructure.deleteRenumberVolume'}
          fileOperations={ctx.fileOperations}
        >
          <button type="button" aria-label={ariaLabel} aria-expanded={expanded} aria-current={isCurrentVolume ? 'true' : undefined} onClick={() => ctx.onToggleVolume(volume.key)} className="nova-nav-item flex w-full items-center gap-2 border border-transparent bg-[var(--nova-surface)] px-2 py-1.5 pr-8 text-left">
            {expanded ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />}
            <BookOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{volume.label}</span>
            {isCurrentVolume ? (
              <span
                className="inline-flex shrink-0 items-center gap-1 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)]"
                data-outline-current-volume="true"
                title={ctx.currentVolumeLabel}
                aria-hidden="true"
              >
                <span className="size-1.5 rounded-full bg-[var(--nova-success)]" />
                {ctx.currentVolumeBadge ? <span className="max-w-16 truncate">{ctx.currentVolumeBadge}</span> : null}
              </span>
            ) : null}
            <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{countLabel}</span>
          </button>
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
          <div className="flex w-full min-w-0 items-center gap-2 pr-6 text-left">
            <BookOpen className={`h-3.5 w-3.5 shrink-0 ${active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
            <span className="min-w-0 flex-1 truncate text-xs font-medium">{chapter.display_title}</span>
          </div>
          <div className="mt-1 flex items-center justify-between gap-2 overflow-hidden pr-6 text-[11px] text-[var(--nova-text-faint)]">
            <span className="min-w-0 truncate">{t('common.words', { count: formatNumber(chapter.words) })}</span>
            <span className="shrink-0 whitespace-nowrap rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">{t(chapter.words === 0 ? 'bookStructure.status.empty' : chapter.confirmed ? 'bookStructure.status.confirmed' : 'bookStructure.status.draft')}</span>
          </div>
        </button>
        <button type="button" disabled={chapter.words === 0} aria-label={toggleTitle} aria-busy={saving} aria-disabled={saving || chapter.words === 0} onClick={() => void toggleConfirmed()} className={`absolute bottom-1.5 right-1.5 inline-flex h-5 w-5 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-faint)] hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] disabled:cursor-not-allowed disabled:opacity-40 ${saving ? 'opacity-70' : ''}`}>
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

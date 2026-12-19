import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type UIEvent,
} from 'react'
import { BookOpen, ChevronDown, ChevronRight } from 'lucide-react'
import { Virtuoso, type Components, type VirtuosoHandle } from 'react-virtuoso'
import type { ChapterSummary } from '@/lib/api'
import { ChapterOutlineItem } from './ChapterOutlineItem'
import { OutlineFileActions, type OutlineFileMenuOperations } from './OutlineFileActions'

export interface ChapterOutlineVolume {
  index?: number
  key: string
  label: string
  chapters: ChapterSummary[]
  children?: ChapterOutlineVolume[]
  directChapters?: ChapterSummary[]
  depth?: number
  hidden?: boolean
  order?: string[]
  breadcrumb?: string
}

export interface ChapterOutlineListHandle {
  /** Scrolls to a mounted or indexed chapter row; returns false while not ready or not visible. */
  scrollToChapter: (path: string) => boolean
  /** Scrolls to a volume header row; returns false while not ready or not visible. */
  scrollToVolume: (key: string) => boolean
  /** Reports whether the scroll container has a stable non-zero viewport height. */
  isReady: () => boolean
  scrollToTop: () => void
}

interface ChapterOutlineListProps {
  header: ReactNode
  navigationLabel: string
  volumes: ChapterOutlineVolume[]
  collapsedVolumes: ReadonlySet<string>
  selectedFile: string | null
  chapterCountLabel: (count: number) => string
  isMobile?: boolean
  currentVolumeLabel?: string
  currentVolumeBadge?: string
  onToggleVolume: (key: string) => void
  onScrollTopChange: (scrollTop: number) => void
  onSelectFile: (path: string) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onOpenInReference?: (path: string) => void
  onReferenceFile?: (path: string) => void
  onRevealFile?: (path: string) => void | Promise<void>
  onRenameItem?: (path: string, newName: string) => Promise<void>
  onDeleteItem?: (path: string) => Promise<void>
  onDeleteManuscriptItem?: (path: string, renumber: boolean) => Promise<void>
  onCreateChapterInVolume?: (volumePath: string) => void
  onInsertBefore?: (anchorPath: string) => void
  onInsertAfter?: (anchorPath: string) => void
  onExportTxt?: (targetPath: string) => void
  isSectionsStructure?: boolean
  fileOperations: OutlineFileMenuOperations
}

interface VolumeRow {
  kind: 'volume'
  key: string
  volume: ChapterOutlineVolume
  expanded: boolean
}

interface ChapterRow {
  kind: 'chapter'
  depth: number
  key: string
  chapter: ChapterSummary
}

type ChapterOutlineRow = VolumeRow | ChapterRow

interface ChapterOutlineListContext {
  header: ReactNode
  selectedFile: string | null
  chapterCountLabel: (count: number) => string
  isMobile: boolean
  currentVolumeLabel: string
  currentVolumeBadge: string
  onToggleVolume: (key: string) => void
  onSelectFile: (path: string) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  onOpenInReference?: (path: string) => void
  onReferenceFile?: (path: string) => void
  onRevealFile?: (path: string) => void | Promise<void>
  onRenameItem?: (path: string, newName: string) => Promise<void>
  onDeleteItem?: (path: string) => Promise<void>
  onDeleteManuscriptItem?: (path: string, renumber: boolean) => Promise<void>
  onCreateChapterInVolume?: (volumePath: string) => void
  onInsertBefore?: (anchorPath: string) => void
  onInsertAfter?: (anchorPath: string) => void
  onExportTxt?: (targetPath: string) => void
  isSectionsStructure?: boolean
  fileOperations: OutlineFileMenuOperations
}

const OUTLINE_LIST_COMPONENTS: Components<ChapterOutlineRow, ChapterOutlineListContext> = {
  Header: ChapterOutlineListHeader,
  Footer: ChapterOutlineListFooter,
}

const OUTLINE_LIST_OVERSCAN = { main: 240, reverse: 120 }
const OUTLINE_LIST_INCREASE_VIEWPORT_BY = { top: 160, bottom: 320 }
function computeChapterOutlineKey(_index: number, row: { key: string }) {
  return row.key
}

/**
 * Windowed chapter navigation. Only visible chapter rows mount their menus and React subtree;
 * volume headers remain part of the same scroll coordinate space for reliable navigation.
 */
export const ChapterOutlineList = forwardRef<ChapterOutlineListHandle, ChapterOutlineListProps>(function ChapterOutlineList({
  header,
  navigationLabel,
  volumes,
  collapsedVolumes,
  selectedFile,
  chapterCountLabel,
  isMobile = false,
  currentVolumeLabel = '',
  currentVolumeBadge = '',
  onToggleVolume,
  onScrollTopChange,
  onSelectFile,
  onSetChapterConfirmed,
  onOpenInReference,
  onReferenceFile,
  onRevealFile,
  onRenameItem,
  onDeleteItem,
  onDeleteManuscriptItem,
  onCreateChapterInVolume,
  onInsertBefore,
  onInsertAfter,
  onExportTxt,
  isSectionsStructure = false,
  fileOperations,
}, forwardedRef) {
  const virtuosoRef = useRef<VirtuosoHandle>(null)
  const scrollerRef = useRef<HTMLElement | null>(null)
  const readyRef = useRef(false)
  const [scrollerElement, setScrollerElement] = useState<HTMLElement | null>(null)
  const rows = useMemo(() => flattenVisibleRows(volumes, collapsedVolumes), [collapsedVolumes, volumes])
  const rowIndexByPath = useMemo(() => {
    const result = new Map<string, number>()
    rows.forEach((row, index) => {
      if (row.kind === 'chapter') result.set(row.chapter.path, index)
    })
    return result
  }, [rows])
  const rowIndexByPathRef = useRef(rowIndexByPath)
  rowIndexByPathRef.current = rowIndexByPath
  const rowIndexByVolume = useMemo(() => {
    const result = new Map<string, number>()
    rows.forEach((row, index) => {
      if (row.kind === 'volume') result.set(row.volume.key, index)
    })
    return result
  }, [rows])
  const rowIndexByVolumeRef = useRef(rowIndexByVolume)
  rowIndexByVolumeRef.current = rowIndexByVolume

  // A drawer slide or layout pass can briefly leave the virtualized scroller at zero height.
  // Observe real layout measurements and require two consecutive stable non-zero heights.
  useEffect(() => {
    readyRef.current = false
    if (!scrollerElement) return
    const scroller: HTMLElement = scrollerElement
    let frame: number | null = null
    let framesLeft = 90
    let lastHeight = 0
    let stableMeasurements = 0
    function schedule() {
      if (readyRef.current || frame !== null || framesLeft <= 0) return
      frame = requestAnimationFrame(measure)
    }
    function measure() {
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
        // A resize after the initial measurement loop still needs fresh stability checks.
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
    // Smooth traversal mounts and measures intermediate virtual rows, repeatedly
    // correcting the target position. An index jump reaches the destination once.
    virtuoso.scrollToIndex({ index, align: 'center', behavior: 'auto' })
    return true
  }, [isReady])

  // Only used when a target row has no index, for example after layout races.
  // Adjust the list's own scrollTop so a mobile drawer or sheet never scrolls.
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

  useImperativeHandle(forwardedRef, () => ({
    scrollToChapter: (path) => {
      const index = rowIndexByPathRef.current.get(path)
      if (index !== undefined) return scrollToIndexCentered(index)
      return scrollToMountedElement('[data-chapter-path]', 'data-chapter-path', path)
    },
    scrollToVolume: (key) => {
      const index = rowIndexByVolumeRef.current.get(key)
      if (index !== undefined) return scrollToIndexCentered(index)
      return scrollToMountedElement('[data-outline-volume-key]', 'data-outline-volume-key', key)
    },
    isReady,
    scrollToTop: () => {
      scrollerRef.current?.scrollTo({ top: 0, behavior: 'auto' })
    },
  }), [isReady, scrollToIndexCentered, scrollToMountedElement])

  const context = useMemo<ChapterOutlineListContext>(() => ({
    header,
    selectedFile,
    chapterCountLabel,
    isMobile,
    currentVolumeLabel,
    currentVolumeBadge,
    onToggleVolume,
    onSelectFile,
    onSetChapterConfirmed,
    onOpenInReference,
    onReferenceFile,
    onRevealFile,
    onRenameItem,
    onDeleteItem,
    onDeleteManuscriptItem,
    onCreateChapterInVolume,
    onInsertBefore,
    onInsertAfter,
    onExportTxt,
    isSectionsStructure,
    fileOperations,
  }), [chapterCountLabel, currentVolumeBadge, currentVolumeLabel, fileOperations, header, isMobile, isSectionsStructure, onCreateChapterInVolume, onDeleteItem, onDeleteManuscriptItem, onExportTxt, onInsertAfter, onInsertBefore, onOpenInReference, onReferenceFile, onRenameItem, onRevealFile, onSelectFile, onSetChapterConfirmed, onToggleVolume, selectedFile])

  const handleScrollerRef = useCallback((element: HTMLElement | Window | null) => {
    const next = element instanceof HTMLElement ? element : null
    scrollerRef.current = next
    setScrollerElement((current) => (current === next ? current : next))
  }, [])
  const handleScroll = useCallback((event: UIEvent<HTMLElement>) => {
    onScrollTopChange(event.currentTarget.scrollTop)
  }, [onScrollTopChange])

  return (
    <Virtuoso
      ref={virtuosoRef}
      scrollerRef={handleScrollerRef}
      data={rows}
      context={context}
      components={OUTLINE_LIST_COMPONENTS}
      computeItemKey={computeChapterOutlineKey}
      itemContent={renderChapterOutlineRow}
      initialItemCount={Math.min(rows.length, 24)}
      overscan={OUTLINE_LIST_OVERSCAN}
      increaseViewportBy={OUTLINE_LIST_INCREASE_VIEWPORT_BY}
      onScroll={handleScroll}
      role="navigation"
      aria-label={navigationLabel}
      className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden [overflow-anchor:none]"
    />
  )
})

function ChapterOutlineListHeader({ context }: { context: ChapterOutlineListContext }) {
  return <>{context.header}</>
}

function ChapterOutlineListFooter() {
  return <div className="h-2" aria-hidden="true" />
}

function renderChapterOutlineRow(_index: number, row: ChapterOutlineRow, context: ChapterOutlineListContext) {
  if (row.kind === 'volume') {
    const { volume, expanded } = row
    const countLabel = context.chapterCountLabel(volume.chapters.length)
    const isChapterDir = Boolean(context.isSectionsStructure && volume.depth === 1)
    const isCurrentVolume = Boolean(
      context.isMobile
      && context.selectedFile
      && volume.chapters.some((chapter) => chapter.path === context.selectedFile),
    )
    const ariaLabel = `${volume.label} ${countLabel}${isCurrentVolume && context.currentVolumeLabel ? ` ${context.currentVolumeLabel}` : ''}`
    return (
      <div className="pb-1 pr-2 pt-1.5" style={{ paddingLeft: 8 + (volume.depth || 0) * 16 }} data-outline-volume-key={volume.key}>
        <OutlineFileActions
          path={volume.key}
          onCreateChapter={context.onCreateChapterInVolume}
          createChapterLabel={volume.depth === 1 ? 'bookStructure.section' : 'planning.create.chapter'}
          onInsertBefore={isChapterDir ? context.onInsertBefore : undefined}
          insertBeforeLabel="bookStructure.insertChapterBefore"
          onInsertAfter={isChapterDir ? context.onInsertAfter : undefined}
          insertAfterLabel="bookStructure.insertChapterAfter"
          onExportTxt={context.onExportTxt}
          onRenameItem={context.onRenameItem}
          onDeleteItem={context.onDeleteItem}
          onDeleteWithRenumber={context.onDeleteManuscriptItem}
          deleteRenumberLabel={isChapterDir ? 'bookStructure.deleteRenumberChapters' : 'bookStructure.deleteRenumberVolume'}
          fileOperations={context.fileOperations}
        >
          <button
            type="button"
            className="nova-nav-item flex w-full items-center gap-2 border border-transparent bg-[var(--nova-surface)] px-2 py-1.5 pr-8 text-left"
            aria-label={ariaLabel}
            aria-expanded={expanded}
            aria-current={isCurrentVolume ? 'true' : undefined}
            onClick={() => context.onToggleVolume(volume.key)}
          >
            {expanded ? (
              <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            )}
            <BookOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{volume.label}</span>
            {isCurrentVolume ? (
              <span
                className="inline-flex shrink-0 items-center gap-1 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)]"
                data-outline-current-volume="true"
                title={context.currentVolumeLabel}
                aria-hidden="true"
              >
                <span className="size-1.5 rounded-full bg-[var(--nova-success)]" />
                {context.currentVolumeBadge ? <span className="max-w-16 truncate">{context.currentVolumeBadge}</span> : null}
              </span>
            ) : null}
            <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{countLabel}</span>
          </button>
        </OutlineFileActions>
      </div>
    )
  }

  const { chapter } = row
  const isSection = Boolean(context.isSectionsStructure && (chapter.ancestors?.length ?? 0) >= 2)
  return (
    <div className="pb-1 pr-2" style={{ paddingLeft: 8 + row.depth * 16 }}>
      <ChapterOutlineItem
        chapter={chapter}
        active={context.selectedFile === chapter.path}
        onSelectFile={context.onSelectFile}
        onSetChapterConfirmed={context.onSetChapterConfirmed}
        onOpenInReference={context.onOpenInReference}
        onReferenceFile={context.onReferenceFile}
        onRevealFile={context.onRevealFile}
        onRenameItem={context.onRenameItem}
        onDeleteItem={context.onDeleteItem}
        onDeleteWithRenumber={context.onDeleteManuscriptItem}
        onInsertBefore={context.onInsertBefore}
        onInsertAfter={context.onInsertAfter}
        onExportTxt={context.onExportTxt}
        isSection={isSection}
        fileOperations={context.fileOperations}
      />
    </div>
  )
}

function flattenVisibleRows(volumes: ChapterOutlineVolume[], collapsedVolumes: ReadonlySet<string>) {
  const rows: ChapterOutlineRow[] = []
  const visit = (groups: ChapterOutlineVolume[]) => {
    for (const volume of groups) {
      const expanded = !collapsedVolumes.has(volume.key)
      if (!volume.hidden) rows.push({ kind: 'volume', key: `volume:${volume.key}`, volume, expanded })
      if (!expanded && !volume.hidden) continue
      // Children and direct prose can coexist in released books. Preserve the
      // server's reading order within each container.
      const entries = [
        ...(volume.children || []).map((group) => ({ path: group.key, group })),
        ...(volume.directChapters ?? volume.chapters).map((chapter) => ({ path: chapter.path, chapter })),
      ]
      if (volume.order) {
        const positions = new Map(volume.order.map((path, index) => [path, index]))
        entries.sort((a, b) => (positions.get(a.path) ?? 0) - (positions.get(b.path) ?? 0))
      }
      for (const entry of entries) {
        if ('group' in entry) visit([entry.group])
        else rows.push({ kind: 'chapter', key: `chapter:${entry.chapter.path}`, chapter: entry.chapter, depth: volume.hidden ? 0 : (volume.depth || 0) + 1 })
      }
    }
  }
  visit(volumes)
  return rows
}

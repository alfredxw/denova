import { forwardRef, memo, useCallback, useImperativeHandle, useMemo, useRef, useState, type MouseEvent, type ReactNode, type UIEvent } from 'react'
import { BookOpen, CheckCircle2, ChevronDown, ChevronRight, Circle, Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Virtuoso, type Components, type VirtuosoHandle } from 'react-virtuoso'
import type { ChapterSummary } from '@/lib/api'
import { formatNumber } from '../workbench-utils'
import { OutlineFileActions, type OutlineFileActionHandlers, type OutlineFileMenuOperations } from './OutlineFileActions'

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
  scrollToChapter: (path: string) => void
  scrollToTop: () => void
}

interface ChapterOutlineListContext {
  header: ReactNode
  selectedFile: string | null
  chapterCountLabel: (count: number) => string
  onToggleVolume: (key: string) => void
  onSelectFile: (path: string) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  handlers: OutlineFileActionHandlers
  isSectionsStructure: boolean
  fileOperations: OutlineFileMenuOperations
}

type ChapterOutlineRow =
  | { kind: 'volume'; key: string; volume: ChapterOutlineVolume; expanded: boolean }
  | { kind: 'chapter'; depth: number; key: string; chapter: ChapterSummary }

const OUTLINE_COMPONENTS: Components<ChapterOutlineRow, ChapterOutlineListContext> = {
  Header: ({ context }) => <>{context.header}</>,
  Footer: () => <div className="h-2" aria-hidden="true" />,
}
const OVERSCAN = { main: 240, reverse: 120 }
const VIEWPORT_GROW = { top: 160, bottom: 320 }
const rowKey = (_index: number, row: ChapterOutlineRow) => row.key

/** Windowed chapter navigation keeping volume headers in the same virtual scroll space. */
export const ChapterOutlineList = forwardRef<ChapterOutlineListHandle, {
  header: ReactNode
  navigationLabel: string
  volumes: ChapterOutlineVolume[]
  collapsedVolumes: ReadonlySet<string>
  selectedFile: string | null
  chapterCountLabel: (count: number) => string
  onToggleVolume: (key: string) => void
  onScrollTopChange: (scrollTop: number) => void
  onSelectFile: (path: string) => void
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  handlers: OutlineFileActionHandlers
  isSectionsStructure?: boolean
  fileOperations: OutlineFileMenuOperations
}>(function ChapterOutlineList({
  header, navigationLabel, volumes, collapsedVolumes, selectedFile, chapterCountLabel,
  onToggleVolume, onScrollTopChange, onSelectFile, onSetChapterConfirmed, handlers, isSectionsStructure = false, fileOperations,
}, forwardedRef) {
  const virtuosoRef = useRef<VirtuosoHandle>(null)
  const scrollerRef = useRef<HTMLElement | null>(null)
  const rows = useMemo(() => flattenVisibleRows(volumes, collapsedVolumes), [collapsedVolumes, volumes])
  const rowIndexByPath = useMemo(() => {
    const map = new Map<string, number>()
    rows.forEach((row, index) => { if (row.kind === 'chapter') map.set(row.chapter.path, index) })
    return map
  }, [rows])
  const rowIndexRef = useRef(rowIndexByPath)
  rowIndexRef.current = rowIndexByPath

  useImperativeHandle(forwardedRef, () => ({
    scrollToChapter: (path) => {
      const visible = Array.from(scrollerRef.current?.querySelectorAll<HTMLElement>('[data-chapter-path]') ?? []).find((el) => el.dataset.chapterPath === path)
      if (visible) { visible.scrollIntoView({ block: 'center', behavior: 'auto' }); return }
      const index = rowIndexRef.current.get(path)
      if (index !== undefined) virtuosoRef.current?.scrollToIndex({ index, align: 'center', behavior: 'auto' })
    },
    scrollToTop: () => scrollerRef.current?.scrollTo({ top: 0, behavior: 'auto' }),
  }), [])

  const context = useMemo<ChapterOutlineListContext>(() => ({
    header, selectedFile, chapterCountLabel, onToggleVolume, onSelectFile, onSetChapterConfirmed, handlers, isSectionsStructure, fileOperations,
  }), [chapterCountLabel, fileOperations, handlers, header, isSectionsStructure, onSelectFile, onSetChapterConfirmed, onToggleVolume, selectedFile])

  const handleScrollerRef = useCallback((el: HTMLElement | Window | null) => { scrollerRef.current = el instanceof HTMLElement ? el : null }, [])
  const handleScroll = useCallback((event: UIEvent<HTMLElement>) => onScrollTopChange(event.currentTarget.scrollTop), [onScrollTopChange])

  return (
    <Virtuoso
      ref={virtuosoRef}
      scrollerRef={handleScrollerRef}
      data={rows}
      context={context}
      components={OUTLINE_COMPONENTS}
      computeItemKey={rowKey}
      itemContent={renderRow}
      initialItemCount={Math.min(rows.length, 24)}
      overscan={OVERSCAN}
      increaseViewportBy={VIEWPORT_GROW}
      onScroll={handleScroll}
      role="navigation"
      aria-label={navigationLabel}
      className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden [overflow-anchor:none]"
    />
  )
})

function renderRow(_index: number, row: ChapterOutlineRow, ctx: ChapterOutlineListContext) {
  if (row.kind === 'volume') {
    const { volume, expanded } = row
    const countLabel = ctx.chapterCountLabel(volume.chapters.length)
    const isChapterDir = ctx.isSectionsStructure && volume.depth === 1
    return (
      <div className="pb-1 pr-2 pt-1.5" style={{ paddingLeft: 8 + (volume.depth || 0) * 16 }}>
        <OutlineFileActions
          path={volume.key}
          onCreateChapter={ctx.handlers.onCreateChapter}
          createChapterLabel={volume.depth === 1 ? 'bookStructure.section' : 'planning.create.chapter'}
          onInsertBefore={isChapterDir ? ctx.handlers.onInsertBefore : undefined}
          insertBeforeLabel="bookStructure.insertChapterBefore"
          onInsertAfter={isChapterDir ? ctx.handlers.onInsertAfter : undefined}
          insertAfterLabel="bookStructure.insertChapterAfter"
          onExportTxt={ctx.handlers.onExportTxt}
          onRenameItem={ctx.handlers.onRenameItem}
          onDeleteItem={ctx.handlers.onDeleteItem}
          onDeleteWithRenumber={ctx.handlers.onDeleteWithRenumber}
          deleteRenumberLabel={isChapterDir ? 'bookStructure.deleteRenumberChapters' : 'bookStructure.deleteRenumberVolume'}
          fileOperations={ctx.fileOperations}
        >
          <button
            type="button"
            className="nova-nav-item flex w-full items-center gap-2 border border-transparent bg-[var(--nova-surface)] px-2 py-1.5 pr-8 text-left"
            aria-label={`${volume.label} ${countLabel}`}
            aria-expanded={expanded}
            onClick={() => ctx.onToggleVolume(volume.key)}
          >
            {expanded ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />}
            <BookOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
            <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--nova-text)]">{volume.label}</span>
            <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{countLabel}</span>
          </button>
        </OutlineFileActions>
      </div>
    )
  }

  return (
    <div className="pb-1 pr-2" style={{ paddingLeft: 8 + row.depth * 16 }}>
      <ChapterOutlineItem
        chapter={row.chapter}
        active={ctx.selectedFile === row.chapter.path}
        onSelectFile={ctx.onSelectFile}
        onSetChapterConfirmed={ctx.onSetChapterConfirmed}
        handlers={ctx.handlers}
        isSection={ctx.isSectionsStructure && (row.chapter.ancestors?.length ?? 0) >= 2}
        fileOperations={ctx.fileOperations}
      />
    </div>
  )
}

const ChapterOutlineItem = memo(function ChapterOutlineItem({
  chapter, active, onSelectFile, onSetChapterConfirmed, handlers, isSection, fileOperations,
}: {
  chapter: ChapterSummary
  active: boolean
  onSelectFile: (path: string) => void | Promise<void>
  onSetChapterConfirmed: (path: string, confirmed: boolean) => void | Promise<void>
  handlers: OutlineFileActionHandlers
  isSection: boolean
  fileOperations: OutlineFileMenuOperations
}) {
  const { t } = useTranslation()
  const [saving, setSaving] = useState(false)
  const handleSelect = (event: MouseEvent<HTMLButtonElement>) => {
    if (event.altKey && handlers.onOpenInReference) { event.preventDefault(); handlers.onOpenInReference(chapter.path); return }
    void onSelectFile(chapter.path)
  }
  const handleToggleConfirmed = async () => {
    if (saving || chapter.words === 0) return
    setSaving(true)
    try { await onSetChapterConfirmed(chapter.path, !chapter.confirmed) } catch (error) {
      console.error('Failed to update chapter confirmation state', error)
    } finally { setSaving(false) }
  }
  const ConfirmIcon = saving ? Loader2 : chapter.confirmed ? CheckCircle2 : Circle
  const toggleTitle = saving ? t('common.loading') : chapter.confirmed ? t('planning.markDraft') : t((chapter.ancestors?.length ?? 0) >= 2 ? 'bookStructure.confirmSection' : 'planning.confirmChapter')

  return (
    <OutlineFileActions
      path={chapter.path}
      triggerPlacement="top"
      onOpenInReference={handlers.onOpenInReference}
      onReferenceFile={handlers.onReferenceFile}
      onRevealFile={handlers.onRevealFile}
      onRenameItem={handlers.onRenameItem}
      onDeleteItem={handlers.onDeleteItem}
      onDeleteWithRenumber={handlers.onDeleteWithRenumber}
      deleteRenumberLabel={isSection ? 'bookStructure.deleteRenumberSections' : 'bookStructure.deleteRenumberChapters'}
      insertBeforeLabel={isSection ? 'bookStructure.insertSectionBefore' : 'bookStructure.insertChapterBefore'}
      onInsertBefore={handlers.onInsertBefore}
      insertAfterLabel={isSection ? 'bookStructure.insertSectionAfter' : 'bookStructure.insertChapterAfter'}
      onInsertAfter={handlers.onInsertAfter}
      onExportTxt={handlers.onExportTxt}
      fileOperations={fileOperations}
    >
      <div className={`nova-nav-item relative w-full border text-left ${active ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)]'}`} data-chapter-path={chapter.path}>
        <button type="button" className="w-full px-3 py-2 text-left" onClick={handleSelect}>
          <div className="flex w-full min-w-0 items-center gap-2 pr-6 text-left">
            <BookOpen className={`h-3.5 w-3.5 shrink-0 ${active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
            <span className="min-w-0 flex-1 truncate text-xs font-medium">{chapter.display_title}</span>
          </div>
          <div className="mt-1 flex items-center justify-between gap-2 overflow-hidden pr-6 text-[11px] text-[var(--nova-text-faint)]">
            <span className="min-w-0 truncate">{t('common.words', { count: formatNumber(chapter.words) })}</span>
            <span className="shrink-0 whitespace-nowrap rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">
              {t(chapter.words === 0 ? 'bookStructure.status.empty' : chapter.confirmed ? 'bookStructure.status.confirmed' : 'bookStructure.status.draft')}
            </span>
          </div>
        </button>
        <button
          type="button"
          className={`absolute bottom-1.5 right-1.5 inline-flex h-5 w-5 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-faint)] hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] disabled:cursor-not-allowed disabled:opacity-40 ${saving ? 'opacity-70' : ''}`}
          disabled={chapter.words === 0}
          aria-label={toggleTitle}
          aria-busy={saving}
          aria-disabled={saving || chapter.words === 0}
          onClick={() => { void handleToggleConfirmed() }}
        >
          <ConfirmIcon className={`h-3.5 w-3.5 ${saving ? 'animate-spin' : ''}`} />
        </button>
      </div>
    </OutlineFileActions>
  )
})

function flattenVisibleRows(volumes: ChapterOutlineVolume[], collapsedVolumes: ReadonlySet<string>) {
  const rows: ChapterOutlineRow[] = []
  const visit = (groups: ChapterOutlineVolume[]) => {
    for (const volume of groups) {
      const expanded = !collapsedVolumes.has(volume.key)
      if (!volume.hidden) rows.push({ kind: 'volume', key: `volume:${volume.key}`, volume, expanded })
      if (!expanded && !volume.hidden) continue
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

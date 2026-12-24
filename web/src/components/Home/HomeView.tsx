import { useEffect, useState, type ComponentProps, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, rectSortingStrategy, sortableKeyboardCoordinates, useSortable } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { ArrowDownUp, BookOpen, Download, FileText, Folder, GripVertical, LibraryBig, ListTree, Loader2, Pencil, Plus, Trash2, Upload } from 'lucide-react'
import { toast } from '@/lib/toast'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { removeBook, reorderBooks, setBookSortMode, switchWorkspace, type BookRecord, type BookSortMode } from '@/lib/api'
import { getImagePresets } from '@/features/interactive/api'
import type { ImagePreset } from '@/features/interactive/types'
import { fetchSettings } from '@/features/settings/api'
import { BookCoverThumbnail } from './BookCoverThumbnail'
import { BookExportDialog } from './BookExportDialog'
import { BookFormDialog } from './BookFormDialog'
import { BookStructureDialog } from './BookStructureDialog'
import { NovelImportDialog } from './NovelImportDialog'

interface HomeViewProps {
  workspace: string; novaDir: string; books: BookRecord[]; bookSortMode: BookSortMode
  onSwitch: (path: string) => void | Promise<void>; onBeforeSwitch?: () => Promise<boolean>
  onBooksChange: () => void | Promise<void>; onOpenCharacterCardImport?: () => void; onBookImported?: () => void
}

const ghostBtnCls = 'nova-nav-item max-w-full border border-transparent bg-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const primaryBtnCls = 'border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]'
const cardActionCls = 'nova-nav-item bg-[var(--nova-surface)] text-[var(--nova-text-faint)] opacity-100 hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] sm:pointer-events-none sm:opacity-0 sm:group-hover:pointer-events-auto sm:group-hover:opacity-100'
type BookDialogState = { mode: 'create'; book: null } | { mode: 'edit'; book: BookRecord }

/** Book shelf view for listing, opening, creating, sorting, importing, and managing books. */
export function HomeView({ workspace, novaDir, books, bookSortMode, onSwitch, onBeforeSwitch, onBooksChange, onOpenCharacterCardImport, onBookImported }: HomeViewProps) {
  const { t } = useTranslation()
  const [showNovelImport, setShowNovelImport] = useState(false)
  const [structureBook, setStructureBook] = useState<BookRecord | null>(null)
  const [bookDialog, setBookDialog] = useState<BookDialogState | null>(null)
  const [imagePresets, setImagePresets] = useState<ImagePreset[]>([])
  const [defaultImagePresetId, setDefaultImagePresetId] = useState('game-cg')
  const [coverVersions, setCoverVersions] = useState<Record<string, string>>({})
  const [orderedBooks, setOrderedBooks] = useState<BookRecord[]>(books)
  const [deleteTarget, setDeleteTarget] = useState<BookRecord | null>(null)
  const [exportBookTarget, setExportBookTarget] = useState<BookRecord | null>(null)
  const [updatingSortMode, setUpdatingSortMode] = useState(false)

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 6 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  )

  useEffect(() => { setOrderedBooks(books) }, [books])

  useEffect(() => {
    let cancelled = false
    Promise.all([getImagePresets(), fetchSettings()])
      .then(([presets, settings]) => { if (!cancelled) { setImagePresets(presets); setDefaultImagePresetId(settings.effective?.ide_image_preset_id || 'game-cg') } })
      .catch((err) => { console.warn('Failed to load cover image presets', err); if (!cancelled) { setImagePresets([]); setDefaultImagePresetId('game-cg') } })
    return () => { cancelled = true }
  }, [])

  const handleSwitch = async (path: string) => {
    try {
      if (onBeforeSwitch && !(await onBeforeSwitch())) return
      const data = await switchWorkspace(path)
      await Promise.resolve(onSwitch(data.workspace || path))
    } catch (e) { console.error('Failed to switch workspace', e) }
  }

  const handleDragEnd = async ({ active, over }: DragEndEvent) => {
    if (bookSortMode !== 'manual' || !over || active.id === over.id) return
    const oldIdx = orderedBooks.findIndex((b) => b.path === active.id), newIdx = orderedBooks.findIndex((b) => b.path === over.id)
    if (oldIdx === -1 || newIdx === -1) return
    const next = arrayMove(orderedBooks, oldIdx, newIdx)
    setOrderedBooks(next)
    try { await reorderBooks(next.map((b) => b.path)); await onBooksChange() }
    catch (e) { console.error('Failed to save book order', e); setOrderedBooks(books) }
  }

  const handleSortModeChange = async (mode: string) => {
    if ((mode !== 'recent' && mode !== 'manual') || mode === bookSortMode || updatingSortMode) return
    setUpdatingSortMode(true)
    try { await setBookSortMode(mode); await onBooksChange() }
    catch (e) { console.error('[HomeView.tsx] Failed to save book sort mode', { mode, error: e }); toast.error(t('home.sortUpdateError'), { description: e instanceof Error ? e.message : String(e) }) }
    finally { setUpdatingSortMode(false) }
  }

  const handleDelete = async () => {
    if (!deleteTarget) return
    if (deleteTarget.path === workspace && onBeforeSwitch && !(await onBeforeSwitch())) return false
    const result = await removeBook(deleteTarget.path)
    if (deleteTarget.path === workspace) onSwitch(result.workspace || '')
    else await onBooksChange()
  }

  const currentBook = orderedBooks.find((b) => b.path === workspace)
  const validPresets = imagePresets.filter((p) => !p.invalid)
  const imagePresetOptions = validPresets.length ? validPresets : [{ id: defaultImagePresetId || 'game-cg', name: t('home.coverDefaultPreset') } as ImagePreset]
  const coverVersion = (book: Pick<BookRecord, 'path' | 'cover_updated_at'>) => coverVersions[book.path] || book.cover_updated_at || ''

  return (
    <FeaturePageShell icon={LibraryBig} title={t('home.title')} subtitle={t('home.bookCount', { count: books.length })} className="nova-sidebar min-w-0 text-[var(--nova-text)]">
      <ScrollArea className="min-h-0 flex-1">
        <div className="mx-auto flex w-full min-w-0 max-w-full flex-col gap-5 overflow-x-hidden px-4 py-5 sm:max-w-4xl sm:px-6 sm:py-6">
          <section className="min-w-0 border-b border-[var(--nova-border)] pb-5">
            <div className="mb-2 flex items-center gap-2 text-[11px] font-medium uppercase text-[var(--nova-text-faint)]"><BookOpen className="h-3.5 w-3.5" />{t('home.currentBook')}</div>
            <div className="flex min-w-0 flex-col gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-4 shadow-[inset_0_1px_0_rgba(255,255,255,0.035)] sm:flex-row sm:items-center sm:justify-between">
              <div className="flex min-w-0 items-center gap-3">
                {currentBook && <BookCoverThumbnail book={currentBook} version={coverVersion(currentBook)} className="h-16 w-12 shrink-0" iconClassName="h-4 w-4" />}
                <div className="min-w-0">
                  <div className="truncate text-sm font-semibold text-[var(--nova-text)]">{currentBook?.name || (workspace ? workspace.split('/').filter(Boolean).pop() : t('home.currentWorkspaceUnset'))}</div>
                  <div className="mt-1 truncate text-[11px] text-[var(--nova-text-faint)]">{workspace || t('home.startHint')}</div>
                </div>
              </div>
              {currentBook && (
                <div className="flex shrink-0 flex-wrap items-center justify-start gap-1.5 sm:justify-end">
                  <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => setExportBookTarget(currentBook)}><Download data-icon="inline-start" />{t('home.exportTxt')}</Button>
                  <div className="flex items-center gap-1.5 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]"><BookOpen className="h-3 w-3" />{t('common.current')}</div>
                </div>
              )}
            </div>
          </section>

          <section className="min-w-0">
            <div className="mb-3 flex min-w-0 flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div className="flex items-center gap-2 text-[11px] font-medium uppercase text-[var(--nova-text-faint)]"><Folder className="h-3.5 w-3.5" />{t('home.bookshelf')}</div>
              <div className="flex w-full min-w-0 flex-wrap items-center justify-start gap-2 sm:w-auto sm:shrink-0 sm:justify-end">
                <Select value={bookSortMode} disabled={updatingSortMode} onValueChange={(m) => void handleSortModeChange(m)}>
                  <SelectTrigger size="sm" aria-label={t('home.sortLabel')} className="nova-nav-item border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]">
                    {updatingSortMode ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ArrowDownUp className="h-3.5 w-3.5" />}<SelectValue />
                  </SelectTrigger>
                  <SelectContent className="border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]">
                    <SelectGroup>
                      <SelectItem value="recent" className="text-xs">{t('home.sortRecent')}</SelectItem>
                      <SelectItem value="manual" className="text-xs">{t('home.sortManual')}</SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => setShowNovelImport(true)}><FileText data-icon="inline-start" />{t('home.importNovel')}</Button>
                {onOpenCharacterCardImport && <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={onOpenCharacterCardImport}><Upload data-icon="inline-start" />{t('home.importCard')}</Button>}
                {books.length > 0 && <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => setBookDialog({ mode: 'create', book: null })} data-onboarding-anchor="books-create"><Plus data-icon="inline-start" />{t('home.createBook')}</Button>}
              </div>
            </div>

            {!orderedBooks.length ? (
              <EmptyState variant="dashed" icon={BookOpen} title={t('home.empty')} description={t('home.emptyDescription')} className="bg-[var(--nova-surface)] text-[var(--nova-text-faint)]"
                content={<Button type="button" size="xs" className={primaryBtnCls} onClick={() => setBookDialog({ mode: 'create', book: null })} data-onboarding-anchor="books-create"><Plus data-icon="inline-start" />{t('home.createBook')}</Button>} />
            ) : (
              <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
                <SortableContext items={orderedBooks.map((b) => b.path)} strategy={rectSortingStrategy}>
                  <div className="grid w-full max-w-[calc(100vw-2rem)] min-w-0 grid-cols-[repeat(auto-fit,minmax(104px,1fr))] gap-2.5 min-[520px]:grid-cols-[repeat(auto-fill,minmax(132px,1fr))] sm:max-w-none sm:grid-cols-[repeat(auto-fill,minmax(168px,1fr))] sm:gap-3">
                    {orderedBooks.map((book) => {
                      const isCurrent = book.path === workspace
                      return (
                        <SortableBookCard key={book.path} book={book} disabled={bookSortMode !== 'manual'}>
                          {(dragHandleProps) => (
                            <div role="group" aria-label={book.name} className={`group relative overflow-hidden rounded-[var(--nova-radius)] border text-xs transition-colors sm:min-h-[232px] ${isCurrent ? 'border-[var(--nova-accent)] bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_1px_0_rgba(255,255,255,0.04)]' : 'border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]'}`}>
                              <button type="button" className="flex h-full w-full min-w-0 flex-col items-center px-2 py-2 text-center sm:min-h-[232px] sm:items-stretch sm:px-3 sm:py-3 sm:text-left" onClick={() => handleSwitch(book.path)}>
                                <BookCoverThumbnail book={book} version={coverVersion(book)} className="mb-2 aspect-[3/4] w-full shrink-0 sm:mb-3 sm:w-full sm:shrink" iconClassName={`h-5 w-5 ${isCurrent ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
                                <div className="flex min-w-0 flex-1 flex-col self-stretch">
                                  <div className="line-clamp-2 text-xs font-semibold leading-4 text-[var(--nova-text)] sm:text-sm sm:leading-5">{book.name || t('home.unnamedBook')}</div>
                                  <div className="hidden truncate text-[11px] text-[var(--nova-text-muted)] sm:mt-2 sm:block">{book.author || t('home.authorUnset')}</div>
                                  <div className="mt-auto hidden truncate pt-2 text-[10px] text-[var(--nova-text-faint)] sm:block">{book.path}</div>
                                </div>
                              </button>
                              <div className="absolute right-1 top-1 z-10 flex shrink-0 items-center gap-0.5">
                                {bookSortMode === 'manual' && <TooltipIconButton label={t('home.dragToSort')} className={`${cardActionCls} cursor-grab`} {...dragHandleProps}><GripVertical className="h-3.5 w-3.5" /></TooltipIconButton>}
                                <TooltipIconButton label={t('bookStructure.change')} className="nova-nav-item bg-[var(--nova-surface)] text-[var(--nova-text-faint)] opacity-100 hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] sm:opacity-0 sm:group-hover:opacity-100 sm:focus-visible:opacity-100" onClick={() => setStructureBook(book)}><ListTree className="size-3.5" /></TooltipIconButton>
                                <TooltipIconButton label={t('home.editInfo')} className={cardActionCls} onClick={() => setBookDialog({ mode: 'edit', book })}><Pencil className="h-3.5 w-3.5" /></TooltipIconButton>
                                <TooltipIconButton label={t('home.exportTxt')} className={cardActionCls} onClick={() => setExportBookTarget(book)}><Download className="h-3.5 w-3.5" /></TooltipIconButton>
                                <TooltipIconButton label={t('home.deleteBook')} className={`${cardActionCls} text-[var(--nova-danger)] hover:text-[var(--nova-danger)]`} onClick={() => setDeleteTarget(book)}><Trash2 className="h-3.5 w-3.5" /></TooltipIconButton>
                                {isCurrent && <span className="hidden rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)] sm:pointer-events-none sm:inline">{t('common.current')}</span>}
                              </div>
                            </div>
                          )}
                        </SortableBookCard>
                      )
                    })}
                  </div>
                </SortableContext>
              </DndContext>
            )}
          </section>
        </div>
      </ScrollArea>

      <NovelImportDialog open={showNovelImport} novaDir={novaDir} onOpenChange={setShowNovelImport} onImported={async (r) => { await Promise.resolve(onSwitch(r.workspace)); await Promise.resolve(onBooksChange()); onBookImported?.() }} />
      <BookExportDialog book={exportBookTarget} onClose={() => setExportBookTarget(null)} onBeforeExport={exportBookTarget?.path === workspace ? onBeforeSwitch : undefined} />
      <BookStructureDialog book={structureBook} onClose={() => setStructureBook(null)} onBeforeApply={onBeforeSwitch} onApplied={async () => { await onBooksChange(); if (structureBook?.path === workspace) await onSwitch(workspace) }} />
      <BookFormDialog open={Boolean(bookDialog)} mode={bookDialog?.mode || 'create'} book={bookDialog?.book || null} novaDir={novaDir} imagePresetOptions={imagePresetOptions} defaultImagePresetId={defaultImagePresetId} coverVersion={coverVersion} onOpenChange={(open) => { if (!open) setBookDialog(null) }} onSwitch={onSwitch} onBooksChange={onBooksChange} onCoverUpdated={(path, version) => setCoverVersions((c) => ({ ...c, [path]: version }))} />
      <ConfirmDialog open={Boolean(deleteTarget)} onOpenChange={(open) => { if (!open) setDeleteTarget(null) }} title={t('home.deleteBook')} description={t('home.deleteBookDescription', { name: deleteTarget?.name || t('home.unnamedBook') })} confirmLabel={t('home.softDeleteBook')}
        detailContent={deleteTarget ? <div className="truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-2 text-xs text-[var(--nova-text-faint)]">{deleteTarget.path}</div> : null} onConfirm={handleDelete} />
    </FeaturePageShell>
  )
}

function SortableBookCard({ book, disabled, children }: { book: BookRecord; disabled?: boolean; children: (dragHandleProps: ComponentProps<'button'>) => ReactNode }) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id: book.path, disabled })
  return <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={isDragging ? 'relative z-10 opacity-80' : undefined}>{children(disabled ? {} : { ...attributes, ...listeners })}</div>
}

import { useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Folder, Image as ImageIcon, Loader2, Sparkles, Upload } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import type { ImagePreset } from '@/features/interactive/types'
import { createAgentCommandID, createBook, generateBookCover, getBookInfo, updateBookInfo, uploadBookCover, type BookRecord, type ChapterStructure } from '@/lib/api'
import { BookCoverThumbnail } from './BookCoverThumbnail'
import { ChapterStructureSelector } from './ChapterStructureSelector'

const inputCls = 'nova-field w-full rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]'
const ghostButtonCls = 'nova-nav-item border border-transparent bg-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const primaryButtonCls = 'border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]'
const revokeURL = (url: string) => { if (url && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url) }

export function BookFormDialog({
  open, mode, book, novaDir, imagePresetOptions, defaultImagePresetId, coverVersion,
  onOpenChange, onSwitch, onCreated, onBooksChange, onCoverUpdated,
}: {
  open: boolean; mode: 'create' | 'edit'; book: BookRecord | null; novaDir: string
  imagePresetOptions: ImagePreset[]; defaultImagePresetId: string
  coverVersion: (book: Pick<BookRecord, 'path' | 'cover_updated_at'>) => string
  onOpenChange: (open: boolean) => void
  onSwitch?: (path: string) => void | Promise<void>
  onCreated?: (result: Awaited<ReturnType<typeof createBook>>) => void | Promise<void>
  onBooksChange: () => void | Promise<void>
  onCoverUpdated: (path: string, version: string) => void
}) {
  const { t } = useTranslation()
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const [createdPath, setCreatedPath] = useState('')
  const [title, setTitle] = useState('')
  const [author, setAuthor] = useState('')
  const [description, setDescription] = useState('')
  const [structure, setStructure] = useState<ChapterStructure>('chapters')
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [formError, setFormError] = useState('')
  const [coverPresetId, setCoverPresetId] = useState(defaultImagePresetId || 'game-cg')
  const [coverInstruction, setCoverInstruction] = useState('')
  const [coverGenMode, setCoverGenMode] = useState<'agent' | 'custom'>('agent')
  const [coverBusy, setCoverBusy] = useState<'upload' | 'generate' | ''>('')
  const [coverError, setCoverError] = useState('')
  const [pendingCoverFile, setPendingCoverFile] = useState<File | null>(null)
  const [pendingCoverPreview, setPendingCoverPreview] = useState('')

  const activePath = mode === 'edit' ? book?.path || '' : createdPath
  const isNew = mode === 'create' && !createdPath
  const busy = saving || Boolean(coverBusy)
  const previewBook = useMemo(() => (activePath ? { name: title.trim() || book?.name || t('home.unnamedBook'), path: activePath, cover_updated_at: book?.cover_updated_at } : null), [activePath, book?.cover_updated_at, book?.name, title, t])
  const clearPendingCover = () => { setPendingCoverFile(null); setPendingCoverPreview((cur) => { revokeURL(cur); return '' }) }

  useEffect(() => {
    if (!open) { setPendingCoverPreview((cur) => { revokeURL(cur); return '' }); return }
    setCreatedPath(''); setTitle(mode === 'edit' ? book?.name || '' : ''); setAuthor(mode === 'edit' ? book?.author || '' : '')
    setDescription(''); setStructure('chapters'); setFormError(''); setCoverPresetId(defaultImagePresetId || 'game-cg')
    setCoverInstruction(''); setCoverError(''); clearPendingCover(); setLoading(mode === 'edit')
    if (mode !== 'edit' || !book) return
    let cancelled = false
    getBookInfo(book.path)
      .then((meta) => { if (!cancelled) { setTitle(meta.title); setAuthor(meta.author); setDescription(meta.description) } })
      .catch(() => { /* keep list metadata fallback */ })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [book, defaultImagePresetId, mode, open])

  useEffect(() => { if (open) setCoverPresetId((cur) => cur || defaultImagePresetId || 'game-cg') }, [defaultImagePresetId, open])

  const createWorkspace = async () => {
    if (!title.trim()) throw new Error(t('home.titleRequired'))
    if (!novaDir.trim()) throw new Error(t('home.waitNovaDir'))
    const data = await createBook(title.trim(), author.trim() || undefined, description.trim() || undefined, structure)
    setCreatedPath(data.workspace)
    await Promise.resolve(onCreated?.(data))
    await Promise.resolve(onSwitch?.(data.workspace))
    await Promise.resolve(onBooksChange())
    return data.workspace
  }

  const handleSubmit = async () => {
    const validTitle = title.trim()
    if (!validTitle) { setFormError(t('home.titleRequired')); return }
    if (isNew && !novaDir.trim()) { setFormError(t('home.waitNovaDir')); return }
    setSaving(true); setFormError('')
    try {
      const path = activePath || await createWorkspace()
      if (activePath) await updateBookInfo(path, validTitle, author.trim(), description.trim())
      if (pendingCoverFile) {
        const res = await uploadBookCover(path, pendingCoverFile)
        onCoverUpdated(path, res.cover_updated_at || String(Date.now()))
        clearPendingCover()
      }
      await Promise.resolve(onBooksChange())
      onOpenChange(false)
    } catch (error) {
      setFormError(error instanceof Error ? error.message : t(isNew ? 'home.createError' : 'home.saveError'))
    } finally { setSaving(false) }
  }

  const handleFileSelected = async (file: File | null) => {
    if (!file) return
    setCoverError('')
    if (!activePath) {
      setPendingCoverFile(file)
      const url = typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(file) : ''
      setPendingCoverPreview((cur) => { revokeURL(cur); return url })
      return
    }
    setCoverBusy('upload')
    try {
      const res = await uploadBookCover(activePath, file)
      onCoverUpdated(activePath, res.cover_updated_at || String(Date.now()))
      clearPendingCover()
      await Promise.resolve(onBooksChange())
    } catch (error) { setCoverError(error instanceof Error ? error.message : t('home.coverUploadError')) }
    finally { setCoverBusy('') }
  }

  const handleGenerateCover = async () => {
    if (!title.trim()) { setFormError(t('home.titleRequired')); return }
    setCoverBusy('generate'); setCoverError(''); setFormError('')
    try {
      const path = activePath || await createWorkspace()
      clearPendingCover()
      const isAgent = coverGenMode === 'agent'
      const res = await generateBookCover({
        path, mode: coverGenMode, commandId: isAgent ? createAgentCommandID() : undefined,
        imagePresetId: isAgent ? coverPresetId || defaultImagePresetId || 'game-cg' : undefined,
        instruction: isAgent ? coverInstruction.trim() : undefined,
        prompt: !isAgent ? coverInstruction.trim() : undefined,
      })
      onCoverUpdated(path, res.cover_updated_at || String(Date.now()))
      await Promise.resolve(onBooksChange())
    } catch (error) { setCoverError(error instanceof Error ? error.message : t('home.coverGenerateError')) }
    finally { setCoverBusy('') }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (next || !busy) onOpenChange(next) }}>
      <DialogContent showCloseButton={false} className="nova-panel flex max-h-[min(760px,calc(100vh-2rem))] w-[min(720px,calc(100vw-2rem))] max-w-[min(720px,calc(100vw-2rem))] grid-rows-none flex-col gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
        <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3">
          <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t(isNew ? 'home.createBook' : 'home.editInfo')}</DialogTitle>
          <DialogDescription className="truncate text-xs text-[var(--nova-text-faint)]">{activePath || `${t('home.createIn')} ${novaDir || t('home.novaDirLoading')}`}</DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          {loading ? <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('common.loading')}</div> : (
            <div className="grid min-w-0 gap-4 md:grid-cols-[minmax(0,1fr)_180px]">
              <div className="min-w-0 space-y-3">
                <Input type="text" value={title} onChange={(e) => setTitle(e.target.value)} placeholder={t('home.bookTitlePlaceholder')} className={inputCls} autoFocus />
                <Input type="text" value={author} onChange={(e) => setAuthor(e.target.value)} placeholder={t(mode === 'create' ? 'home.authorPlaceholder' : 'home.authorEditPlaceholder')} className={inputCls} />
                {isNew && (
                  <div className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-1.5 text-xs text-[var(--nova-text-faint)]">
                    <Folder className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                    <span className="shrink-0">{t('home.createIn')}</span>
                    <span className="truncate text-[var(--nova-text-muted)]">{novaDir || t('home.novaDirLoading')}</span>
                  </div>
                )}
                {mode === 'create' && <ChapterStructureSelector value={structure} onChange={setStructure} disabled={busy || Boolean(createdPath)} />}
                <Textarea autoResize value={description} onChange={(e) => setDescription(e.target.value)} placeholder={t('home.descriptionPlaceholder')} rows={7} className={`${inputCls} min-h-36 resize-none`} />
                {formError && <div className="text-xs text-[var(--nova-danger)]">{formError}</div>}
              </div>
              <div className="min-w-0 space-y-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-3">
                <BookCoverThumbnail book={previewBook} previewURL={pendingCoverPreview} version={previewBook ? coverVersion(previewBook) : ''} title={title.trim() || t('home.unnamedBook')} className="mx-auto aspect-[3/4] w-28 md:w-full" iconClassName="h-5 w-5" />
                <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--nova-text-muted)]"><ImageIcon className="h-3.5 w-3.5" />{t('home.cover')}</div>
                <input ref={fileInputRef} type="file" accept="image/png,image/jpeg" className="hidden" aria-label={t('home.coverFile')} onChange={(e) => { void handleFileSelected(e.target.files?.[0] || null); e.target.value = '' }} />
                <Button type="button" size="xs" variant="ghost" className={`${ghostButtonCls} w-full max-w-full justify-center`} disabled={busy} onClick={() => fileInputRef.current?.click()}>
                  {coverBusy === 'upload' ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Upload className="h-3.5 w-3.5" />}
                  {t(coverBusy === 'upload' ? 'home.coverUploading' : 'home.uploadCover')}
                </Button>
                {pendingCoverFile && !activePath && <div className="line-clamp-2 text-[11px] text-[var(--nova-text-faint)]">{t('home.coverUploadPending')}</div>}
                <select aria-label={t('home.coverGenerationMode')} value={coverGenMode} onChange={(e) => setCoverGenMode(e.target.value as 'agent' | 'custom')} className={`${inputCls} h-8 py-1 text-xs`} disabled={busy}>
                  <option value="agent">{t('home.coverModeAgent')}</option>
                  <option value="custom">{t('home.coverModeCustom')}</option>
                </select>
                {coverGenMode === 'agent' && (
                  <select aria-label={t('home.coverPreset')} value={coverPresetId || defaultImagePresetId || 'game-cg'} onChange={(e) => setCoverPresetId(e.target.value)} className={`${inputCls} h-8 py-1 text-xs`} disabled={busy}>
                    {imagePresetOptions.map((p) => <option key={p.id} value={p.id}>{p.name || p.id}</option>)}
                  </select>
                )}
                <Textarea autoResize value={coverInstruction} onChange={(e) => setCoverInstruction(e.target.value)} placeholder={t(coverGenMode === 'custom' ? 'home.coverCustomPromptPlaceholder' : 'home.coverInstructionPlaceholder')} rows={3} className={`${inputCls} min-h-20 resize-none`} disabled={busy} />
                {coverError && <div className="line-clamp-3 text-[11px] text-[var(--nova-danger)]">{coverError}</div>}
                <Button type="button" size="xs" className={`${primaryButtonCls} w-full max-w-full justify-center`} disabled={busy || loading || (mode === 'create' && !novaDir.trim()) || (coverGenMode === 'custom' && !coverInstruction.trim())} onClick={() => void handleGenerateCover()}>
                  {coverBusy === 'generate' ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Sparkles className="h-3.5 w-3.5" />}
                  {t(coverBusy === 'generate' ? 'home.coverGenerating' : activePath ? 'home.generateCover' : 'home.createAndGenerateCover')}
                </Button>
              </div>
            </div>
          )}
        </div>
        <DialogFooter className="!mx-0 !mb-0 rounded-none border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)]/95 !px-4 !py-3">
          <Button type="button" size="xs" variant="ghost" className={ghostButtonCls} disabled={busy} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
          <Button type="button" size="xs" className={primaryButtonCls} disabled={busy || loading || (isNew && !novaDir.trim())} onClick={() => void handleSubmit()}>
            {t(saving ? (isNew ? 'common.creating' : 'common.saving') : (isNew ? 'common.create' : 'common.save'))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

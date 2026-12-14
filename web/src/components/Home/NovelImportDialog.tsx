import { useRef, useState } from 'react'
import { FileText, RefreshCw, Sparkles, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { importNovel, previewNovelImportStream, type ChapterStructure, type NovelImportPreview, type NovelImportProgress, type NovelImportResult, type SSEEvent } from '@/lib/api'
import { ChapterStructureSelector } from './ChapterStructureSelector'

const fieldCls = 'nova-field w-full rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]'
const ghostBtnCls = 'nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)]'
const DEFAULT_SAMPLE_CHARS = 20000

export function NovelImportDialog({ open, novaDir, onOpenChange, onImported }: {
  open: boolean; novaDir: string; onOpenChange: (open: boolean) => void; onImported: (result: NovelImportResult) => void
}) {
  const { t } = useTranslation()
  const inputRef = useRef<HTMLInputElement | null>(null)
  const [file, setFile] = useState<File | null>(null)
  const [structure, setStructure] = useState<ChapterStructure | undefined>()
  const [preview, setPreview] = useState<NovelImportPreview | null>(null)
  const [bookTitle, setBookTitle] = useState('')
  const [author, setAuthor] = useState('')
  const [description, setDescription] = useState('')
  const [sampleChars, setSampleChars] = useState(DEFAULT_SAMPLE_CHARS)
  const [splitRegex, setSplitRegex] = useState('')
  const [previewProgress, setPreviewProgress] = useState('')
  const [previewing, setPreviewing] = useState(false)
  const [importing, setImporting] = useState(false)
  const [error, setError] = useState('')
  const busy = previewing || importing
  const confirmedPreview = Boolean(preview && preview.sample_chars === sampleChars && preview.split_regex === splitRegex && preview.structure === structure)

  const reset = () => {
    setFile(null); setStructure(undefined); setPreview(null); setBookTitle(''); setAuthor(''); setDescription('')
    setSampleChars(DEFAULT_SAMPLE_CHARS); setSplitRegex(''); setPreviewProgress(''); setPreviewing(false); setImporting(false); setError('')
    if (inputRef.current) inputRef.current.value = ''
  }

  const handleOpenChange = (next: boolean) => { if (!next && importing) return; if (!next) reset(); onOpenChange(next) }

  const runPreview = async (targetFile: File, regex: string, chars: number, splitStrategy?: string, requestedStructure?: ChapterStructure) => {
    setPreview(null); setError(''); setPreviewProgress(t('novelImport.progress.uploading')); setPreviewing(true)
    try {
      const stream = await previewNovelImportStream(targetFile, { structure: requestedStructure, sampleChars: chars, splitRegex: regex.trim() || undefined, splitStrategy })
      const data = await consumePreviewStream(stream, (step) => setPreviewProgress(t(`novelImport.progress.${step}`)))
      if (data) { setPreview(data); setStructure(data.structure); setSampleChars(data.sample_chars); setSplitRegex(data.split_regex); setBookTitle((cur) => cur || data.title) }
    } catch (e) { setError(e instanceof Error ? e.message : t('novelImport.previewFailed')) }
    finally { setPreviewing(false); setPreviewProgress('') }
  }

  const handleImport = async () => {
    if (!file || !preview || !confirmedPreview) { setError(t('novelImport.chooseFileFirst')); return }
    setImporting(true); setError('')
    try {
      const result = await importNovel(file, {
        structure: preview.structure, bookTitle: bookTitle.trim() || preview.title, author: author.trim() || undefined,
        description: description.trim() || undefined, sampleChars: preview.sample_chars, splitRegex: preview.split_regex, splitStrategy: preview.split_strategy,
      })
      onImported(result); reset(); onOpenChange(false)
    } catch (e) { setError(e instanceof Error ? e.message : t('novelImport.importFailed')) }
    finally { setImporting(false) }
  }

  return (
    <>
      <input ref={inputRef} type="file" accept=".txt,.md,.markdown,text/plain,text/markdown,text/x-markdown" className="hidden" onChange={(e) => {
        const selected = e.target.files?.[0]
        if (!selected) return
        setFile(selected); setBookTitle(''); setSplitRegex(''); setStructure(undefined)
        void runPreview(selected, '', sampleChars)
      }} />
      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent aria-describedby="novel-import-desc" className="nova-panel flex max-h-[min(760px,calc(100vh-2rem))] w-[min(620px,calc(100vw-2rem))] max-w-[min(620px,calc(100vw-2rem))] flex-col rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <div className="border-b border-[var(--nova-border)] px-4 py-3">
            <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t('novelImport.title')}</DialogTitle>
            <DialogDescription id="novel-import-desc" className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('novelImport.description')}</DialogDescription>
          </div>
          <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4 text-xs">
            <div className="flex min-w-0 items-center gap-2">
              <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => inputRef.current?.click()} disabled={busy}><Upload className="h-3.5 w-3.5" />{t('novelImport.chooseFile')}</Button>
              <div className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{file ? file.name : t('novelImport.noFile')}</div>
              {previewing && <span className="shrink-0 text-[var(--nova-text-muted)]">{previewProgress || t('novelImport.parsing')}</span>}
            </div>
            {file && structure && <ChapterStructureSelector value={structure} disabled={busy} onChange={(v) => { setStructure(v); void runPreview(file, splitRegex, sampleChars, preview?.split_strategy, v) }} />}
            {preview && (
              <div className="space-y-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-3">
                <div className="flex min-w-0 items-center gap-2"><FileText className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" /><div className="min-w-0 flex-1 truncate text-sm font-medium text-[var(--nova-text)]">{preview.title}</div></div>
                <div className="flex flex-wrap items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">
                  <span>{t(preview.structure === 'sections' ? 'bookStructure.sectionCount' : 'common.chapters', { count: preview.chapter_count })}</span>
                  <span>{t('novelImport.totalChars', { count: preview.total_chars.toLocaleString() })}</span>
                  <span>{t(`novelImport.strategy.${preview.split_strategy}`)}</span>
                </div>
                <div className="max-h-36 space-y-1 overflow-y-auto border-t border-[var(--nova-border)] pt-2">
                  {preview.chapters.map((ch) => (
                    <div key={`${ch.index}-${ch.title}`} className="flex items-center gap-2 text-[11px] text-[var(--nova-text-muted)]" title={ch.path}>
                      <span className="w-8 shrink-0 text-[var(--nova-text-faint)]">{ch.index}</span>
                      <span className="min-w-0 flex-1 truncate">{ch.path?.split('/').slice(1, -1).map((n) => n.replace(/^(?:v|ch)\d{5}-/, '')).concat(ch.title).join(' / ') || ch.title}</span>
                      <span className="shrink-0 text-[var(--nova-text-faint)]">{t('novelImport.chapterChars', { count: ch.chars.toLocaleString() })}</span>
                    </div>
                  ))}
                  {preview.chapter_count > preview.chapters.length && (
                    <div className="text-[11px] text-[var(--nova-text-faint)]">{t(preview.structure === 'sections' ? 'bookStructure.moreSections' : 'novelImport.moreChapters', { count: preview.chapter_count - preview.chapters.length })}</div>
                  )}
                </div>
                {preview.warnings?.map((w) => <div key={w} className="text-[11px] text-amber-200">{w}</div>)}
              </div>
            )}
            {file && (
              <div className="space-y-2">
                <div className="grid gap-2 sm:grid-cols-[9rem_minmax(0,1fr)_auto_auto]">
                  <Input type="number" min={2000} max={100000} step={1000} value={sampleChars} onChange={(e) => setSampleChars(Number(e.target.value) || DEFAULT_SAMPLE_CHARS)} placeholder={t('novelImport.sampleChars')} className={fieldCls} disabled={busy} aria-label={t('novelImport.sampleChars')} />
                  <Input value={splitRegex} onChange={(e) => setSplitRegex(e.target.value)} placeholder={t('novelImport.splitRegex')} className={fieldCls} disabled={busy} aria-label={t('novelImport.splitRegex')} />
                  <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => void runPreview(file, splitRegex, sampleChars, undefined, structure)} disabled={busy}><RefreshCw className="h-3.5 w-3.5" />{t('novelImport.refreshPreview')}</Button>
                  <Button type="button" size="xs" variant="ghost" className={ghostBtnCls} onClick={() => { setSplitRegex(''); void runPreview(file, '', sampleChars, 'tool_agent_regex', structure) }} disabled={busy}><Sparkles className="h-3.5 w-3.5" />{t('novelImport.agentPreview')}</Button>
                </div>
                {preview && !confirmedPreview && <div className="text-[11px] text-amber-200">{t('novelImport.previewStale')}</div>}
              </div>
            )}
            {preview && (
              <div className="space-y-2">
                <Input value={bookTitle} onChange={(e) => setBookTitle(e.target.value)} placeholder={t('novelImport.bookTitle')} className={fieldCls} disabled={importing} />
                <Input value={author} onChange={(e) => setAuthor(e.target.value)} placeholder={t('novelImport.author')} className={fieldCls} disabled={importing} />
                <Textarea autoResize value={description} onChange={(e) => setDescription(e.target.value)} placeholder={t('novelImport.descriptionField')} rows={1} className={`${fieldCls} min-h-0 resize-none`} disabled={importing} />
                <div className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('novelImport.createIn', { dir: novaDir || t('importCard.novaDir') })}</div>
              </div>
            )}
            {error && <div className="rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[var(--nova-danger)]">{error}</div>}
          </div>
          <div className="flex items-center justify-end gap-2 border-t border-[var(--nova-border)] px-4 py-3">
            <Button type="button" size="xs" variant="ghost" className="nova-nav-item border border-transparent text-[var(--nova-text-muted)]" onClick={() => handleOpenChange(false)} disabled={importing}>{t('common.cancel')}</Button>
            <Button type="button" size="xs" className="border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={() => void handleImport()} disabled={!file || !preview || !confirmedPreview || busy}>{t(importing ? 'novelImport.importing' : 'novelImport.import')}</Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

async function consumePreviewStream(stream: ReadableStream<SSEEvent>, onProgress: (step: string) => void): Promise<NovelImportPreview | null> {
  const reader = stream.getReader()
  let preview: NovelImportPreview | null = null
  for (;;) {
    const { value, done } = await reader.read()
    if (done) return preview
    if (!value) continue
    if (value.event === 'progress') { const p = JSON.parse(value.data) as NovelImportProgress; if (p.step) onProgress(p.step) }
    else if (value.event === 'preview') preview = JSON.parse(value.data) as NovelImportPreview
    else if (value.event === 'error') throw new Error((JSON.parse(value.data) as { error?: string }).error || 'preview failed')
    else if (value.event === 'done') return preview
  }
}

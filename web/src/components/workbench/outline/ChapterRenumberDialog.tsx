import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowRight, Check, FileText, Folder } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { FieldLegend, FieldSet } from '@/components/ui/field'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { applyBookChapterRenumber, previewBookChapterRenumber } from '@/lib/api-client/project-book'
import type { ChapterNumberingMode, ChapterStructure, ManuscriptRenumberPreview } from '@/lib/api'

const MODES: Exclude<ChapterNumberingMode, 'auto'>[] = ['continuous', 'per_volume']

export function ChapterRenumberDialog({ projectId, bookName, structure = 'chapters', onClose, onBeforeApply, onRunMutation, onApplied }: {
  projectId: string | null; bookName?: string; structure?: ChapterStructure; onClose: () => void
  onBeforeApply?: () => Promise<boolean>; onRunMutation?: <T>(action: () => Promise<T>) => Promise<T>
  onApplied: (result: ManuscriptRenumberPreview) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [mode, setMode] = useState<ChapterNumberingMode>('auto')
  const [preview, setPreview] = useState<ManuscriptRenumberPreview | null>(null)
  const [loading, setLoading] = useState(false)
  const [applying, setApplying] = useState(false)
  const [error, setError] = useState('')
  const requestRef = useRef(0)
  const busy = loading || applying
  const selectedMode: Exclude<ChapterNumberingMode, 'auto'> = mode === 'auto' ? (preview?.mode ?? 'continuous') : mode

  const loadPreview = useCallback(async (targetProjectId: string, targetMode: ChapterNumberingMode, preserveError = false) => {
    const id = ++requestRef.current
    setLoading(true)
    if (!preserveError) setError('')
    try {
      if (onBeforeApply && !(await onBeforeApply())) { if (id === requestRef.current) { setError(t('bookStructure.flushBeforeMutate')); setPreview(null) } return }
      const next = await previewBookChapterRenumber(targetProjectId, targetMode)
      if (id !== requestRef.current) return
      setPreview(next)
      if (targetMode === 'auto') setMode(next.mode)
    } catch (cause) {
      if (id !== requestRef.current) return
      console.error('[ChapterRenumberDialog] preview failed', { projectId: targetProjectId, targetMode, cause })
      setError(cause instanceof Error ? cause.message : String(cause)); setPreview(null)
    } finally { if (id === requestRef.current) setLoading(false) }
  }, [onBeforeApply, t])

  useEffect(() => {
    if (!projectId) { requestRef.current += 1; setPreview(null); setError(''); setMode('auto'); return }
    void loadPreview(projectId, 'auto')
    return () => { requestRef.current += 1 }
  }, [loadPreview, projectId])

  const handleApply = async () => {
    if (!projectId || !preview || preview.renames.length === 0 || busy) return
    setApplying(true); setError('')
    try {
      const execute = async () => {
        if (onBeforeApply && !(await onBeforeApply())) { setError(t('bookStructure.flushBeforeMutate')); return false }
        await onApplied(await applyBookChapterRenumber(projectId, preview))
        return true
      }
      if (await (onRunMutation ? onRunMutation(execute) : execute())) onClose()
    } catch (cause) {
      console.error('[ChapterRenumberDialog] apply failed', { projectId, cause })
      setError(cause instanceof Error ? cause.message : String(cause))
      void loadPreview(projectId, selectedMode, true)
    } finally { setApplying(false) }
  }

  const renames = preview?.renames ?? []
  return (
    <Dialog open={Boolean(projectId)} onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t('bookStructure.renumber')}</DialogTitle>
          <DialogDescription className={bookName ? 'truncate' : 'sr-only'}>{bookName || t('bookStructure.manuscript')}</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-col gap-4 overflow-y-auto">
          {(preview?.structure ?? structure) !== 'chapters' && (
            <FieldSet disabled={busy}>
              <FieldLegend variant="label">{t('bookStructure.renumberMode')}</FieldLegend>
              <ToggleGroup type="single" variant="outline" size="sm" value={selectedMode} disabled={busy} className="w-full flex-wrap items-stretch" aria-label={t('bookStructure.renumberMode')} onValueChange={(next) => { if (projectId && !busy && (next === 'continuous' || next === 'per_volume') && next !== selectedMode) { setMode(next); void loadPreview(projectId, next) } }}>
                {MODES.map((item) => (
                  <ToggleGroupItem key={item} value={item} className="h-auto min-w-0 flex-1 basis-full whitespace-normal py-2 sm:basis-0">
                    {selectedMode === item && <Check className="size-3 shrink-0" />}
                    {t(item === 'continuous' ? 'bookStructure.renumberContinuous' : 'bookStructure.renumberPerVolume')}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </FieldSet>
          )}
          {loading ? <div className="rounded-md border border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">{t('common.loading')}</div>
            : preview && (renames.length === 0
              ? <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">{t('bookStructure.renumberEmpty')}</div>
              : (
                <>
                  <div className="flex min-w-0 flex-col gap-2">
                    <p className="text-xs font-medium text-muted-foreground">{t('bookStructure.renumberSummary', { count: renames.length })}</p>
                    <ul className="flex max-h-64 min-w-0 flex-col gap-1.5 overflow-y-auto rounded-md border border-[var(--nova-border)] p-2.5 text-xs">
                      {renames.map((r) => {
                        const Icon = r.directory ? Folder : FileText, same = r.from_title === r.to_title
                        return (
                          <li key={r.from} className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded px-1.5 py-1 hover:bg-[var(--nova-hover)]" title={`${r.from} → ${r.to}`}>
                            <div className="flex min-w-0 flex-1 items-center gap-1.5">
                              <Icon className="size-3.5 shrink-0 text-muted-foreground" />
                              <span className="min-w-0 truncate text-muted-foreground">{same ? r.from : r.from_title}</span>
                              <ArrowRight className="size-3 shrink-0 text-muted-foreground" />
                              <span className="min-w-0 truncate font-medium text-foreground">{same ? r.to : r.to_title}</span>
                            </div>
                            {r.heading_updated && <span className="shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-muted-foreground">{t('bookStructure.renumberHeadingBadge')}</span>}
                          </li>
                        )
                      })}
                    </ul>
                  </div>
                  <p className="text-xs text-muted-foreground">{t('bookStructure.backup')}</p>
                </>
              ))}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={busy || renames.length === 0} onClick={() => void handleApply()}>{t(applying ? 'common.loading' : 'bookStructure.apply')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

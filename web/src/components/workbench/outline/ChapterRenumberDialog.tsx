import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowRight, Check, FileText, Folder } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { FieldLegend, FieldSet } from '@/components/ui/field'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { applyBookChapterRenumber, previewBookChapterRenumber } from '@/lib/api-client/project-book'
import type { ChapterNumberingMode, ChapterStructure, ManuscriptRenumberPreview } from '@/lib/api'

interface ChapterRenumberDialogProps {
  projectId: string | null
  bookName?: string
  structure?: ChapterStructure
  onClose: () => void
  onBeforeApply?: () => Promise<boolean>
  onRunMutation?: <T>(action: () => Promise<T>) => Promise<T>
  onApplied: (result: ManuscriptRenumberPreview) => void | Promise<void>
}

const MODES: Exclude<ChapterNumberingMode, 'auto'>[] = ['continuous', 'per_volume']

export function ChapterRenumberDialog({
  projectId,
  bookName,
  structure = 'chapters',
  onClose,
  onBeforeApply,
  onRunMutation,
  onApplied,
}: ChapterRenumberDialogProps) {
  const { t } = useTranslation()
  const [mode, setMode] = useState<ChapterNumberingMode>('auto')
  const [preview, setPreview] = useState<ManuscriptRenumberPreview | null>(null)
  const [loading, setLoading] = useState(false)
  const [applying, setApplying] = useState(false)
  const [error, setError] = useState('')
  const previewRequestRef = useRef(0)
  const busy = loading || applying
  const activeStructure = preview?.structure ?? structure
  const showModeSelector = activeStructure !== 'chapters'
  const selectedMode: Exclude<ChapterNumberingMode, 'auto'> = mode === 'auto'
    ? (preview?.mode ?? 'continuous')
    : mode

  const loadPreview = useCallback(async (targetProjectId: string, targetMode: ChapterNumberingMode, preserveError = false) => {
    const requestID = ++previewRequestRef.current
    setLoading(true)
    if (!preserveError) setError('')
    try {
      if (onBeforeApply && !(await onBeforeApply())) {
        if (requestID !== previewRequestRef.current) return
        setError(t('bookStructure.flushBeforeMutate'))
        setPreview(null)
        return
      }
      const next = await previewBookChapterRenumber(targetProjectId, targetMode)
      if (requestID !== previewRequestRef.current) return
      setPreview(next)
      if (targetMode === 'auto') setMode(next.mode)
    } catch (cause) {
      if (requestID !== previewRequestRef.current) return
      console.error('[ChapterRenumberDialog] preview failed', { projectId: targetProjectId, targetMode, cause })
      setError(cause instanceof Error ? cause.message : String(cause))
      setPreview(null)
    } finally {
      if (requestID === previewRequestRef.current) setLoading(false)
    }
  }, [onBeforeApply, t])

  useEffect(() => {
    if (!projectId) {
      previewRequestRef.current += 1
      setPreview(null)
      setError('')
      setMode('auto')
      return
    }
    void loadPreview(projectId, 'auto')
    return () => {
      previewRequestRef.current += 1
    }
  }, [loadPreview, projectId])

  const handleModeChange = (next: string) => {
    if (!projectId || busy) return
    if (next !== 'continuous' && next !== 'per_volume') return
    if (next === selectedMode) return
    setMode(next)
    void loadPreview(projectId, next)
  }

  const handleApply = async () => {
    if (!projectId || !preview || preview.renames.length === 0 || busy) return
    setApplying(true)
    setError('')
    try {
      const execute = async () => {
        if (onBeforeApply && !(await onBeforeApply())) {
          setError(t('bookStructure.flushBeforeMutate'))
          return false
        }
        const applied = await applyBookChapterRenumber(projectId, preview)
        await onApplied(applied)
        return true
      }
      if (await (onRunMutation ? onRunMutation(execute) : execute())) {
        onClose()
      }
    } catch (cause) {
      console.error('[ChapterRenumberDialog] apply failed', { projectId, cause })
      setError(cause instanceof Error ? cause.message : String(cause))
      void loadPreview(projectId, selectedMode, true)
    } finally {
      setApplying(false)
    }
  }

  const renames = preview?.renames ?? []

  return (
    <Dialog open={Boolean(projectId)} onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t('bookStructure.renumber')}</DialogTitle>
          <DialogDescription className={bookName ? 'truncate' : 'sr-only'}>
            {bookName || t('bookStructure.manuscript')}
          </DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-col gap-4 overflow-y-auto">
          {showModeSelector ? (
            <FieldSet disabled={busy}>
              <FieldLegend variant="label">{t('bookStructure.renumberMode')}</FieldLegend>
              <ToggleGroup
                type="single"
                variant="outline"
                size="sm"
                value={selectedMode}
                disabled={busy}
                className="w-full flex-wrap items-stretch"
                aria-label={t('bookStructure.renumberMode')}
                onValueChange={handleModeChange}
              >
                {MODES.map((item) => (
                  <ToggleGroupItem
                    key={item}
                    value={item}
                    className="h-auto min-w-0 flex-1 basis-full whitespace-normal py-2 sm:basis-0"
                  >
                    {selectedMode === item ? <Check className="size-3 shrink-0" /> : null}
                    {t(item === 'continuous' ? 'bookStructure.renumberContinuous' : 'bookStructure.renumberPerVolume')}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </FieldSet>
          ) : null}

          {loading ? (
            <div className="rounded-md border border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">
              {t('common.loading')}
            </div>
          ) : preview ? (
            renames.length === 0 ? (
              <div className="rounded-md border border-dashed border-[var(--nova-border)] px-3 py-6 text-center text-xs text-muted-foreground">
                {t('bookStructure.renumberEmpty')}
              </div>
            ) : (
              <>
                <div className="flex min-w-0 flex-col gap-2">
                  <p className="text-xs font-medium text-muted-foreground">
                    {t('bookStructure.renumberSummary', { count: renames.length })}
                  </p>
                  <ul className="flex max-h-64 min-w-0 flex-col gap-1.5 overflow-y-auto rounded-md border border-[var(--nova-border)] p-2.5 text-xs">
                    {renames.map((rename) => {
                      const Icon = rename.directory ? Folder : FileText
                      const sameVisibleTitle = rename.from_title === rename.to_title
                      const fromLabel = sameVisibleTitle ? rename.from : rename.from_title
                      const toLabel = sameVisibleTitle ? rename.to : rename.to_title
                      return (
                        <li
                          key={rename.from}
                          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded px-1.5 py-1 hover:bg-[var(--nova-hover)]"
                          title={`${rename.from} → ${rename.to}`}
                        >
                          <div className="flex min-w-0 flex-1 items-center gap-1.5">
                            <Icon className="size-3.5 shrink-0 text-muted-foreground" />
                            <span className="min-w-0 truncate text-muted-foreground">{fromLabel}</span>
                            <ArrowRight className="size-3 shrink-0 text-muted-foreground" />
                            <span className="min-w-0 truncate font-medium text-foreground">{toLabel}</span>
                          </div>
                          {rename.heading_updated ? (
                            <span className="shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-muted-foreground">
                              {t('bookStructure.renumberHeadingBadge')}
                            </span>
                          ) : null}
                        </li>
                      )
                    })}
                  </ul>
                </div>
                <p className="text-xs text-muted-foreground">{t('bookStructure.backup')}</p>
              </>
            )
          ) : null}

          {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={busy || renames.length === 0} onClick={() => void handleApply()}>
            {t(applying ? 'common.loading' : 'bookStructure.apply')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

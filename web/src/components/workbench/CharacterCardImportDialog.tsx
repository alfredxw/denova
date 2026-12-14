import { Upload } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { importCharacterCard, previewCharacterCard, type CharacterCardImportResult, type CharacterCardPreview, type ImportDuplicatePreview, type ImportDuplicateReviewEntry } from '@/lib/api'
import { APIError } from '@/lib/api-client'
import { toast } from '@/lib/toast'

export type CharacterCardTargetMode = 'current' | 'new_book'

interface CharacterCardImportDialogProps {
  open: boolean
  workspace: string
  currentBookName: string
  novaDir: string
  file: File | null
  preview: CharacterCardPreview | null
  targetMode: CharacterCardTargetMode
  bookTitle: string
  userCharacterName: string
  semanticClassification: boolean
  previewing: boolean
  importing: boolean
  error: string
  fileInputRef: RefObject<HTMLInputElement | null>
  onOpenChange: (open: boolean) => void
  onFileSelected: (file: File | undefined) => void | Promise<void>
  onTargetModeChange: (mode: CharacterCardTargetMode) => void
  onBookTitleChange: (title: string) => void
  onUserCharacterNameChange: (name: string) => void
  onSemanticClassificationChange: (enabled: boolean) => void
  onImport: () => void | Promise<void>
  pendingOverrides: ImportDuplicatePreview[]
  notice?: string
  onConfirmOverrides: (choices: Record<string, string>) => void | Promise<void>
  onCancelOverrides: () => void
}

/** Stateful wrapper owning character-card preview, duplicate review, and import requests. */
export function CharacterCardImportModal({ open, onOpenChange, workspace, projectId, currentBookName, novaDir, onImported }: {
  open: boolean; onOpenChange: (open: boolean) => void; workspace: string; projectId: string; currentBookName: string; novaDir: string
  onImported: (result: CharacterCardImportResult, targetMode: CharacterCardTargetMode) => Promise<void>
}) {
  const { t } = useTranslation()
  const [file, setFile] = useState<File | null>(null)
  const [preview, setPreview] = useState<CharacterCardPreview | null>(null)
  const [targetMode, setTargetMode] = useState<CharacterCardTargetMode>('new_book')
  const [bookTitle, setBookTitle] = useState('')
  const [userCharacterName, setUserCharacterName] = useState('')
  const [semanticClassification, setSemanticClassification] = useState(true)
  const [previewing, setPreviewing] = useState(false)
  const [importing, setImporting] = useState(false)
  const [error, setError] = useState('')
  const [pendingOverrides, setPendingOverrides] = useState<ImportDuplicatePreview[]>([])
  const [reviewPlanId, setReviewPlanId] = useState('')
  const [notice, setNotice] = useState('')
  const fileInputRef = useRef<HTMLInputElement>(null)

  const clearOverrides = useCallback(() => { setPendingOverrides([]); setReviewPlanId(''); setNotice('') }, [])
  const reset = useCallback(() => {
    setFile(null); setPreview(null); setTargetMode('new_book'); setSemanticClassification(true)
    setBookTitle(''); setUserCharacterName(''); setPreviewing(false); setImporting(false); setError('')
    clearOverrides()
    if (fileInputRef.current) fileInputRef.current.value = ''
  }, [clearOverrides])

  const handleOpenChange = useCallback((nextOpen: boolean) => {
    onOpenChange(nextOpen)
    if (!nextOpen) reset(); else setTargetMode('new_book')
  }, [onOpenChange, reset])

  const handleFileSelected = useCallback(async (selected: File | undefined) => {
    if (!selected) return
    setFile(selected); setPreview(null); setTargetMode('new_book'); setBookTitle(''); setUserCharacterName(''); setError(''); clearOverrides(); setPreviewing(true)
    try {
      const next = await previewCharacterCard(selected)
      setPreview(next); setBookTitle(next.name)
      setUserCharacterName(next.user_placeholder_found ? t('importCard.defaultUserCharacterName') : '')
    } catch (e) { setError(e instanceof Error ? e.message : t('importCard.previewFailed')) }
    finally { setPreviewing(false); if (fileInputRef.current) fileInputRef.current.value = '' }
  }, [clearOverrides, t])

  const runImport = useCallback(async (choices?: Record<string, string>) => {
    if (!file) { setError(t('importCard.chooseFileFirst')); return }
    if (targetMode === 'current' && !projectId) { setError(t('importCard.noCurrentBookImportNew')); return }
    if (!choices && pendingOverrides.length > 0) return
    setImporting(true); setError('')
    try {
      const overrideReview: ImportDuplicateReviewEntry[] | undefined = choices
        ? pendingOverrides.map((dup) => ({ name: dup.name, existing_id: dup.existing_id, existing_version: dup.existing_version, choice: (choices[dup.name] ?? dup.suggested) as 'override' | 'keep' }))
        : undefined
      const result = await importCharacterCard(file, {
        targetMode,
        projectId: targetMode === 'current' ? projectId : undefined,
        bookTitle: targetMode === 'new_book' ? bookTitle.trim() : undefined,
        userCharacterName: preview?.user_placeholder_found ? userCharacterName.trim() : undefined,
        loreClassification: semanticClassification ? 'semantic' : 'heuristic',
        ...(choices ? { confirmOverrides: true, reviewPlanId, overrideReview } : {}),
      })
      if (result.pending_overrides?.length) {
        setPendingOverrides(result.pending_overrides)
        setReviewPlanId(result.review_plan_id || '')
        setNotice(choices && result.review_changed ? t('importCard.reviewChangedNotice') : '')
        return
      }
      toast.success(result.message || t('importCard.importSuccess', { name: result.name }))
      if (result.overridden?.length) toast.success(t('importCard.overriddenList', { names: result.overridden.join('、') }))
      if (result.skipped?.length) toast.info(t('importCard.skippedList', { names: result.skipped.join('、') }))
      await onImported(result, targetMode)
      onOpenChange(false)
      reset()
    } catch (e) {
      if (choices && e instanceof APIError && (e.code === 'api.characterCard.reviewExpired' || e.code === 'api.characterCard.reviewPlanRequired')) clearOverrides()
      const msg = e instanceof Error ? e.message : t('importCard.importFailed')
      setError(msg); toast.error(msg)
    } finally { setImporting(false) }
  }, [bookTitle, clearOverrides, file, onImported, onOpenChange, pendingOverrides, preview, projectId, reset, reviewPlanId, semanticClassification, t, targetMode, userCharacterName])

  return (
    <CharacterCardImportDialog
      open={open} workspace={workspace} currentBookName={currentBookName} novaDir={novaDir}
      file={file} preview={preview} targetMode={targetMode} bookTitle={bookTitle} userCharacterName={userCharacterName}
      semanticClassification={semanticClassification} previewing={previewing} importing={importing} error={error}
      fileInputRef={fileInputRef} onOpenChange={handleOpenChange} onFileSelected={handleFileSelected}
      onTargetModeChange={(m) => { setTargetMode(m); clearOverrides() }} onBookTitleChange={setBookTitle}
      onUserCharacterNameChange={setUserCharacterName} onSemanticClassificationChange={setSemanticClassification}
      onImport={() => runImport()} pendingOverrides={pendingOverrides} notice={notice}
      onConfirmOverrides={(choices) => runImport(choices)} onCancelOverrides={clearOverrides}
    />
  )
}

export function CharacterCardImportDialog(props: CharacterCardImportDialogProps) {
  const {
    open, workspace, currentBookName, novaDir, file, preview, targetMode, bookTitle, userCharacterName,
    semanticClassification, previewing, importing, error, fileInputRef, onOpenChange, onFileSelected,
    onTargetModeChange, onBookTitleChange, onUserCharacterNameChange, onSemanticClassificationChange,
    onImport, pendingOverrides, notice, onConfirmOverrides, onCancelOverrides,
  } = props
  const { t } = useTranslation()
  const hasPendingOverrides = pendingOverrides.length > 0
  const [overrideChoices, setOverrideChoices] = useState<Record<string, string>>({})
  useEffect(() => { setOverrideChoices(Object.fromEntries(pendingOverrides.map((d) => [d.name, d.suggested]))) }, [pendingOverrides])

  return (
    <>
      <input ref={fileInputRef} type="file" accept=".png,.json,application/json,image/png" className="hidden" onChange={(e) => void onFileSelected(e.target.files?.[0])} />
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="nova-panel w-[min(520px,calc(100vw-2rem))] max-w-[min(520px,calc(100vw-2rem))] rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]" aria-describedby="character-card-import-desc">
          <div className="border-b border-[var(--nova-border)] px-4 py-3">
            <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t('importCard.title')}</DialogTitle>
            <DialogDescription id="character-card-import-desc" className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('importCard.description')}</DialogDescription>
          </div>
          <div className="space-y-4 px-4 py-4 text-xs">
            <div className="flex min-w-0 items-center gap-2">
              <Button type="button" size="xs" variant="ghost" className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)]" onClick={() => fileInputRef.current?.click()} disabled={previewing || importing}>
                <Upload className="h-3.5 w-3.5" />{t('importCard.chooseFile')}
              </Button>
              <div className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{file ? file.name : t('importCard.noFile')}</div>
              {previewing ? <span className="shrink-0 text-[var(--nova-text-muted)]">{t('importCard.parsing')}</span> : null}
            </div>

            {preview ? (
              <div className="space-y-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
                <div className="truncate text-sm font-medium text-[var(--nova-text)]">{preview.name}</div>
                <div className="mt-1 flex flex-wrap items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">
                  <span>{t('importCard.enabledCount', { count: preview.enabled_entry_count })}</span>
                  <span>{t('importCard.disabledCount', { count: preview.disabled_entry_count })}</span>
                  <span>{t('importCard.residentCount', { count: preview.resident_entry_count, size: Math.ceil(preview.resident_entry_bytes / 1024) })}</span>
                  <span>{t('importCard.autoCount', { count: preview.auto_entry_count })}</span>
                  <span>{t('importCard.openingPresetCount', { count: preview.opening_preset_count })}</span>
                  {preview.opening_truncated_count > 0 ? <span>{t('importCard.openingTruncatedCount', { count: preview.opening_truncated_count })}</span> : null}
                  {preview.removed_runtime_entry_count > 0 ? <span>{t('importCard.removedRuntimeCount', { count: preview.removed_runtime_entry_count })}</span> : null}
                  {preview.sanitized_mixed_entry_count > 0 ? <span>{t('importCard.sanitizedMixedCount', { count: preview.sanitized_mixed_entry_count })}</span> : null}
                  {preview.will_import_cover ? <span>{t(targetMode === 'new_book' ? 'importCard.willImportBookAndLoreCover' : 'importCard.willImportLoreCover')}</span> : null}
                  {preview.user_placeholder_found ? <span>{t('importCard.willImportUser')}</span> : null}
                  {preview.tags?.map((tag) => <span key={tag} className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">{tag}</span>)}
                </div>
                <CompatibilityReport preview={preview} />
              </div>
            ) : null}

            {preview && hasPendingOverrides ? (
              <div className="space-y-2 rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/30 bg-[var(--nova-warning-bg)] px-3 py-2">
                <div>
                  <div className="text-xs font-medium text-[var(--nova-text)]">{t('importCard.overridesConfirmTitle')}</div>
                  <div className="mt-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.overridesConfirmHelp')}</div>
                  {notice ? <div className="mt-1 text-[11px] leading-4 text-[var(--nova-warning)]">{notice}</div> : null}
                </div>
                <ul className="space-y-2">
                  {pendingOverrides.map((dup, index) => (
                    <li key={`${dup.name}-${index}`} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2">
                      <div className="truncate text-xs font-medium text-[var(--nova-text)]">{dup.name}</div>
                      <div className="mt-1 grid grid-cols-2 gap-3 text-[11px] leading-4 text-[var(--nova-text-faint)]">
                        <div className="min-w-0"><div className="text-[var(--nova-text-muted)]">{t('importCard.overrideExisting')}</div><div className="break-words">{dup.existing_preview}</div></div>
                        <div className="min-w-0"><div className="text-[var(--nova-text-muted)]">{t('importCard.overrideIncoming')}</div><div className="break-words">{dup.incoming_preview}</div></div>
                      </div>
                      <div className="mt-2 flex gap-1.5">
                        {(['override', 'keep'] as const).map((choice) => (
                          <button key={choice} type="button" aria-pressed={overrideChoices[dup.name] === choice} className={`nova-nav-item h-7 flex-1 px-2 text-[11px] ${overrideChoices[dup.name] === choice ? 'is-active' : ''}`} onClick={() => setOverrideChoices((cur) => ({ ...cur, [dup.name]: choice }))} disabled={importing}>
                            {t(choice === 'override' ? 'importCard.overrideChoiceOverride' : 'importCard.overrideChoiceKeep')}
                          </button>
                        ))}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {preview ? (
              <div className="flex items-start justify-between gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
                <div className="min-w-0">
                  <div className="text-xs font-medium text-[var(--nova-text)]">{t('importCard.semanticClassification')}</div>
                  <div className="mt-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.semanticClassificationHint', { count: preview.uncertain_type_count || 0 })}</div>
                </div>
                <Switch checked={semanticClassification} onCheckedChange={onSemanticClassificationChange} disabled={importing} aria-label={t('importCard.semanticClassification')} />
              </div>
            ) : null}

            {file ? (
              <>
                <div className="grid grid-cols-2 gap-2 rounded-[var(--nova-radius)] bg-[var(--nova-surface)] p-1">
                  <button type="button" className={`nova-nav-item h-8 px-3 text-xs ${targetMode === 'current' ? 'is-active' : ''}`} onClick={() => onTargetModeChange('current')} disabled={!workspace || importing}>{t('importCard.importCurrent')}</button>
                  <button type="button" className={`nova-nav-item h-8 px-3 text-xs ${targetMode === 'new_book' ? 'is-active' : ''}`} onClick={() => onTargetModeChange('new_book')} disabled={importing}>{t('importCard.importNewBook')}</button>
                </div>
                {targetMode === 'current' ? (
                  <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[var(--nova-text-faint)]">
                    {t('importCard.currentBook')}<span className="text-[var(--nova-text-muted)]">{workspace ? currentBookName : t('workbench.noBook')}</span>
                  </div>
                ) : (
                  <div className="space-y-2">
                    <Input value={bookTitle} onChange={(e) => onBookTitleChange(e.target.value)} placeholder={preview?.name || t('importCard.newBookTitle')} className="nova-field w-full rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]" disabled={importing} />
                    <div className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('importCard.createIn', { dir: novaDir || t('importCard.novaDir') })}</div>
                  </div>
                )}
              </>
            ) : null}

            {preview?.user_placeholder_found ? (
              <div className="space-y-2">
                <Input value={userCharacterName} onChange={(e) => onUserCharacterNameChange(e.target.value)} placeholder={t('importCard.userCharacterName')} className="nova-field w-full rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]" disabled={importing} />
                <div className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.userCharacterHint')}</div>
              </div>
            ) : null}

            {preview?.resident_lore_warning ? (
              <div className="rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/25 bg-[var(--nova-warning-bg)] px-3 py-2 text-[11px] leading-4 text-[var(--nova-text-muted)]">
                {t('importCard.residentWarning', { size: Math.ceil(preview.resident_lore_bytes / 1024), threshold: preview.resident_lore_warning_threshold_kb })}
              </div>
            ) : null}

            {error ? <div className="rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[var(--nova-danger)]">{error}</div> : null}
          </div>
          <div className="flex items-center justify-end gap-2 border-t border-[var(--nova-border)] px-4 py-3">
            <Button type="button" size="xs" variant="ghost" className="nova-nav-item border border-transparent text-[var(--nova-text-muted)]" onClick={() => (hasPendingOverrides ? onCancelOverrides() : onOpenChange(false))} disabled={importing}>
              {t(hasPendingOverrides ? 'importCard.backToPreview' : 'common.cancel')}
            </Button>
            <Button type="button" size="xs" className="border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={() => (hasPendingOverrides ? onConfirmOverrides(overrideChoices) : onImport())} disabled={!file || !preview || previewing || importing}>
              {importing ? t('importCard.importing') : hasPendingOverrides ? t('importCard.confirmOverridesImport') : t('importCard.import')}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

export function CompatibilityReport({ preview }: { preview: Pick<CharacterCardPreview, 'compatibility'> }) {
  const { t } = useTranslation()
  const groups = [
    { key: 'capabilities', fields: preview.compatibility?.capabilities || [] },
    { key: 'sanitized', fields: preview.compatibility?.sanitized_runtime || [] },
    { key: 'discarded', fields: preview.compatibility?.discarded_extensions || [] },
  ].filter((g) => g.fields.length > 0)
  const warnings = preview.compatibility?.warnings || []
  if (groups.length === 0 && warnings.length === 0 && !preview.compatibility?.ignored_loading_rules) return null
  return (
    <div className="space-y-1 border-t border-[var(--nova-border)] pt-2 text-[11px] leading-5">
      {groups.map((g) => (
        <div key={g.key} className="flex min-w-0 gap-2">
          <span className="shrink-0 text-[var(--nova-text-muted)]">{t(`importCard.compat.${g.key}`)}</span>
          <span className="min-w-0 flex-1 text-[var(--nova-text-faint)]">{g.fields.map((f) => t(`importCard.compat.field.${f}`, { defaultValue: f })).join('、')}</span>
        </div>
      ))}
      {preview.compatibility?.ignored_loading_rules ? <div className="text-[var(--nova-text-faint)]">{t('importCard.compat.ignoredLoadingRules')}</div> : null}
      {warnings.map((w) => <div key={w} className="text-[var(--nova-warning)]">{t(`importCard.compat.warning.${w}`, { defaultValue: w })}</div>)}
    </div>
  )
}

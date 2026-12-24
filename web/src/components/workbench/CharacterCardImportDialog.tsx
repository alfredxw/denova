import { Upload } from 'lucide-react'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { importCharacterCard, previewCharacterCard, type CharacterCardImportResult, type CharacterCardPreview, type ImportDuplicatePreview, type ImportDuplicateReviewEntry } from '@/lib/api'
import { APIError } from '@/lib/api-client'
import { toast } from '@/lib/toast'

export type CharacterCardTargetMode = 'current' | 'new_book'

interface ImportState {
  file: File | null; preview: CharacterCardPreview | null; targetMode: CharacterCardTargetMode; bookTitle: string
  userCharacterName: string; semanticClassification: boolean; previewing: boolean; importing: boolean; error: string
  pendingOverrides: ImportDuplicatePreview[]; overrideChoices: Record<string, string>; reviewPlanId: string; notice: string
}

const INITIAL_STATE: ImportState = {
  file: null, preview: null, targetMode: 'new_book', bookTitle: '', userCharacterName: '', semanticClassification: true,
  previewing: false, importing: false, error: '', pendingOverrides: [], overrideChoices: {}, reviewPlanId: '', notice: '',
}
const FIELD_CLASS = 'nova-field w-full rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]'

/** Character-card import modal owning preview, duplicate override review, and import requests. */
export function CharacterCardImportModal({ open, onOpenChange, workspace, projectId, currentBookName, novaDir, onImported }: {
  open: boolean; onOpenChange: (open: boolean) => void; workspace: string; projectId: string; currentBookName: string; novaDir: string
  onImported: (result: CharacterCardImportResult, targetMode: CharacterCardTargetMode) => Promise<void>
}) {
  const { t } = useTranslation()
  const [state, setState] = useState<ImportState>(INITIAL_STATE)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const patch = (updates: Partial<ImportState>) => setState((cur) => ({ ...cur, ...updates }))
  const clearOverrides = () => patch({ pendingOverrides: [], overrideChoices: {}, reviewPlanId: '', notice: '' })
  const reset = () => { setState(INITIAL_STATE); if (fileInputRef.current) fileInputRef.current.value = '' }

  const handleFileSelected = async (selected: File | undefined) => {
    if (!selected) return
    setState({ ...INITIAL_STATE, file: selected, semanticClassification: state.semanticClassification, previewing: true })
    try {
      const preview = await previewCharacterCard(selected)
      patch({ preview, bookTitle: preview.name, userCharacterName: preview.user_placeholder_found ? t('importCard.defaultUserCharacterName') : '' })
    } catch (e) { patch({ error: e instanceof Error ? e.message : t('importCard.previewFailed') }) }
    finally { patch({ previewing: false }); if (fileInputRef.current) fileInputRef.current.value = '' }
  }

  const runImport = async (confirmingOverrides: boolean) => {
    const { file, preview, targetMode, bookTitle, userCharacterName, semanticClassification, pendingOverrides, overrideChoices, reviewPlanId } = state
    if (!file) { patch({ error: t('importCard.chooseFileFirst') }); return }
    if (targetMode === 'current' && !projectId) { patch({ error: t('importCard.noCurrentBookImportNew') }); return }
    if (!confirmingOverrides && pendingOverrides.length > 0) return
    patch({ importing: true, error: '' })
    try {
      const overrideReview: ImportDuplicateReviewEntry[] | undefined = confirmingOverrides
        ? pendingOverrides.map((d) => ({ name: d.name, existing_id: d.existing_id, existing_version: d.existing_version, choice: (overrideChoices[d.name] ?? d.suggested) as 'override' | 'keep' }))
        : undefined
      const result = await importCharacterCard(file, {
        targetMode, projectId: targetMode === 'current' ? projectId : undefined,
        bookTitle: targetMode === 'new_book' ? bookTitle.trim() : undefined,
        userCharacterName: preview?.user_placeholder_found ? userCharacterName.trim() : undefined,
        loreClassification: semanticClassification ? 'semantic' : 'heuristic',
        ...(confirmingOverrides ? { confirmOverrides: true, reviewPlanId, overrideReview } : {}),
      })
      if (result.pending_overrides?.length) {
        patch({
          pendingOverrides: result.pending_overrides, reviewPlanId: result.review_plan_id || '',
          overrideChoices: Object.fromEntries(result.pending_overrides.map((d) => [d.name, d.suggested])),
          notice: confirmingOverrides && result.review_changed ? t('importCard.reviewChangedNotice') : '',
        })
        return
      }
      toast.success(result.message || t('importCard.importSuccess', { name: result.name }))
      if (result.overridden?.length) toast.success(t('importCard.overriddenList', { names: result.overridden.join('、') }))
      if (result.skipped?.length) toast.info(t('importCard.skippedList', { names: result.skipped.join('、') }))
      await onImported(result, targetMode); onOpenChange(false); reset()
    } catch (e) {
      if (confirmingOverrides && e instanceof APIError && (e.code === 'api.characterCard.reviewExpired' || e.code === 'api.characterCard.reviewPlanRequired')) clearOverrides()
      const msg = e instanceof Error ? e.message : t('importCard.importFailed')
      patch({ error: msg }); toast.error(msg)
    } finally { patch({ importing: false }) }
  }

  const { file, preview, targetMode, bookTitle, userCharacterName, semanticClassification, previewing, importing, error, pendingOverrides, overrideChoices, notice } = state
  const hasPendingOverrides = pendingOverrides.length > 0
  const badges = preview ? [
    t('importCard.enabledCount', { count: preview.enabled_entry_count }), t('importCard.disabledCount', { count: preview.disabled_entry_count }),
    t('importCard.residentCount', { count: preview.resident_entry_count, size: Math.ceil(preview.resident_entry_bytes / 1024) }),
    t('importCard.autoCount', { count: preview.auto_entry_count }), t('importCard.openingPresetCount', { count: preview.opening_preset_count }),
    preview.opening_truncated_count > 0 && t('importCard.openingTruncatedCount', { count: preview.opening_truncated_count }),
    preview.removed_runtime_entry_count > 0 && t('importCard.removedRuntimeCount', { count: preview.removed_runtime_entry_count }),
    preview.sanitized_mixed_entry_count > 0 && t('importCard.sanitizedMixedCount', { count: preview.sanitized_mixed_entry_count }),
    preview.will_import_cover && t(targetMode === 'new_book' ? 'importCard.willImportBookAndLoreCover' : 'importCard.willImportLoreCover'),
    preview.user_placeholder_found && t('importCard.willImportUser'),
  ].filter((x): x is string => Boolean(x)) : []

  return (
    <>
      <input ref={fileInputRef} type="file" accept=".png,.json,application/json,image/png" className="hidden" onChange={(e) => void handleFileSelected(e.target.files?.[0])} />
      <Dialog open={open} onOpenChange={(next) => { onOpenChange(next); if (!next) reset(); else patch({ targetMode: 'new_book' }) }}>
        <DialogContent className="nova-panel w-[min(520px,calc(100vw-2rem))] max-w-[min(520px,calc(100vw-2rem))] rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]" aria-describedby="character-card-import-desc">
          <div className="border-b border-[var(--nova-border)] px-4 py-3">
            <DialogTitle className="text-sm font-semibold text-[var(--nova-text)]">{t('importCard.title')}</DialogTitle>
            <DialogDescription id="character-card-import-desc" className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('importCard.description')}</DialogDescription>
          </div>
          <div className="space-y-4 px-4 py-4 text-xs">
            <div className="flex min-w-0 items-center gap-2">
              <Button type="button" size="xs" variant="ghost" className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)]" onClick={() => fileInputRef.current?.click()} disabled={previewing || importing}><Upload className="h-3.5 w-3.5" />{t('importCard.chooseFile')}</Button>
              <div className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{file ? file.name : t('importCard.noFile')}</div>
              {previewing && <span className="shrink-0 text-[var(--nova-text-muted)]">{t('importCard.parsing')}</span>}
            </div>
            {preview && (
              <div className="space-y-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
                <div className="truncate text-sm font-medium text-[var(--nova-text)]">{preview.name}</div>
                <div className="mt-1 flex flex-wrap items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">
                  {badges.map((text, idx) => <span key={idx}>{text}</span>)}
                  {preview.tags?.map((tag) => <span key={tag} className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">{tag}</span>)}
                </div>
                <CompatibilityReport preview={preview} />
              </div>
            )}
            {preview && hasPendingOverrides && (
              <div className="space-y-2 rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/30 bg-[var(--nova-warning-bg)] px-3 py-2">
                <div>
                  <div className="text-xs font-medium text-[var(--nova-text)]">{t('importCard.overridesConfirmTitle')}</div>
                  <div className="mt-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.overridesConfirmHelp')}</div>
                  {notice && <div className="mt-1 text-[11px] leading-4 text-[var(--nova-warning)]">{notice}</div>}
                </div>
                <ul className="space-y-2">
                  {pendingOverrides.map((dup, idx) => (
                    <li key={`${dup.name}-${idx}`} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2">
                      <div className="truncate text-xs font-medium text-[var(--nova-text)]">{dup.name}</div>
                      <div className="mt-1 grid grid-cols-2 gap-3 text-[11px] leading-4 text-[var(--nova-text-faint)]">
                        <div className="min-w-0"><div className="text-[var(--nova-text-muted)]">{t('importCard.overrideExisting')}</div><div className="break-words">{dup.existing_preview}</div></div>
                        <div className="min-w-0"><div className="text-[var(--nova-text-muted)]">{t('importCard.overrideIncoming')}</div><div className="break-words">{dup.incoming_preview}</div></div>
                      </div>
                      <div className="mt-2 flex gap-1.5">
                        {(['override', 'keep'] as const).map((choice) => (
                          <button key={choice} type="button" aria-pressed={overrideChoices[dup.name] === choice} disabled={importing} className={`nova-nav-item h-7 flex-1 px-2 text-[11px] ${overrideChoices[dup.name] === choice ? 'is-active' : ''}`} onClick={() => patch({ overrideChoices: { ...overrideChoices, [dup.name]: choice } })}>
                            {t(choice === 'override' ? 'importCard.overrideChoiceOverride' : 'importCard.overrideChoiceKeep')}
                          </button>
                        ))}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            )}
            {preview && (
              <div className="flex items-start justify-between gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
                <div className="min-w-0"><div className="text-xs font-medium text-[var(--nova-text)]">{t('importCard.semanticClassification')}</div><div className="mt-1 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.semanticClassificationHint', { count: preview.uncertain_type_count || 0 })}</div></div>
                <Switch checked={semanticClassification} onCheckedChange={(v) => patch({ semanticClassification: v })} disabled={importing} aria-label={t('importCard.semanticClassification')} />
              </div>
            )}
            {file && (
              <>
                <div className="grid grid-cols-2 gap-2 rounded-[var(--nova-radius)] bg-[var(--nova-surface)] p-1">
                  {(['current', 'new_book'] as const).map((mode) => (
                    <button key={mode} type="button" className={`nova-nav-item h-8 px-3 text-xs ${targetMode === mode ? 'is-active' : ''}`} onClick={() => patch({ targetMode: mode, pendingOverrides: [], overrideChoices: {}, reviewPlanId: '', notice: '' })} disabled={(mode === 'current' && !workspace) || importing}>{t(mode === 'current' ? 'importCard.importCurrent' : 'importCard.importNewBook')}</button>
                  ))}
                </div>
                {targetMode === 'current' ? (
                  <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[var(--nova-text-faint)]">{t('importCard.currentBook')}<span className="text-[var(--nova-text-muted)]">{workspace ? currentBookName : t('workbench.noBook')}</span></div>
                ) : (
                  <div className="space-y-2">
                    <Input value={bookTitle} onChange={(e) => patch({ bookTitle: e.target.value })} placeholder={preview?.name || t('importCard.newBookTitle')} className={FIELD_CLASS} disabled={importing} />
                    <div className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('importCard.createIn', { dir: novaDir || t('importCard.novaDir') })}</div>
                  </div>
                )}
              </>
            )}
            {preview?.user_placeholder_found && (
              <div className="space-y-2">
                <Input value={userCharacterName} onChange={(e) => patch({ userCharacterName: e.target.value })} placeholder={t('importCard.userCharacterName')} className={FIELD_CLASS} disabled={importing} />
                <div className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('importCard.userCharacterHint')}</div>
              </div>
            )}
            {preview?.resident_lore_warning && <div className="rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/25 bg-[var(--nova-warning-bg)] px-3 py-2 text-[11px] leading-4 text-[var(--nova-text-muted)]">{t('importCard.residentWarning', { size: Math.ceil(preview.resident_lore_bytes / 1024), threshold: preview.resident_lore_warning_threshold_kb })}</div>}
            {error && <div className="rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[var(--nova-danger)]">{error}</div>}
          </div>
          <div className="flex items-center justify-end gap-2 border-t border-[var(--nova-border)] px-4 py-3">
            <Button type="button" size="xs" variant="ghost" className="nova-nav-item border border-transparent text-[var(--nova-text-muted)]" onClick={() => (hasPendingOverrides ? clearOverrides() : onOpenChange(false))} disabled={importing}>{t(hasPendingOverrides ? 'importCard.backToPreview' : 'common.cancel')}</Button>
            <Button type="button" size="xs" className="border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={() => void runImport(hasPendingOverrides)} disabled={!file || !preview || previewing || importing}>{t(importing ? 'importCard.importing' : hasPendingOverrides ? 'importCard.confirmOverridesImport' : 'importCard.import')}</Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

export function CompatibilityReport({ preview }: { preview: Pick<CharacterCardPreview, 'compatibility'> }) {
  const { t } = useTranslation()
  const c = preview.compatibility
  const groups = ([['capabilities', c?.capabilities ?? []], ['sanitized', c?.sanitized_runtime ?? []], ['discarded', c?.discarded_extensions ?? []]] as const).filter(([, fields]) => fields.length > 0)
  const warnings = c?.warnings || []
  if (!groups.length && !warnings.length && !c?.ignored_loading_rules) return null
  return (
    <div className="space-y-1 border-t border-[var(--nova-border)] pt-2 text-[11px] leading-5">
      {groups.map(([key, fields]) => (
        <div key={key} className="flex min-w-0 gap-2">
          <span className="shrink-0 text-[var(--nova-text-muted)]">{t(`importCard.compat.${key}`)}</span>
          <span className="min-w-0 flex-1 text-[var(--nova-text-faint)]">{fields.map((f) => t(`importCard.compat.field.${f}`, { defaultValue: f })).join('、')}</span>
        </div>
      ))}
      {c?.ignored_loading_rules && <div className="text-[var(--nova-text-faint)]">{t('importCard.compat.ignoredLoadingRules')}</div>}
      {warnings.map((w) => <div key={w} className="text-[var(--nova-warning)]">{t(`importCard.compat.warning.${w}`, { defaultValue: w })}</div>)}
    </div>
  )
}

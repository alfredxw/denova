import { useId } from 'react'
import { Plus, Sparkles, Star, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { SearchHighlightTextarea } from '@/components/common/SearchHighlightTextarea'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import type { DocumentReviewSnapshot } from '@/components/Editor/documentReviewAnchors'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { LoreContentEditor } from '@/features/lore/LoreContentEditor'
import { LoreDetailTabs } from '@/features/lore/LoreDetailTabs'
import { LoreIndexMemberships } from '@/features/lore/LoreIndexMemberships'
import { LoreRenameNotice } from '@/features/lore/LoreReferences'
import { LoreTagsInput } from '@/features/lore/LoreTagsInput'
import { IMPORTANCE_OPTIONS, LOAD_MODE_OPTIONS, loadModeDescription, LORE_RESIDENT_TOTAL_WARNING_BYTES, loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from '@/features/lore/options'
import { hasLoreProtagonistTag, splitLoreTags, toggleLoreProtagonistTag } from '@/features/lore/tags'
import { useLoreCategories } from '@/features/lore/use-lore-categories'
import { loreImageURL, type LoreItem, type LoreMaterial } from '@/lib/api'
import { isSaveShortcut } from '@/lib/keyboard'
import { cn } from '@/lib/utils'
import { newBookOpeningPreset, type BookOpeningPreset } from '../../story-helpers'
import { PresetEmptyState as EmptyState, PresetField as Field, presetIconActionClassName as iconActionClassName, presetInputClassName as inputClassName, PresetSelect } from '../preset-config/PresetEditorChrome'

export function LoreEditor({
  projectId, onInspectMaterial, draft, items, tagDraft, residentTotalBytes, searchQuery,
  setDraft, setTagDraft, onSave, onSelectItem, documentReview, documentReviewNavigationIntent, onPrepareReviewSnapshot, autoFocusContent,
}: {
  projectId: string; autoFocusContent?: boolean; onInspectMaterial?: (material: LoreMaterial) => void
  draft: LoreItem | null; items: LoreItem[]; tagDraft: string; residentTotalBytes: number; searchQuery?: string
  setDraft: (draft: LoreItem | null) => void; setTagDraft: (value: string) => void; onSave: () => void; onSelectItem: (id: string) => void
  documentReview?: DocumentReviewController; documentReviewNavigationIntent?: DocumentReviewNavigationIntent | null
  onPrepareReviewSnapshot?: () => Promise<DocumentReviewSnapshot>
}) {
  const { t } = useTranslation()
  const { categories } = useLoreCategories(projectId)
  const tagInputId = useId()
  if (!draft) return <EmptyState title={t('settingPanel.editor.noLoreSelected')} description={t('settingPanel.editor.noLoreSelectedDesc')} />

  const residentWarning = draft.enabled !== false && draft.load_mode === 'resident' && residentTotalBytes > LORE_RESIDENT_TOTAL_WARNING_BYTES
  const imageSrc = loreImageURL(projectId, draft)
  const protagonistActive = draft.type === 'character' && hasLoreProtagonistTag(splitLoreTags(tagDraft))
  const enabled = draft.enabled ?? true

  return (
    <LoreDetailTabs projectId={projectId} item={draft} onChange={setDraft} onInspectMaterial={onInspectMaterial}>
      <ScrollArea className="min-h-0 flex-1" viewportProps={{ className: 'md:[&>div]:h-full' }} role="region" aria-label={t('settingPanel.lore.editorScrollArea')}>
        <div className="@container/lore-detail flex min-h-full min-w-0 flex-col">
          <div className={cn('grid shrink-0 items-stretch gap-3 border-b px-3 py-2.5 sm:px-4', imageSrc && '@3xl/lore-detail:grid-cols-[minmax(0,1fr)_minmax(0,4fr)]')}>
            {imageSrc && (
              <ImagePreviewDialog src={imageSrc} title={draft.name || t('settingPanel.loreImage.current')} alt={draft.image?.alt_text || draft.name}>
                <button type="button" aria-label={t('settingPanel.loreImage.openPreview')} className="relative h-56 min-h-48 min-w-0 overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface-2)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring @3xl/lore-detail:h-full">
                  <img referrerPolicy="no-referrer" src={imageSrc} alt={draft.image?.alt_text || draft.name} className="absolute inset-0 h-full w-full object-contain" />
                </button>
              </ImagePreviewDialog>
            )}
            <div className="@container/lore-fields grid min-w-0 gap-1.5" role="group" aria-label={t('settingPanel.lore.metadata')}>
              <div data-slot="lore-primary-fields" className="grid min-w-0 grid-cols-2 gap-2 @lg/lore-fields:grid-cols-3 @3xl/lore-fields:grid-cols-[minmax(10rem,2fr)_repeat(5,minmax(0,1fr))]">
                <Field label={t('settingPanel.field.name')} className="col-span-2 @3xl/lore-fields:col-span-1">
                  <Input aria-label={t('settingPanel.field.name')} className={inputClassName} value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
                  <LoreRenameNotice items={items} id={draft.id} />
                </Field>
                <label className="grid min-w-0 gap-1.5">
                  <span className="text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.field.enabled')}</span>
                  <span className="flex h-8 w-full items-center justify-between gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 text-xs text-[var(--nova-text-muted)]">
                    <span className="truncate">{enabled ? t('settingPanel.enabled') : t('settingPanel.disabled')}</span>
                    <Switch checked={enabled} onCheckedChange={(next) => setDraft({ ...draft, enabled: next })} aria-label={enabled ? t('settingPanel.switch.disableStatus') : t('settingPanel.switch.enableStatus')} />
                  </span>
                </label>
                <PresetSelect size="sm" label={t('settingPanel.field.type')} value={draft.type} options={categories.map((c) => ({ value: c.id, label: c.name || loreTypeLabel(c.id, t) }))} onChange={(v) => setDraft({ ...draft, type: v as LoreItem['type'] })} />
                <PresetSelect size="sm" label={t('settingPanel.field.importance')} value={draft.importance} options={IMPORTANCE_OPTIONS.map((o) => ({ value: o.value, label: loreImportanceLabel(o.value, t) }))} onChange={(v) => setDraft({ ...draft, importance: v as LoreItem['importance'] })} />
                <PresetSelect size="sm" label={t('settingPanel.field.loadMode')} value={draft.load_mode || 'auto'} options={LOAD_MODE_OPTIONS.map((o) => ({ value: o.value, label: loreLoadModeLabel(o.value, t) }))} onChange={(v) => setDraft({ ...draft, load_mode: v as LoreItem['load_mode'] })} />
                <LoreIndexMemberships projectId={projectId} memberships={draft.index_memberships} onChange={(index_memberships) => setDraft({ ...draft, index_memberships })} />
              </div>
              <div data-slot="lore-secondary-fields" className="grid min-w-0 items-start gap-2 @lg/lore-fields:grid-cols-[minmax(10rem,0.8fr)_minmax(0,1.2fr)]">
                <Field label={t('settingPanel.field.tags')} htmlFor={tagInputId}>
                  <div className="flex min-w-0 items-center gap-1.5">
                    <LoreTagsInput key={draft.id} id={tagInputId} value={tagDraft} onChange={setTagDraft} suggestions={items.flatMap((i) => i.tags || [])} />
                    {draft.type === 'character' && (
                      <TooltipIconButton
                        label={t(protagonistActive ? 'loreWorkspace.unmarkProtagonist' : 'loreWorkspace.markProtagonist')}
                        variant="outline" size="icon" tooltipSide="bottom" aria-pressed={protagonistActive}
                        onClick={() => { const tags = toggleLoreProtagonistTag(splitLoreTags(tagDraft)); setDraft({ ...draft, tags }); setTagDraft(tags.join('，')) }}
                        className={cn(iconActionClassName, protagonistActive && 'border-[var(--nova-warning)] bg-[var(--nova-warning-bg)] text-[var(--nova-warning)] hover:bg-[var(--nova-warning-bg)] hover:text-[var(--nova-warning)]')}
                      >
                        <Star data-icon="inline-start" className={protagonistActive ? 'fill-current' : undefined} />
                      </TooltipIconButton>
                    )}
                  </div>
                </Field>
                <Field label={t('settingPanel.field.brief')}>
                  <SearchHighlightTextarea autoResize highlightQuery={searchQuery} className="nova-field min-h-14 resize-y text-xs leading-5 shadow-none focus-visible:ring-0" value={draft.brief_description || ''} onChange={(e) => setDraft({ ...draft, brief_description: e.target.value })} placeholder={t('settingPanel.placeholder.brief')} />
                </Field>
              </div>
              <div className="min-w-0 text-[11px] leading-4 text-[var(--nova-text-faint)]">
                {draft.load_mode === 'resident' ? t('settingPanel.lore.residentDesc') : loadModeDescription(draft.load_mode, t)}
                {residentWarning && <span className="ml-2 text-[var(--nova-warning)]">{t('settingPanel.lore.residentWarning', { size: Math.ceil(residentTotalBytes / 1024), threshold: LORE_RESIDENT_TOTAL_WARNING_BYTES / 1024 })}</span>}
              </div>
            </div>
          </div>
          <div className="flex min-h-[420px] min-w-0 flex-1 flex-col bg-[var(--nova-bg)]">
            <LoreContentEditor
              autoFocus={autoFocusContent} projectId={projectId} resourceKey={draft.id} onSelectItem={onSelectItem} items={items}
              value={draft.content || ''} onChange={(content) => setDraft({ ...draft, content })} highlightQuery={searchQuery} onSaveShortcut={onSave}
              review={documentReview && onPrepareReviewSnapshot ? { target: { kind: 'lore_item', id: draft.id, field: 'content' }, resourceLabel: draft.name, controller: documentReview, prepareSnapshot: onPrepareReviewSnapshot, navigationIntent: documentReviewNavigationIntent } : undefined}
              richAriaLabel={t('settingPanel.field.content')} sourceAriaLabel={t('settingPanel.field.content')}
              editorClassName="text-xs leading-5 [&_.tiptap]:min-h-0 [&_.tiptap]:min-w-0 [&_.tiptap]:flex-1 [&_.tiptap]:px-5 [&_.tiptap]:pb-4 [&_.tiptap]:pt-2 sm:[&_.tiptap]:px-6"
            />
          </div>
        </div>
      </ScrollArea>
    </LoreDetailTabs>
  )
}

export function OpeningPresetEditor({ presets, activeId, setActiveId, setPresets, onSave }: {
  presets: BookOpeningPreset[]; activeId: string; setActiveId: (id: string) => void; setPresets: (presets: BookOpeningPreset[]) => void; onSave: () => void
}) {
  const { t } = useTranslation()
  const activePreset = presets.find((p) => p.id === activeId) || presets[0] || null
  const updateActive = (patch: Partial<BookOpeningPreset>) => activePreset && setPresets(presets.map((p) => (p.id === activePreset.id ? { ...p, ...patch } : p)))

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto md:overflow-hidden">
      <div className="flex shrink-0 items-center justify-between gap-3 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 py-3">
        <div className="min-w-0">
          <div className="text-xs font-medium text-[var(--nova-text)]">{t('settingPanel.openingPreset.title')}</div>
          <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.openingPreset.description')}</div>
        </div>
        <Button className={iconActionClassName} variant="outline" size="sm" onClick={() => { const p = newBookOpeningPreset(t('settingPanel.openingPreset.defaultName', { number: presets.length + 1 })); setPresets([...presets, p]); setActiveId(p.id) }}>
          <Plus data-icon="inline-start" />{t('settingPanel.openingPreset.add')}
        </Button>
      </div>
      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <aside className="max-h-48 shrink-0 overflow-y-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface)] p-2 md:max-h-none md:w-56 md:border-b-0 md:border-r">
          {presets.length === 0 ? <div className="px-2 py-3 text-xs leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.openingPreset.empty')}</div> : (
            <div className="flex flex-col gap-1">
              {presets.map((preset) => (
                <button key={preset.id} type="button" onClick={() => setActiveId(preset.id)} className={`flex min-h-8 w-full items-center gap-2 rounded-md px-2 py-1 text-left text-xs transition ${activePreset?.id === preset.id ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
                  <Sparkles className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                  <span className="min-w-0 flex-1 truncate">{preset.title || t('settingPanel.openingPreset.untitled')}</span>
                </button>
              ))}
            </div>
          )}
        </aside>
        <div className="min-h-[420px] flex-1 p-4 md:min-h-0">
          {activePreset ? (
            <div className="flex h-full min-h-0 flex-col gap-3">
              <div className="flex items-end gap-3">
                <Field className="min-w-0 flex-1" label={t('settingPanel.openingPreset.name')}><Input className={inputClassName} value={activePreset.title} onChange={(e) => updateActive({ title: e.target.value })} placeholder={t('settingPanel.openingPreset.untitled')} /></Field>
                <Button className={iconActionClassName} variant="outline" size="icon" onClick={() => { const next = presets.filter((p) => p.id !== activePreset.id); setPresets(next); setActiveId(next[0]?.id || '') }} aria-label={t('settingPanel.openingPreset.delete')}><Trash2 data-icon="inline-start" /></Button>
              </div>
              <Textarea autoResize={false} className="nova-field min-h-0 flex-1 resize-none text-sm leading-7 shadow-none focus-visible:ring-0" value={activePreset.content} onChange={(e) => updateActive({ content: e.target.value })} placeholder={t('settingPanel.openingPreset.placeholder')} onKeyDown={(e) => { if (isSaveShortcut(e)) { e.preventDefault(); e.stopPropagation(); onSave() } }} />
            </div>
          ) : <EmptyState title={t('settingPanel.openingPreset.emptyTitle')} description={t('settingPanel.openingPreset.emptyDesc')} />}
        </div>
      </div>
    </div>
  )
}

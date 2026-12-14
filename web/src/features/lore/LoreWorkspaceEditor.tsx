import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { AtSign, BookMarked, ChevronDown, LibraryBig, SlidersHorizontal, Star, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { SearchHighlightTextarea } from '@/components/common/SearchHighlightTextarea'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { AutosaveStatusIndicator, type AutosaveStatus } from '@/components/forms/autosave-status'
import { MobilePaneTrigger } from '@/components/layout/mobile-pane-trigger'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import type { LoreItem } from '@/lib/api'
import { LoreContentEditor } from './LoreContentEditor'
import { LoreDetailTabs } from './LoreDetailTabs'
import { LoreIndexMemberships } from './LoreIndexMemberships'
import { LoreRenameNotice } from './LoreReferences'
import { LoreTagsInput } from './LoreTagsInput'
import { IMPORTANCE_OPTIONS, LOAD_MODE_OPTIONS, loreImportanceLabel, loreLoadModeLabel, loreTypeLabel } from './options'
import { hasLoreProtagonistTag, splitLoreTags, toggleLoreProtagonistTag } from './tags'
import { useLoreCategories } from './use-lore-categories'

interface LoreWorkspaceEditorProps {
  projectId: string; draft: LoreItem; items: LoreItem[]; tagDraft: string
  autosaveStatus: AutosaveStatus; autosaveError: string | null
  documentReview: DocumentReviewController; navigationIntent?: DocumentReviewNavigationIntent | null; highlightQuery?: string
  onDraftChange: (draft: LoreItem) => void; onSelectItem: (id: string) => void; onTagDraftChange: (value: string) => void
  onPrepareSnapshot: () => Promise<{ content: string; revision: string }>; onFlush: () => Promise<boolean>
  onDelete: (id: string) => Promise<boolean>; onOpenDirectory?: () => void; onOpenLibrary?: () => void
  onReferenceItem?: (id: string) => void; autoFocusContent?: boolean
}

/** Focused lore editor for the writing workspace; bulk/library operations stay on the full page. */
export function LoreWorkspaceEditor({
  projectId, draft, items, tagDraft, autosaveStatus, autosaveError, documentReview, navigationIntent, highlightQuery,
  onDraftChange, onSelectItem, onTagDraftChange, onPrepareSnapshot, onFlush, onDelete,
  onOpenDirectory, onOpenLibrary, onReferenceItem, autoFocusContent,
}: LoreWorkspaceEditorProps) {
  const { t } = useTranslation()
  const { categories } = useLoreCategories(projectId)
  const [metadataOpen, setMetadataOpen] = useState(false)
  const [deleteTarget, setDeleteTarget] = useState<{ id: string; name: string } | null>(null)
  const target = useMemo(() => ({ kind: 'lore_item' as const, id: draft.id, field: 'content' as const }), [draft.id])
  const protagonistTagActive = draft.type === 'character' && hasLoreProtagonistTag(splitLoreTags(tagDraft))
  const toggleProtagonistTag = () => {
    const tags = toggleLoreProtagonistTag(splitLoreTags(tagDraft))
    onDraftChange({ ...draft, tags })
    onTagDraftChange(tags.join('，'))
  }

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-bg)] text-[var(--nova-text)]">
      <div className="flex min-h-12 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
        {onOpenDirectory && <MobilePaneTrigger side="left" label={t('loreWorkspace.openDirectory')} onClick={onOpenDirectory} appearance="compact" />}
        <BookMarked className="h-4 w-4 shrink-0 text-[var(--nova-success)]" />
        <div className="min-w-0 flex-1">
          <LoreWorkspaceName key={draft.id} name={draft.name} items={items} id={draft.id} onChange={name => onDraftChange({ ...draft, name })} />
          <div className="flex min-w-0 items-center gap-1.5 px-1 text-[10px] text-[var(--nova-text-faint)]">
            <span>{categories.find(c => c.id === draft.type)?.name || loreTypeLabel(draft.type, t)}</span>
            <span aria-hidden>·</span>
            <span>{loreImportanceLabel(draft.importance, t)}</span>
            <span aria-hidden>·</span>
            <span>{loreLoadModeLabel(draft.load_mode, t)}</span>
          </div>
        </div>
        <AutosaveStatusIndicator status={autosaveStatus} error={autosaveError} onRetry={() => void onFlush()} />
        {onReferenceItem && <Button type="button" variant="ghost" size="icon-sm" onClick={() => onReferenceItem(draft.id)} aria-label={t('loreWorkspace.referenceAgent')}><AtSign /></Button>}
        {onOpenLibrary && <Button type="button" variant="ghost" size="icon-sm" onClick={onOpenLibrary} aria-label={t('loreWorkspace.openLibrary')}><LibraryBig /></Button>}
        <Button type="button" variant="ghost" size="icon-sm" disabled={autosaveStatus === 'saving'} onClick={() => setDeleteTarget({ id: draft.id, name: draft.name })}
          className="text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" aria-label={t('settingPanel.deleteLore')}><Trash2 /></Button>
      </div>

      <LoreDetailTabs projectId={projectId} item={draft} onChange={onDraftChange}>
        <Collapsible open={metadataOpen} onOpenChange={setMetadataOpen} className="@container/lore-metadata max-h-[50%] shrink-0 overflow-y-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
          <div className="flex min-w-0 items-center">
            <CollapsibleTrigger asChild>
              <button type="button" className="nova-nav-item group flex h-8 min-w-0 flex-1 items-center gap-2 px-3 text-left text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)]">
                <SlidersHorizontal className="h-3.5 w-3.5 shrink-0" />
                <span className="shrink-0">{t('loreWorkspace.metadata')}</span>
                <span className="hidden min-w-0 flex-1 truncate text-right text-[var(--nova-text-faint)] sm:block">{draft.brief_description || t('loreWorkspace.noBrief')}</span>
                <ChevronDown className="h-3.5 w-3.5 shrink-0 transition-transform group-data-[state=open]:rotate-180" />
              </button>
            </CollapsibleTrigger>
          </div>
          <CollapsibleContent className="grid min-w-0 gap-2 border-t border-[var(--nova-border)] px-4 py-3 @md/lore-metadata:grid-cols-2 @3xl/lore-metadata:grid-cols-4">
            <MetadataField label={t('settingPanel.field.enabled')}>
              <div className="flex h-8 items-center justify-between rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2">
                <span className="text-[11px] text-[var(--nova-text-muted)]">{t(draft.enabled === false ? 'settingPanel.disabled' : 'settingPanel.enabled')}</span>
                <Switch aria-label={t('settingPanel.field.enabled')} checked={draft.enabled !== false} onCheckedChange={enabled => onDraftChange({ ...draft, enabled })} />
              </div>
            </MetadataField>
            <MetaSelect label={t('settingPanel.field.type')} value={draft.type} onChange={type => onDraftChange({ ...draft, type: type as LoreItem['type'] })}
              options={categories.map(({ id: value, name }) => ({ value, label: name || loreTypeLabel(value, t) }))} />
            <MetaSelect label={t('settingPanel.field.importance')} value={draft.importance} onChange={importance => onDraftChange({ ...draft, importance: importance as LoreItem['importance'] })}
              options={IMPORTANCE_OPTIONS.map(({ value }) => ({ value, label: loreImportanceLabel(value, t) }))} />
            <MetaSelect label={t('settingPanel.field.loadMode')} value={draft.load_mode || 'auto'} onChange={load_mode => onDraftChange({ ...draft, load_mode: load_mode as LoreItem['load_mode'] })}
              options={LOAD_MODE_OPTIONS.map(({ value }) => ({ value, label: loreLoadModeLabel(value, t) }))} />
            <LoreIndexMemberships projectId={projectId} memberships={draft.index_memberships} onChange={index_memberships => onDraftChange({ ...draft, index_memberships })} />
            <MetadataField label={t('settingPanel.field.tags')} className="@md/lore-metadata:col-span-2">
              <div className="flex min-w-0 items-center gap-1.5">
                <LoreTagsInput key={draft.id} value={tagDraft} onChange={onTagDraftChange} suggestions={items.flatMap(item => item.tags || [])} />
                {draft.type === 'character' && (
                  <TooltipIconButton label={t(protagonistTagActive ? 'loreWorkspace.unmarkProtagonist' : 'loreWorkspace.markProtagonist')} variant="outline" size="icon" tooltipSide="bottom"
                    aria-pressed={protagonistTagActive} onClick={toggleProtagonistTag}
                    className={protagonistTagActive ? 'border-[var(--nova-warning)] bg-[var(--nova-warning-bg)] text-[var(--nova-warning)] hover:bg-[var(--nova-warning-bg)] hover:text-[var(--nova-warning)]' : undefined}>
                    <Star data-icon="inline-start" className={protagonistTagActive ? 'fill-current' : undefined} />
                  </TooltipIconButton>
                )}
              </div>
            </MetadataField>
            <MetadataField label={t('settingPanel.field.brief')} className="@md/lore-metadata:col-span-2">
              <SearchHighlightTextarea aria-label={t('settingPanel.field.brief')} autoResize highlightQuery={highlightQuery} value={draft.brief_description || ''}
                onChange={e => onDraftChange({ ...draft, brief_description: e.target.value })} className="nova-field min-h-8 text-xs" />
            </MetadataField>
          </CollapsibleContent>
        </Collapsible>

        <LoreContentEditor autoFocus={autoFocusContent} projectId={projectId} resourceKey={draft.id} onSelectItem={onSelectItem} items={items} value={draft.content || ''}
          onChange={content => onDraftChange({ ...draft, content })} onSaveShortcut={() => { void onFlush() }} highlightQuery={highlightQuery}
          review={{ target, resourceLabel: draft.name, controller: documentReview, prepareSnapshot: onPrepareSnapshot, navigationIntent }}
          richAriaLabel={t('loreWorkspace.contentLabel', { name: draft.name })} sourceAriaLabel={t('loreWorkspace.rawContentLabel', { name: draft.name })}
          editorClassName="bg-[var(--nova-bg)] text-sm leading-7 [&_.tiptap]:mx-auto [&_.tiptap]:min-h-full [&_.tiptap]:w-full [&_.tiptap]:max-w-[880px] [&_.tiptap]:px-6 [&_.tiptap]:py-8 md:[&_.tiptap]:px-10 md:[&_.tiptap]:py-10" />
      </LoreDetailTabs>
      <ConfirmDialog open={Boolean(deleteTarget)} onOpenChange={open => { if (!open) setDeleteTarget(null) }} title={t('settingPanel.deleteLore')}
        description={t('settingPanel.confirmDeleteLore', { name: deleteTarget?.name || '' })} confirmLabel={t('common.delete')} tone="danger"
        onConfirm={() => deleteTarget ? onDelete(deleteTarget.id) : false} />
    </div>
  )
}

function LoreWorkspaceName({ name, items, id, onChange }: { name: string; items: LoreItem[]; id: string; onChange: (name: string) => void }) {
  const { t } = useTranslation()
  const [editing, setEditing] = useState(false)
  const [value, setValue] = useState(name)
  const trigger = useRef<HTMLButtonElement>(null)
  const restoreFocus = useRef(false)
  const composing = useRef(false)
  useEffect(() => { if (!editing && restoreFocus.current) { trigger.current?.focus(); restoreFocus.current = false } }, [editing])
  const commit = () => { const next = value.trim(); if (next && next !== name) onChange(next); setEditing(false) }
  return editing ? (
    <>
      <Input autoFocus value={value} aria-label={t('settingPanel.field.name')} className="h-7 min-w-0 px-1 text-sm font-medium"
        onFocus={e => e.target.select()} onChange={e => setValue(e.target.value)} onBlur={commit}
        onCompositionStart={() => { composing.current = true }} onCompositionEnd={() => { composing.current = false }}
        onKeyDown={e => {
          if (composing.current || e.nativeEvent.isComposing || e.keyCode === 229) return
          if (e.key === 'Enter') { e.preventDefault(); restoreFocus.current = true; commit() }
          if (e.key === 'Escape') { e.preventDefault(); restoreFocus.current = true; setEditing(false) }
        }} />
      <LoreRenameNotice items={items} id={id} />
    </>
  ) : (
    <Button ref={trigger} type="button" variant="ghost" className="h-7 max-w-full min-w-0 justify-start px-1" aria-label={t('loreWorkspace.rename', { name })}
      onClick={() => { setValue(name); setEditing(true) }}>
      <span className="truncate">{name}</span>
    </Button>
  )
}

function MetadataField({ label, className = '', children }: { label: string; className?: string; children: ReactNode }) {
  return <div role="group" aria-label={label} className={`grid min-w-0 gap-1 text-[10px] text-[var(--nova-text-faint)] ${className}`}><span>{label}</span>{children}</div>
}

function MetaSelect({ label, value, options, onChange }: { label: string; value: string; options: Array<{ value: string; label: string }>; onChange: (v: string) => void }) {
  return (
    <MetadataField label={label}>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger aria-label={label} size="sm" className="nova-field w-full"><SelectValue /></SelectTrigger>
        <SelectContent><SelectGroup>{options.map(o => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectGroup></SelectContent>
      </Select>
    </MetadataField>
  )
}

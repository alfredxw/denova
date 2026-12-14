import { useEffect, useState } from 'react'
import { ArrowLeft, ArrowUpRight, FileCode2, Type } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { MarkdownContentEditorReview } from '@/components/Editor/MarkdownContentEditor'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { loreImageURL, type LoreItem } from '@/lib/api'
import { cn } from '@/lib/utils'
import { LoreMarkdownEditor } from './LoreMarkdownEditor'
import { LoreReferences } from './LoreReferences'
import { loreNameKey } from './lore-reference'
import { loreTypeLabel } from './options'
import { useLoreCategories } from './use-lore-categories'

/** One content editor for Lore across Writing and Game, including raw Markdown mode. */
export function LoreContentEditor({
  projectId, resourceKey, items, value, onChange, onSelectItem, onSaveShortcut, autoFocus,
  highlightQuery, review, richAriaLabel, sourceAriaLabel = richAriaLabel, className, editorClassName,
}: {
  projectId: string; resourceKey: string; items: LoreItem[]; value: string; onChange: (value: string) => void
  onSelectItem: (id: string) => void; onSaveShortcut?: () => void; autoFocus?: boolean; highlightQuery?: string
  review?: MarkdownContentEditorReview; richAriaLabel: string; sourceAriaLabel?: string; className?: string; editorClassName?: string
}) {
  const { t } = useTranslation(), { categories } = useLoreCategories(projectId)
  const [mode, setMode] = useState<'rich' | 'raw'>('rich'), [history, setHistory] = useState<string[]>([])
  useEffect(() => { setHistory([]) }, [projectId, resourceKey])
  const openRef = (name: string) => { console.info('[lore-reference] opened preview', { projectId, sourceId: resourceKey, name }); setHistory([name]) }
  const previewName = history.at(-1) || '', previewItem = previewName ? items.find(i => loreNameKey(i.name) === loreNameKey(previewName)) : undefined
  const previewImage = previewItem ? loreImageURL(projectId, previewItem) : ''

  return (
    <div className={cn('flex min-h-0 min-w-0 flex-1 bg-[var(--nova-bg)] p-2 sm:p-3', className)}>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-bg)]">
        <div className="flex min-h-9 shrink-0 flex-wrap items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1">
          <div role="group" aria-label={t('settingPanel.field.content')} className="inline-flex shrink-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0.5">
            {([['rich', Type, 'settingPanel.editor.contentModeRich'], ['raw', FileCode2, 'common.raw']] as const).map(([key, Icon, labelKey]) => (
              <button key={key} type="button" onClick={() => setMode(key)} aria-pressed={mode === key} className={cn('nova-nav-item inline-flex h-5 items-center gap-1 rounded px-1.5 text-[10px]', mode === key ? 'is-active' : 'text-[var(--nova-text-muted)]')}><Icon className="h-3 w-3" />{t(labelKey)}</button>
            ))}
          </div>
          <span className="text-xs text-muted-foreground">{t('lore.references.hint')}</span>
        </div>
        <LoreMarkdownEditor key={resourceKey} projectId={projectId} items={items} onOpenReference={openRef} mode={mode === 'raw' ? 'source' : 'rich'} value={value} onChange={onChange} onSaveShortcut={onSaveShortcut} autoFocus={autoFocus} highlightQuery={highlightQuery} review={review} inlineEdit={{ mode: 'lore', loreItems: items }} aria-label={mode === 'raw' ? sourceAriaLabel : richAriaLabel} className={cn('flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto', editorClassName)} />
        <LoreReferences items={items} id={resourceKey} content={value} onOpen={openRef} />
      </div>
      <Sheet open={history.length > 0} onOpenChange={open => { if (!open) setHistory([]) }}>
        <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-2xl" data-testid="lore-reference-preview">
          <SheetHeader className="shrink-0 border-b pr-12">
            {history.length > 1 && <Button variant="ghost" size="sm" className="self-start" onClick={() => setHistory(h => h.slice(0, -1))}><ArrowLeft data-icon="inline-start" />{t('lore.references.back')}</Button>}
            <SheetTitle className="break-words">{previewItem?.name || previewName}</SheetTitle>
            <SheetDescription>{t('lore.references.previewHint')}</SheetDescription>
            {previewItem && <Button variant="outline" size="sm" className="self-start" onClick={() => { console.info('[lore-reference] navigating to item', { projectId, itemId: previewItem.id }); setHistory([]); onSelectItem(previewItem.id) }}><ArrowUpRight data-icon="inline-start" />{t('lore.references.openItem')}</Button>}
          </SheetHeader>
          {previewItem ? (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" key={previewName}>
              <div className="flex flex-col gap-3 p-4">
                <div className="flex flex-wrap gap-1">
                  <Badge variant="secondary">{categories.find(c => c.id === previewItem.type)?.name || loreTypeLabel(previewItem.type, t)}</Badge>
                  {!previewItem.enabled && <Badge variant="outline">{t('lore.references.disabled')}</Badge>}
                  {previewItem.tags.map(tag => <Badge key={tag} variant="outline">{tag}</Badge>)}
                </div>
                {previewItem.brief_description && <p className="whitespace-pre-wrap break-words text-sm text-muted-foreground">{previewItem.brief_description}</p>}
                {previewImage && <img src={previewImage} alt={previewItem.image?.alt_text || previewItem.name} referrerPolicy="no-referrer" className="max-h-64 max-w-full self-start rounded-md object-contain" />}
              </div>
              {previewItem.content ? <LoreMarkdownEditor projectId={projectId} mode="rich" value={previewItem.content} onChange={() => {}} readOnly items={items} onOpenReference={target => setHistory(h => [...h, target])} aria-label={t('lore.references.content', { name: previewItem.name })} className="px-4 pb-4 [&_.tiptap]:outline-none" /> : <p className="p-4 text-sm text-muted-foreground">{t('lore.references.emptyContent')}</p>}
              <LoreReferences items={items} id={previewItem.id} content={previewItem.content} onOpen={target => setHistory(h => [...h, target])} />
            </div>
          ) : <p role="status" className="p-4 text-sm text-destructive">{t('lore.references.missing', { name: previewName })}</p>}
        </SheetContent>
      </Sheet>
    </div>
  )
}

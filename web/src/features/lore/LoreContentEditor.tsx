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

interface LoreContentEditorProps {
  projectId: string; resourceKey: string; items: LoreItem[]; value: string; onChange: (value: string) => void
  onSelectItem: (id: string) => void; onSaveShortcut?: () => void; autoFocus?: boolean; highlightQuery?: string
  review?: MarkdownContentEditorReview; richAriaLabel: string; sourceAriaLabel?: string; className?: string; editorClassName?: string
}

/** One content editor for Lore across Writing and Game, including raw Markdown mode. */
export function LoreContentEditor({
  projectId, resourceKey, items, value, onChange, onSelectItem, onSaveShortcut, autoFocus,
  highlightQuery, review, richAriaLabel, sourceAriaLabel = richAriaLabel, className, editorClassName,
}: LoreContentEditorProps) {
  const { t } = useTranslation()
  const [mode, setMode] = useState<'rich' | 'raw'>('rich')
  const [history, setHistory] = useState<string[]>([])
  useEffect(() => { setHistory([]) }, [projectId, resourceKey])
  const openReference = (name: string) => { console.info('[lore-reference] opened preview', { projectId, sourceId: resourceKey, name }); setHistory([name]) }

  return (
    <div className={cn('flex min-h-0 min-w-0 flex-1 bg-[var(--nova-bg)] p-2 sm:p-3', className)}>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-bg)]">
        <div className="flex min-h-9 shrink-0 flex-wrap items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1">
          <div role="group" aria-label={t('settingPanel.field.content')} className="inline-flex shrink-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0.5">
            {([['rich', Type, 'settingPanel.editor.contentModeRich'], ['raw', FileCode2, 'common.raw']] as const).map(([key, Icon, labelKey]) => (
              <button key={key} type="button" onClick={() => setMode(key)} aria-pressed={mode === key}
                className={cn('nova-nav-item inline-flex h-5 items-center gap-1 rounded px-1.5 text-[10px]', mode === key ? 'is-active' : 'text-[var(--nova-text-muted)]')}>
                <Icon className="h-3 w-3" />{t(labelKey)}
              </button>
            ))}
          </div>
          <span className="text-xs text-muted-foreground">{t('lore.references.hint')}</span>
        </div>
        <LoreMarkdownEditor projectId={projectId} items={items} onOpenReference={openReference} key={resourceKey}
          mode={mode === 'raw' ? 'source' : 'rich'} value={value} onChange={onChange} onSaveShortcut={onSaveShortcut}
          autoFocus={autoFocus} highlightQuery={highlightQuery} review={review} inlineEdit={{ mode: 'lore', loreItems: items }}
          aria-label={mode === 'raw' ? sourceAriaLabel : richAriaLabel}
          className={cn('flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto', editorClassName)} />
        <LoreReferences items={items} id={resourceKey} content={value} onOpen={openReference} />
      </div>
      <LoreReferencePreview projectId={projectId} items={items} history={history} onHistoryChange={setHistory} onSelectItem={onSelectItem} />
    </div>
  )
}

function LoreReferencePreview({ projectId, items, history, onHistoryChange, onSelectItem }: {
  projectId: string; items: LoreItem[]; history: string[]; onHistoryChange: (history: string[]) => void; onSelectItem: (id: string) => void
}) {
  const { t } = useTranslation()
  const { categories } = useLoreCategories(projectId)
  const name = history.at(-1) || ''
  const item = items.find(i => loreNameKey(i.name) === loreNameKey(name))
  const open = (target: string) => onHistoryChange([...history, target])
  const image = item ? loreImageURL(projectId, item) : ''
  return (
    <Sheet open={history.length > 0} onOpenChange={next => { if (!next) onHistoryChange([]) }}>
      <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-2xl" data-testid="lore-reference-preview">
        <SheetHeader className="shrink-0 border-b pr-12">
          {history.length > 1 && <Button variant="ghost" size="sm" className="self-start" onClick={() => onHistoryChange(history.slice(0, -1))}><ArrowLeft data-icon="inline-start" />{t('lore.references.back')}</Button>}
          <SheetTitle className="break-words">{item?.name || name}</SheetTitle>
          <SheetDescription>{t('lore.references.previewHint')}</SheetDescription>
          {item && (
            <Button variant="outline" size="sm" className="self-start" onClick={() => { console.info('[lore-reference] navigating to item', { projectId, itemId: item.id }); onHistoryChange([]); onSelectItem(item.id) }}>
              <ArrowUpRight data-icon="inline-start" />{t('lore.references.openItem')}
            </Button>
          )}
        </SheetHeader>
        {item ? (
          <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" key={name}>
            <div className="flex flex-col gap-3 p-4">
              <div className="flex flex-wrap gap-1">
                <Badge variant="secondary">{categories.find(c => c.id === item.type)?.name || loreTypeLabel(item.type, t)}</Badge>
                {!item.enabled && <Badge variant="outline">{t('lore.references.disabled')}</Badge>}
                {item.tags.map(tag => <Badge key={tag} variant="outline">{tag}</Badge>)}
              </div>
              {item.brief_description && <p className="whitespace-pre-wrap break-words text-sm text-muted-foreground">{item.brief_description}</p>}
              {image && <img src={image} alt={item.image?.alt_text || item.name} referrerPolicy="no-referrer" className="max-h-64 max-w-full self-start rounded-md object-contain" />}
            </div>
            {item.content
              ? <LoreMarkdownEditor projectId={projectId} mode="rich" value={item.content} onChange={() => {}} readOnly items={items} onOpenReference={open} aria-label={t('lore.references.content', { name: item.name })} className="px-4 pb-4 [&_.tiptap]:outline-none" />
              : <p className="p-4 text-sm text-muted-foreground">{t('lore.references.emptyContent')}</p>}
            <LoreReferences items={items} id={item.id} content={item.content} onOpen={open} />
          </div>
        ) : <p role="status" className="p-4 text-sm text-destructive">{t('lore.references.missing', { name })}</p>}
      </SheetContent>
    </Sheet>
  )
}

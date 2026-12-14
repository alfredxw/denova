import { useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import type { LoreItem } from '@/lib/api'
import { loreNameKey, loreReferenceNames } from './lore-reference'

export const useLoreBacklinks = (items: LoreItem[], name: string, id: string) =>
  useMemo(() => items.filter(i => i.id !== id && loreReferenceNames(i.content).some(r => loreNameKey(r) === loreNameKey(name))), [items, name, id])

/** Warn before editing the name; renaming intentionally does not rewrite user prose. */
export function LoreRenameNotice({ items, id }: { items: LoreItem[]; id: string }) {
  const { t } = useTranslation()
  const backlinks = useLoreBacklinks(items, items.find(i => i.id === id)?.name || '', id)
  return backlinks.length > 0 ? <p className="text-xs text-muted-foreground" role="note">{t('lore.references.renameNotice', { count: backlinks.length })}</p> : null
}

export function LoreReferences({ items, id, content, onOpen }: { items: LoreItem[]; id: string; content: string; onOpen: (name: string) => void }) {
  const { t } = useTranslation()
  const incoming = useLoreBacklinks(items, items.find(i => i.id === id)?.name || '', id)
  const outgoing = useMemo(() => loreReferenceNames(content), [content])
  return (
    <Collapsible className="shrink-0 border-t" data-testid="lore-references">
      <CollapsibleTrigger asChild>
        <Button variant="ghost" className="w-full justify-between" size="sm">
          {t('lore.references.summary', { outgoing: outgoing.length, incoming: incoming.length })}<ChevronDown data-icon="inline-end" />
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="max-h-48 overflow-y-auto px-3 pb-3">
        {([['outgoing', outgoing], ['incoming', incoming.map(i => i.name)]] as const).map(([key, names]) => (
          <div key={key} className="flex flex-col gap-1 py-1">
            <p className="text-xs text-muted-foreground">{t(`lore.references.${key}`)}</p>
            {!names.length ? <p className="text-xs text-muted-foreground">{t('lore.references.empty')}</p> : (
              <div className="flex flex-wrap gap-1">
                {names.map(name => (
                  <Button key={name} size="sm" variant="outline" className="h-auto max-w-full whitespace-normal break-words" onClick={() => onOpen(name)}>
                    {name}{!items.some(i => loreNameKey(i.name) === loreNameKey(name)) && <span className="text-destructive">{t('lore.references.missingLabel')}</span>}
                  </Button>
                ))}
              </div>
            )}
          </div>
        ))}
      </CollapsibleContent>
    </Collapsible>
  )
}

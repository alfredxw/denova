import { useEffect, useMemo, useState } from 'react'
import { SlidersHorizontal, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { LoreItem } from '@/lib/api'
import { EMPTY_LORE_FILTERS, loreTagFilterValue, type LoreFilters } from './lore-filters'
import { IMPORTANCE_OPTIONS, LOAD_MODE_OPTIONS } from './options'
import { LORE_PROTAGONIST_TAG } from './tags'
import { useLoreCategories } from './use-lore-categories'

interface LoreFilterProps { projectId: string; filters: LoreFilters; onChange: (filters: LoreFilters) => void }

/** Shared Select wrapper across Lore editors, dialogs, and filters. */
export function LoreSelect({ value, onValueChange, options, label, id, placeholder, disabled, triggerClassName, triggerSize, contentProps, itemClassName }: {
  value: string; onValueChange: (v: string) => void; options: ReadonlyArray<{ value: string; label: string }>
  label?: string; id?: string; placeholder?: string; disabled?: boolean; triggerClassName?: string; triggerSize?: 'sm' | 'default'; contentProps?: Record<string, unknown>; itemClassName?: string
}) {
  return (
    <Select value={value} onValueChange={onValueChange} disabled={disabled}>
      <SelectTrigger id={id} size={triggerSize} className={triggerClassName} aria-label={label}><SelectValue placeholder={placeholder} /></SelectTrigger>
      <SelectContent {...contentProps}><SelectGroup>{options.map(o => <SelectItem key={o.value} value={o.value} className={itemClassName}>{o.label}</SelectItem>)}</SelectGroup></SelectContent>
    </Select>
  )
}

/** Both library views edit the owner's conditions; tag choices always use the full catalog. */
export function LoreFiltersButton({ projectId, items, filters, onChange, presentation = 'label' }: LoreFilterProps & { items: LoreItem[]; presentation?: 'icon' | 'label' }) {
  const { t } = useTranslation(), { sections, isSuccess } = useLoreCategories(projectId), [tagQuery, setTagQuery] = useState('')
  useEffect(() => { if (isSuccess && filters.category !== 'all' && !sections.some(s => s.id === filters.category)) onChange({ ...filters, category: 'all' }) }, [isSuccess, sections, filters, onChange])
  const active = Object.values(filters).some(v => v !== 'all')
  const tags = useMemo(() => {
    const counts = new Map<string, number>()
    for (const item of items) for (const tag of new Set((item.tags || []).map(loreTagFilterValue))) counts.set(tag, (counts.get(tag) || 0) + 1)
    return [...counts].sort(([a], [b]) => a.localeCompare(b))
  }, [items])
  const tagLabel = (tag: string) => (tag === LORE_PROTAGONIST_TAG ? t('lore.library.protagonist') : tag)
  const toggleTag = (tag: string) => {
    const cur = Array.isArray(filters.tags) ? filters.tags : [], next = cur.includes(tag) ? cur.filter(v => v !== tag) : [...cur, tag]
    onChange({ ...filters, tags: next.length ? next : 'all' })
  }
  const selects = [
    ['category', t('lore.library.category'), filters.category, [{ value: 'all', label: t('lore.library.allCategories') }, ...sections.map(s => ({ value: s.id, label: s.name || t(s.labelKey) }))]],
    ['loadMode', t('settingPanel.field.loadMode'), filters.loadMode, [{ value: 'all', label: t('lore.filters.allLoadModes') }, ...LOAD_MODE_OPTIONS.map(({ value }) => ({ value, label: t(`lore.loadMode.${value}`) }))]],
    ['enabled', t('lore.filters.enabled'), filters.enabled, (['all', 'enabled', 'disabled'] as const).map(value => ({ value, label: t(`lore.filters.enabled.${value}`) }))],
    ['importance', t('settingPanel.field.importance'), filters.importance, [{ value: 'all', label: t('lore.filters.allImportance') }, ...IMPORTANCE_OPTIONS.map(({ value }) => ({ value, label: t(`lore.importance.${value}`) }))]],
    ['cover', t('lore.library.coverFilter'), filters.cover, (['all', 'with', 'without'] as const).map(value => ({ value, label: t(`lore.library.cover.${value}`) })), 'col-span-2'],
  ] as const

  return (
    <Popover onOpenChange={() => setTagQuery('')}>
      <PopoverTrigger asChild><Button size={presentation === 'icon' ? 'icon-sm' : 'sm'} variant={active ? 'secondary' : 'outline'} aria-label={t('lore.filters.open')} title={t('lore.filters.open')}><SlidersHorizontal data-icon="inline-start" />{presentation === 'label' && t('lore.filters.open')}</Button></PopoverTrigger>
      <PopoverContent align="end" aria-label={t('lore.filters.title')} className="w-[min(24rem,calc(100vw-1rem))] max-h-[min(80vh,var(--radix-popover-content-available-height))] overflow-y-auto p-4">
        <div className="flex items-center justify-between gap-2"><span className="font-medium">{t('lore.filters.title')}</span><Button variant="ghost" size="sm" disabled={!active} onClick={() => onChange(EMPTY_LORE_FILTERS)}>{t('lore.library.clearFilters')}</Button></div>
        <FieldGroup className="grid grid-cols-2 gap-3">
          {selects.map(([key, label, value, options, className]) => (
            <Field key={key} className={className}><FieldLabel>{label}</FieldLabel><LoreSelect label={label} value={value} options={options} triggerClassName="w-full min-w-0" onValueChange={v => onChange({ ...filters, [key]: v })} /></Field>
          ))}
          <FieldSet className="col-span-2 min-w-0 gap-2">
            <FieldLegend variant="label">{t('settingPanel.field.tags')}</FieldLegend><FieldDescription>{t('lore.filters.tagsHint')}</FieldDescription>
            <Input value={tagQuery} onChange={e => setTagQuery(e.target.value)} placeholder={t('lore.filters.searchTags')} aria-label={t('lore.filters.searchTags')} />
            <FieldGroup className="max-h-40 gap-1 overflow-y-auto">
              <FieldLabel className="w-full cursor-pointer py-1"><Checkbox checked={filters.tags === 'untagged'} onCheckedChange={c => onChange({ ...filters, tags: c ? 'untagged' : 'all' })} />{t('lore.filters.untagged')}</FieldLabel>
              {tags.filter(([tag]) => `${tag} ${tagLabel(tag)}`.toLocaleLowerCase().includes(tagQuery.trim().toLocaleLowerCase())).map(([tag, count]) => (
                <FieldLabel key={tag} className="w-full min-w-0 cursor-pointer py-1"><Checkbox checked={Array.isArray(filters.tags) && filters.tags.includes(tag)} onCheckedChange={() => toggleTag(tag)} /><span className="min-w-0 flex-1 break-all">{tagLabel(tag)}</span><span className="text-muted-foreground">{count}</span></FieldLabel>
              ))}
            </FieldGroup>
          </FieldSet>
        </FieldGroup>
      </PopoverContent>
    </Popover>
  )
}

/** Removable conditions remain visible after the popover closes, including an empty result. */
export function LoreFilterSummary({ projectId, filters, onChange, query, onQueryChange, matched, total }: LoreFilterProps & { query: string; onQueryChange: (query: string) => void; matched: number; total: number }) {
  const { t } = useTranslation(), { sections } = useLoreCategories(projectId)
  const chips: Array<{ id: string; label: string; clear: () => void }> = [
    ...(query.trim() ? [{ id: 'query', label: t('lore.filters.searchChip', { query }), clear: () => onQueryChange('') }] : []),
    ...([
      ['category', filters.category !== 'all' ? (sections.find(s => s.id === filters.category)?.name || t(`lore.type.${filters.category}`)) : ''],
      ['loadMode', filters.loadMode !== 'all' ? t(`lore.loadMode.${filters.loadMode}`) : ''],
      ['enabled', filters.enabled !== 'all' ? t(`lore.filters.enabled.${filters.enabled}`) : ''],
      ['importance', filters.importance !== 'all' ? t(`lore.importance.${filters.importance}`) : ''],
      ['cover', filters.cover !== 'all' ? t(`lore.library.cover.${filters.cover}`) : ''],
      ['tags', filters.tags === 'untagged' ? t('lore.filters.untagged') : ''],
    ] as const).flatMap(([id, label]) => (label ? [{ id, label, clear: () => onChange({ ...filters, [id]: 'all' }) }] : [])),
    ...(Array.isArray(filters.tags) ? filters.tags.map(tag => ({
      id: `tag:${tag}`, label: t('lore.filters.tagChip', { tag: tag === LORE_PROTAGONIST_TAG ? t('lore.library.protagonist') : tag }),
      clear: () => { const next = (filters.tags as string[]).filter(v => v !== tag); onChange({ ...filters, tags: next.length ? next : 'all' }) },
    })) : []),
  ]
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-1.5" aria-label={t('lore.filters.active')}>
      <span className="text-xs text-muted-foreground" aria-live="polite">{t('lore.filters.results', { matched, total })}</span>
      {chips.map(chip => <Badge asChild variant="secondary" key={chip.id} className="h-6 min-w-0 max-w-full"><button type="button" onClick={chip.clear} title={chip.label} aria-label={t('lore.filters.remove', { filter: chip.label })}><span className="truncate">{chip.label}</span><X data-icon="inline-end" className="shrink-0" /></button></Badge>)}
      {chips.length > 0 && <Button variant="ghost" size="sm" onClick={() => { onChange(EMPTY_LORE_FILTERS); onQueryChange('') }}>{t('lore.library.clearFilters')}</Button>}
    </div>
  )
}

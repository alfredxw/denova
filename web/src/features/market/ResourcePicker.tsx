import { useEffect, useId, useState, type ReactNode } from 'react'
import { Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ThemedMarkdownRenderer } from '@/components/common/MarkdownRenderer'
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Empty, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldContent, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet, FieldTitle } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { dependencySelection, exchange, isCollectionKind, resourceKinds, type ExportResource, type PackagePreview, type ResourceKind } from './api'

export function MarketSelect({ value, onChange, options, id, ariaLabel, placeholder, disabled, className = 'w-full' }: {
  value?: string; onChange: (v: string) => void; options: Array<{ value: string; label: string }>; id?: string; ariaLabel?: string; placeholder?: string; disabled?: boolean; className?: string
}) {
  return <Select value={value} onValueChange={onChange} disabled={disabled}><SelectTrigger id={id} aria-label={ariaLabel} className={className}><SelectValue placeholder={placeholder} /></SelectTrigger><SelectContent><SelectGroup>{options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectGroup></SelectContent></Select>
}

type ResourceFiles = { items?: { id: string; name: string; brief_description?: string }[]; files: { path: string; bytes: number }[]; content?: string; path?: string; truncated: boolean; binary: boolean }

function readableContent(r: ResourceFiles): string | undefined {
  if (!r.path || r.binary || r.truncated) return
  if (/\.(md|txt)$/i.test(r.path)) return r.content?.replace(/^---\r?\n[\s\S]*?\r?\n---\r?\n/, '')
  if (!r.path.endsWith('.json')) return
  try {
    const v = JSON.parse(r.content || '')
    if (typeof v?.content === 'string') return v.content
    if (typeof v?.prompt === 'string') return v.prompt
    if (Array.isArray(v?.slots)) return v.slots.map((s: { name?: string; content?: string }) => typeof s.content === 'string' ? `${s.name ? `### ${s.name}\n\n` : ''}${s.content}` : '').filter(Boolean).join('\n\n') || undefined
  } catch { /* A truncated or non-JSON file is still readable as source. */ }
}

export function ResourcePreview({ previewID, candidateID, resourceID }: { previewID: string; candidateID: string; resourceID: string }) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState(''), [itemID, setItemID] = useState(''), [query, setQuery] = useState(''), [result, setResult] = useState<ResourceFiles>(), [error, setError] = useState('')

  useEffect(() => {
    let alive = true; setResult(undefined); setError('')
    const qs = new URLSearchParams({ candidate_id: candidateID, resource_id: resourceID, path: selected, item_id: itemID })
    void exchange<ResourceFiles>(`/previews/${previewID}/files?${qs}`).then((v) => {
      if (!alive) return
      if (!selected && v.files.length) { if (v.items?.length) setItemID(v.items[0].id); setSelected(v.files.find((f) => f.path === 'SKILL.md')?.path || v.files[0].path) }
      else setResult(v)
    }).catch((cause) => { console.error('[market] failed to read resource preview', cause); if (alive) setError(t('market.errors.operationFailed')) })
    return () => { alive = false }
  }, [previewID, candidateID, resourceID, selected, itemID, t])

  if (error) return <p role="alert" className="text-sm text-destructive">{error}</p>
  if (!result) return <p role="status" className="text-sm text-muted-foreground">{t('market.contents.loading')}</p>
  const content = readableContent(result)
  const visibleItems = result.items?.filter((i) => `${i.name} ${i.brief_description || ''}`.toLocaleLowerCase().includes(query.trim().toLocaleLowerCase()))
  const source = <pre className="max-h-96 overflow-auto whitespace-pre-wrap rounded-md bg-muted p-3 text-xs [overflow-wrap:anywhere]">{result.content}</pre>

  return <div className="min-w-0 space-y-3">
    {result.items && <div className="space-y-2">
      <p className="text-sm text-muted-foreground">{t('market.contents.collectionCount', { count: result.items.length })}</p>
      <Input aria-label={t('market.contents.searchItems')} placeholder={t('market.contents.searchItems')} value={query} onChange={(e) => setQuery(e.target.value)} />
      {visibleItems?.length === 0 && <p className="text-sm text-muted-foreground">{t('market.contents.noMatches')}</p>}
      <div className="max-h-48 overflow-y-auto rounded-md border" role="list" aria-label={t('market.contents.collectionItems')}>
        {visibleItems?.map((i) => <Button key={i.id} variant={itemID === i.id ? 'secondary' : 'ghost'} aria-pressed={itemID === i.id} className="h-auto w-full justify-start whitespace-normal p-3 text-left [overflow-wrap:anywhere]" onClick={() => setItemID(i.id)}>{i.name}</Button>)}
      </div>
    </div>}
    {result.files.length > 1 && <div className="flex max-h-40 flex-col overflow-auto rounded-md border">{result.files.map((f) => <Button key={f.path} variant={selected === f.path ? 'secondary' : 'ghost'} className="h-auto justify-start whitespace-normal p-2 text-left text-xs [overflow-wrap:anywhere]" onClick={() => setSelected(f.path)}>{f.path}</Button>)}</div>}
    {result.binary ? <p className="text-sm text-muted-foreground">{t('market.import.binaryFile')}</p> : content ? <>
      <ThemedMarkdownRenderer content={content} className="text-sm leading-7 [overflow-wrap:anywhere]" components={{ img: ({ alt }) => <span>{alt}</span> }} />
      <details className="text-xs text-muted-foreground"><summary className="cursor-pointer py-2">{t('market.contents.source')}</summary>{source}</details>
    </> : source}
    {result.truncated && <p className="text-xs text-muted-foreground">{t('market.import.truncated')}</p>}
  </div>
}

function GroupedResourcePicker<T>({
  groups, query, onQueryChange, statusText, clearDisabled, onClear, busy, controlledAccordion, defaultOpen, openGroups, onOpenGroupsChange, emptyText, isSelected, onGroupChange, renderItem, beforeAccordion, afterAccordion, scrollWrap,
}: {
  groups: Array<{ kind: ResourceKind; label: string; items: T[] }>; query: string; onQueryChange: (q: string) => void; statusText: string; clearDisabled: boolean; onClear: () => void; busy?: boolean
  controlledAccordion?: boolean; defaultOpen?: string[]; openGroups?: string[]; onOpenGroupsChange?: (v: string[]) => void; emptyText: string
  isSelected: (item: T) => boolean; onGroupChange: (items: T[], c: boolean) => void; renderItem: (item: T) => ReactNode; beforeAccordion?: ReactNode; afterAccordion?: ReactNode; scrollWrap?: boolean
}) {
  const { t } = useTranslation()
  const baseId = useId()
  const search = query.trim()
  const body = groups.length > 0 ? (
    <Accordion type="multiple" className="overflow-hidden rounded-xl border" {...(controlledAccordion ? { value: openGroups ?? (search ? groups.map((g) => g.kind) : []), onValueChange: onOpenGroupsChange } : { defaultValue: defaultOpen })}>
      {groups.map(({ kind, label, items }) => {
        const count = items.filter(isSelected).length, total = items.length, countID = `${baseId}-${kind}`
        return <AccordionItem key={kind} value={kind} asChild>
          <FieldSet className="min-w-0 gap-0 px-3">
            <FieldLegend className="sr-only">{label}</FieldLegend>
            <div className="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-3">
              <Checkbox aria-label={t(search ? 'market.export.selectMatches' : 'market.export.selectGroup', { kind: label })} checked={count === total ? true : count > 0 ? 'indeterminate' : false} disabled={busy} onCheckedChange={(c) => onGroupChange(items, c === true)} />
              <AccordionTrigger aria-label={label} aria-describedby={countID} className="min-w-0 items-center gap-3 py-3">
                <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{label}</span>
                <Badge variant={count > 0 ? 'secondary' : 'outline'} aria-hidden="true">{count} / {total}</Badge>
                <span id={countID} className="sr-only">{t('market.export.groupCount', { count, total })}</span>
              </AccordionTrigger>
            </div>
            <AccordionContent className="pb-3"><Separator className="mb-2" /><div className="min-w-0 pl-7"><FieldGroup className="gap-0">{items.map(renderItem)}</FieldGroup></div></AccordionContent>
          </FieldSet>
        </AccordionItem>
      })}
    </Accordion>
  ) : <Empty><EmptyHeader><EmptyTitle>{emptyText}</EmptyTitle></EmptyHeader></Empty>

  return <FieldGroup className="min-w-0 gap-3">
    <InputGroup><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput aria-label={t('market.export.search')} placeholder={t('market.export.search')} value={query} onChange={(e) => onQueryChange(e.target.value)} /></InputGroup>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <FieldDescription role="status">{statusText}</FieldDescription>
      <Button variant="ghost" size="sm" disabled={clearDisabled} onClick={onClear}>{t('market.export.clearSelection')}</Button>
    </div>
    {beforeAccordion}
    {scrollWrap ? <div className="max-h-[min(24rem,45dvh)] overflow-y-auto" aria-busy={busy}>{body}</div> : body}
    {afterAccordion}
  </FieldGroup>
}

export function ImportResourcePicker({ previewID, candidate, selected, onChange }: { previewID: string; candidate: PackagePreview; selected: string[]; onChange: (ids: string[]) => void }) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const chosen = dependencySelection(candidate.resources, selected)
  const required = new Set(dependencySelection(candidate.resources, candidate.resources.filter((r) => chosen.includes(r.id)).flatMap((r) => r.requires || [])))
  const search = query.trim().toLocaleLowerCase()
  const groups = resourceKinds.map((kind) => {
    const label = t(kind === 'lore.collection' ? 'market.contents.lore' : kind === 'game.openings' ? 'market.contents.openings' : `market.kinds.${kind}`)
    return { kind, label, items: candidate.resources.filter((r) => r.kind === kind && `${r.name} ${r.description || ''} ${label} ${t(`market.kinds.${kind}`)}`.toLocaleLowerCase().includes(search)) }
  }).filter((g) => g.items.length > 0)
  const select = (ids: string[], c: boolean) => onChange(c ? [...new Set([...selected, ...ids])] : selected.filter((id) => !ids.includes(id)))

  return <GroupedResourcePicker
    groups={groups} query={query} onQueryChange={setQuery} statusText={t('market.contents.selected', { count: chosen.length, total: candidate.resources.length })}
    clearDisabled={!selected.length} onClear={() => onChange([])} defaultOpen={resourceKinds.filter((k) => !isCollectionKind(k))}
    emptyText={t('market.contents.noMatches')} isSelected={(r) => chosen.includes(r.id)} onGroupChange={(items, c) => select(items.map((r) => r.id), c)}
    beforeAccordion={groups.some((g) => isCollectionKind(g.kind)) && <FieldDescription>{t('market.contents.groupedHelp')}</FieldDescription>}
    afterAccordion={<FieldDescription>{t('market.import.dependencies')}</FieldDescription>}
    renderItem={(r) => <Field key={r.id} orientation="horizontal" className="items-start gap-3 py-2">
      <Checkbox className="mt-0.5" aria-label={r.name || r.id} checked={chosen.includes(r.id)} disabled={required.has(r.id)} onCheckedChange={(c) => select([r.id], c === true)} />
      <FieldContent className="min-w-0">
        <FieldTitle className="max-w-full [overflow-wrap:anywhere]">{r.name || r.id}</FieldTitle>
        {r.kind === 'project.creator' && <FieldDescription>{t('market.import.creatorHelp')}</FieldDescription>}
        {r.item_count !== undefined && <FieldDescription>{t('market.contents.collectionCount', { count: r.item_count })}</FieldDescription>}
        {r.description && <FieldDescription className="line-clamp-2 [overflow-wrap:anywhere]">{r.description}</FieldDescription>}
        {required.has(r.id) && <FieldDescription>{t('market.contents.required')}</FieldDescription>}
      </FieldContent>
      <Dialog>
        <DialogTrigger asChild><Button variant="ghost" size="sm" aria-label={t('market.contents.previewResource', { name: r.name || r.id })}>{t('market.contents.preview')}</Button></DialogTrigger>
        <DialogContent className="max-h-[85dvh] overflow-y-auto">
          <DialogHeader className="pr-8"><DialogTitle className="[overflow-wrap:anywhere]">{r.name || r.id}</DialogTitle><DialogDescription className="[overflow-wrap:anywhere]">{r.description || t(`market.kinds.${r.kind}`)}</DialogDescription></DialogHeader>
          <ResourcePreview previewID={previewID} candidateID={candidate.candidate_id} resourceID={r.id} />
        </DialogContent>
      </Dialog>
    </Field>}
  />
}

export function ExportResourcePicker({ choices, selected, busy, onCheckedChange }: { choices: ExportResource[]; selected: ExportResource[]; busy: boolean; onCheckedChange: (resources: ExportResource[], c: boolean) => void }) {
  const { t } = useTranslation()
  const id = useId(), [query, setQuery] = useState(''), [openGroups, setOpenGroups] = useState<string[]>()
  const nameOf = (r: ExportResource) => isCollectionKind(r.local.kind) && r.local.id === 'all' ? t(r.local.kind === 'lore.collection' ? 'market.export.projectLore' : 'market.export.projectOpenings') : r.name
  const search = query.trim().toLowerCase()
  const groups = resourceKinds.map((kind) => ({ kind, label: t(`market.kinds.${kind}`), items: choices.filter((r) => r.local.kind === kind && `${nameOf(r)} ${r.description || ''} ${t(`market.kinds.${kind}`)}`.toLowerCase().includes(search)) })).filter((g) => g.items.length > 0)

  return <GroupedResourcePicker
    groups={groups} query={query} onQueryChange={(next) => { setQuery(next); setOpenGroups(undefined) }} statusText={t('market.export.selected', { count: selected.length })}
    clearDisabled={busy || selected.length === 0} onClear={() => onCheckedChange(selected, false)} busy={busy} controlledAccordion openGroups={openGroups} onOpenGroupsChange={setOpenGroups} scrollWrap
    emptyText={t(busy ? 'market.working' : choices.length === 0 ? 'market.export.empty' : 'market.contents.noMatches')} isSelected={(r) => selected.includes(r)} onGroupChange={onCheckedChange}
    renderItem={(r) => {
      const resourceID = `${id}-${choices.indexOf(r)}`
      return <Field key={resourceID} orientation="horizontal" className="items-start gap-3 py-2" data-disabled={busy}>
        <Checkbox className="mt-0.5" id={resourceID} aria-label={nameOf(r)} checked={selected.includes(r)} disabled={busy} onCheckedChange={(c) => onCheckedChange([r], c === true)} />
        <FieldLabel htmlFor={resourceID} className="min-w-0 flex-1"><FieldContent className="min-w-0">
          <span className="[overflow-wrap:anywhere]">{nameOf(r)}</span>
          {r.description && <FieldDescription className="line-clamp-2 [overflow-wrap:anywhere]">{r.description}</FieldDescription>}
          {r.item_count !== undefined && <FieldDescription>{t('market.contents.collectionCount', { count: r.item_count })}</FieldDescription>}
        </FieldContent></FieldLabel>
      </Field>
    }}
  />
}

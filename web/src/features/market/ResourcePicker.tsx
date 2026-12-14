import { useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Search } from 'lucide-react'
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Empty, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldContent, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet, FieldTitle } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Separator } from '@/components/ui/separator'
import { dependencySelection, isCollectionKind, resourceKinds, type ExportResource, type PackagePreview, type ResourceKind } from './api'
import { ResourcePreview } from './ResourcePreview'

interface PickerGroup<T> { kind: ResourceKind; label: string; items: T[] }

function ResourceSelectionGroup({ value, label, count, total, selectionLabel, disabled, onCheckedChange, children }: {
  value: string; label: string; count: number; total: number; selectionLabel: string
  disabled?: boolean; onCheckedChange: (checked: boolean) => void; children: ReactNode
}) {
  const { t } = useTranslation()
  const countID = useId()
  return (
    <AccordionItem value={value} asChild>
      <FieldSet className="min-w-0 gap-0 px-3">
        <FieldLegend className="sr-only">{label}</FieldLegend>
        <div className="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-3">
          <Checkbox
            aria-label={selectionLabel}
            checked={count === total ? true : count > 0 ? 'indeterminate' : false}
            disabled={disabled}
            onCheckedChange={(checked) => onCheckedChange(checked === true)}
          />
          <AccordionTrigger aria-label={label} aria-describedby={countID} className="min-w-0 items-center gap-3 py-3">
            <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{label}</span>
            <Badge variant={count > 0 ? 'secondary' : 'outline'} aria-hidden="true">{count} / {total}</Badge>
            <span id={countID} className="sr-only">{t('market.export.groupCount', { count, total })}</span>
          </AccordionTrigger>
        </div>
        <AccordionContent className="pb-3">
          <Separator className="mb-2" />
          <div className="min-w-0 pl-7">{children}</div>
        </AccordionContent>
      </FieldSet>
    </AccordionItem>
  )
}

function GroupedResourcePicker<T>({
  groups, query, onQueryChange, statusText, clearDisabled, onClear, busy, controlledAccordion,
  defaultOpen, openGroups, onOpenGroupsChange, emptyText, isSelected, onGroupChange, renderItem,
  beforeAccordion, afterAccordion, scrollWrap,
}: {
  groups: PickerGroup<T>[]; query: string; onQueryChange: (q: string) => void
  statusText: string; clearDisabled: boolean; onClear: () => void; busy?: boolean
  controlledAccordion?: boolean; defaultOpen?: string[]; openGroups?: string[]; onOpenGroupsChange?: (v: string[]) => void
  emptyText: string; isSelected: (item: T) => boolean; onGroupChange: (items: T[], checked: boolean) => void
  renderItem: (item: T) => ReactNode; beforeAccordion?: ReactNode; afterAccordion?: ReactNode; scrollWrap?: boolean
}) {
  const { t } = useTranslation()
  const search = query.trim()
  const content = (
    <>
      {groups.length > 0 && (
        <Accordion
          type="multiple"
          className="overflow-hidden rounded-xl border"
          {...(controlledAccordion
            ? { value: openGroups ?? (search ? groups.map(({ kind }) => kind) : []), onValueChange: onOpenGroupsChange }
            : { defaultValue: defaultOpen })}
        >
          {groups.map(({ kind, label, items }) => (
            <ResourceSelectionGroup
              key={kind}
              value={kind}
              label={label}
              count={items.filter(isSelected).length}
              total={items.length}
              selectionLabel={t(search ? 'market.export.selectMatches' : 'market.export.selectGroup', { kind: label })}
              disabled={busy}
              onCheckedChange={(checked) => onGroupChange(items, checked)}
            >
              <FieldGroup className="gap-0">{items.map(renderItem)}</FieldGroup>
            </ResourceSelectionGroup>
          ))}
        </Accordion>
      )}
      {groups.length === 0 && (
        <Empty><EmptyHeader><EmptyTitle>{emptyText}</EmptyTitle></EmptyHeader></Empty>
      )}
    </>
  )
  return (
    <FieldGroup className="min-w-0 gap-3">
      <InputGroup>
        <InputGroupAddon><Search /></InputGroupAddon>
        <InputGroupInput aria-label={t('market.export.search')} placeholder={t('market.export.search')} value={query} onChange={(event) => onQueryChange(event.target.value)} />
      </InputGroup>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <FieldDescription role="status">{statusText}</FieldDescription>
        <Button variant="ghost" size="sm" disabled={clearDisabled} onClick={onClear}>{t('market.export.clearSelection')}</Button>
      </div>
      {beforeAccordion}
      {scrollWrap ? <div className="max-h-[min(24rem,45dvh)] overflow-y-auto" aria-busy={busy}>{content}</div> : content}
      {afterAccordion}
    </FieldGroup>
  )
}

export function ImportResourcePicker({ previewID, candidate, selected, onChange }: {
  previewID: string; candidate: PackagePreview; selected: string[]; onChange: (ids: string[]) => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const chosen = dependencySelection(candidate.resources, selected)
  // Dependencies stay required even when they were also explicitly selected.
  const required = new Set(dependencySelection(candidate.resources, candidate.resources.filter((r) => chosen.includes(r.id)).flatMap((r) => r.requires || [])))
  const search = query.trim().toLocaleLowerCase()
  const groups = resourceKinds.map((kind) => {
    const label = t(kind === 'lore.collection' ? 'market.contents.lore' : kind === 'game.openings' ? 'market.contents.openings' : `market.kinds.${kind}`)
    const items = candidate.resources.filter((r) => r.kind === kind && `${r.name} ${r.description || ''} ${label} ${t(`market.kinds.${kind}`)}`.toLocaleLowerCase().includes(search))
    return { kind, label, items }
  }).filter(({ items }) => items.length > 0)
  const select = (ids: string[], checked: boolean) => onChange(checked ? [...new Set([...selected, ...ids])] : selected.filter((id) => !ids.includes(id)))

  return (
    <GroupedResourcePicker
      groups={groups}
      query={query}
      onQueryChange={setQuery}
      statusText={t('market.contents.selected', { count: chosen.length, total: candidate.resources.length })}
      clearDisabled={!selected.length}
      onClear={() => onChange([])}
      defaultOpen={resourceKinds.filter((kind) => !isCollectionKind(kind))}
      emptyText={t('market.contents.noMatches')}
      isSelected={(r) => chosen.includes(r.id)}
      onGroupChange={(items, checked) => select(items.map((r) => r.id), checked)}
      beforeAccordion={groups.some(({ kind }) => isCollectionKind(kind)) && <FieldDescription>{t('market.contents.groupedHelp')}</FieldDescription>}
      afterAccordion={<FieldDescription>{t('market.import.dependencies')}</FieldDescription>}
      renderItem={(resource) => (
        <Field key={resource.id} orientation="horizontal" className="items-start gap-3 py-2">
          <Checkbox className="mt-0.5" aria-label={resource.name || resource.id} checked={chosen.includes(resource.id)} disabled={required.has(resource.id)} onCheckedChange={(checked) => select([resource.id], checked === true)} />
          <FieldContent className="min-w-0">
            <FieldTitle className="max-w-full [overflow-wrap:anywhere]">{resource.name || resource.id}</FieldTitle>
            {resource.kind === 'project.creator' && <FieldDescription>{t('market.import.creatorHelp')}</FieldDescription>}
            {resource.item_count !== undefined && <FieldDescription>{t('market.contents.collectionCount', { count: resource.item_count })}</FieldDescription>}
            {resource.description && <FieldDescription className="line-clamp-2 [overflow-wrap:anywhere]">{resource.description}</FieldDescription>}
            {required.has(resource.id) && <FieldDescription>{t('market.contents.required')}</FieldDescription>}
          </FieldContent>
          <Dialog>
            <DialogTrigger asChild>
              <Button variant="ghost" size="sm" aria-label={t('market.contents.previewResource', { name: resource.name || resource.id })}>{t('market.contents.preview')}</Button>
            </DialogTrigger>
            <DialogContent className="max-h-[85dvh] overflow-y-auto">
              <DialogHeader className="pr-8">
                <DialogTitle className="[overflow-wrap:anywhere]">{resource.name || resource.id}</DialogTitle>
                <DialogDescription className="[overflow-wrap:anywhere]">{resource.description || t(`market.kinds.${resource.kind}`)}</DialogDescription>
              </DialogHeader>
              <ResourcePreview previewID={previewID} candidateID={candidate.candidate_id} resourceID={resource.id} />
            </DialogContent>
          </Dialog>
        </Field>
      )}
    />
  )
}

export function ExportResourcePicker({ choices, selected, busy, onCheckedChange }: {
  choices: ExportResource[]; selected: ExportResource[]; busy: boolean; onCheckedChange: (resources: ExportResource[], checked: boolean) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const [query, setQuery] = useState('')
  const [openGroups, setOpenGroups] = useState<string[]>()
  const resourceName = (resource: ExportResource) =>
    isCollectionKind(resource.local.kind) && resource.local.id === 'all'
      ? t(resource.local.kind === 'lore.collection' ? 'market.export.projectLore' : 'market.export.projectOpenings')
      : resource.name
  const search = query.trim().toLowerCase()
  const groups = resourceKinds.map((kind) => ({
    kind,
    label: t(`market.kinds.${kind}`),
    items: choices.filter((r) => r.local.kind === kind && `${resourceName(r)} ${r.description || ''} ${t(`market.kinds.${kind}`)}`.toLowerCase().includes(search)),
  })).filter((g) => g.items.length > 0)

  return (
    <GroupedResourcePicker
      groups={groups}
      query={query}
      onQueryChange={(next) => { setQuery(next); setOpenGroups(undefined) }}
      statusText={t('market.export.selected', { count: selected.length })}
      clearDisabled={busy || selected.length === 0}
      onClear={() => onCheckedChange(selected, false)}
      busy={busy}
      controlledAccordion
      openGroups={openGroups}
      onOpenGroupsChange={setOpenGroups}
      scrollWrap
      emptyText={t(busy ? 'market.working' : choices.length === 0 ? 'market.export.empty' : 'market.contents.noMatches')}
      isSelected={(r) => selected.includes(r)}
      onGroupChange={onCheckedChange}
      renderItem={(resource) => {
        const resourceID = `${id}-${choices.indexOf(resource)}`
        return (
          <Field key={resourceID} orientation="horizontal" className="items-start gap-3 py-2" data-disabled={busy}>
            <Checkbox className="mt-0.5" id={resourceID} aria-label={resourceName(resource)} checked={selected.includes(resource)} disabled={busy} onCheckedChange={(checked) => onCheckedChange([resource], checked === true)} />
            <FieldLabel htmlFor={resourceID} className="min-w-0 flex-1">
              <FieldContent className="min-w-0">
                <span className="[overflow-wrap:anywhere]">{resourceName(resource)}</span>
                {resource.description && <FieldDescription className="line-clamp-2 [overflow-wrap:anywhere]">{resource.description}</FieldDescription>}
                {resource.item_count !== undefined && <FieldDescription>{t('market.contents.collectionCount', { count: resource.item_count })}</FieldDescription>}
              </FieldContent>
            </FieldLabel>
          </Field>
        )
      }}
    />
  )
}

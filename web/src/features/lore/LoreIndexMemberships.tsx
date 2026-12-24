import { useEffect, useId } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Field, FieldLabel } from '@/components/ui/field'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { getLoreIndex } from '@/lib/api-client/lore'
import type { LoreIndexMembership } from '@/lib/api-client/types'
import { LoreSelect } from './LoreFilters'
import { subscribeLoreInvalidation } from './events'

export const loreIndexKey = (projectId: string) => ['lore-index', projectId] as const
const DETAILS = ['name', 'brief', 'full'] as const

/** Read projection shared by the document and the individual item editors. */
export function useLoreIndex(projectId: string) {
  const client = useQueryClient()
  const query = useQuery({ queryKey: loreIndexKey(projectId), queryFn: () => getLoreIndex(projectId), enabled: Boolean(projectId), staleTime: 30_000 })
  useEffect(() => subscribeLoreInvalidation(projectId, () => { void client.invalidateQueries({ queryKey: loreIndexKey(projectId) }) }, { workspace: true }), [client, projectId])
  return query
}

export function LoreIndexDetailToggle({ value, onChange, inheritLabel, label, disabled }: { value: LoreIndexMembership['detail']; onChange: (detail: LoreIndexMembership['detail']) => void; inheritLabel?: string; label: string; disabled?: boolean }) {
  const { t } = useTranslation()
  return (
    <ToggleGroup type="single" variant="outline" spacing={1} value={value} disabled={disabled} aria-label={label} className="max-w-full flex-wrap" onValueChange={v => { if (v) onChange(v as LoreIndexMembership['detail']) }}>
      {inheritLabel && <ToggleGroupItem value="inherit">{t('lore.index.inherit', { detail: inheritLabel })}</ToggleGroupItem>}
      {DETAILS.map(d => <ToggleGroupItem key={d} value={d}>{t(`lore.index.detail.${d}`)}</ToggleGroupItem>)}
    </ToggleGroup>
  )
}

/** Compact multi-group field; detail overrides stay inside the picker. */
export function LoreIndexMemberships({ projectId, memberships = [], onChange }: { projectId: string; memberships?: LoreIndexMembership[]; onChange: (memberships: LoreIndexMembership[]) => void }) {
  const { t } = useTranslation(), id = useId(), index = useLoreIndex(projectId), groups = index.data?.guide.groups ?? []
  const names = memberships.map(m => groups.find(g => g.id === m.group_id)?.name ?? m.group_id)
  return (
    <Field className="min-w-0 gap-1.5" data-testid="lore-index-memberships">
      <FieldLabel htmlFor={id} className="text-[11px] font-normal text-muted-foreground">{t('lore.index.memberships')}</FieldLabel>
      <Popover>
        <PopoverTrigger asChild><Button id={id} type="button" variant="outline" className="h-8 w-full min-w-0 justify-between font-normal" aria-label={t('lore.index.memberships')} title={names.join(', ')}><span className="min-w-0 truncate">{names.length ? names.join(', ') : t('lore.index.automatic')}</span><ChevronDown data-icon="inline-end" /></Button></PopoverTrigger>
        <PopoverContent align="start" className="max-h-[var(--radix-popover-content-available-height)] w-80 overflow-y-auto" aria-label={t('lore.index.memberships')}>
          {index.isError ? <InlineErrorNotice message={t('lore.index.loadFailed')} />
            : index.isPending ? <p className="text-muted-foreground">{t('common.loading')}</p>
              : !groups.length ? <p className="text-muted-foreground">{t('lore.index.noCustomGroups')}</p>
                : groups.map(g => {
                  const m = memberships.find(e => e.group_id === g.id)
                  return (
                    <div key={g.id} className="flex min-w-0 items-center gap-2">
                      <FieldLabel className="min-w-0 flex-1 cursor-pointer py-2"><Checkbox checked={Boolean(m)} onCheckedChange={c => onChange(c ? [...memberships, { group_id: g.id, detail: 'inherit' }] : memberships.filter(e => e.group_id !== g.id))} /><span className="min-w-0 break-all">{g.name}</span></FieldLabel>
                      {m && <LoreSelect triggerSize="sm" label={t('lore.index.itemDetail', { name: g.name })} value={m.detail} onValueChange={detail => onChange(memberships.map(e => (e.group_id === g.id ? { ...e, detail: detail as LoreIndexMembership['detail'] } : e)))} options={[{ value: 'inherit', label: t('lore.index.inherit', { detail: t(`lore.index.detail.${g.default_detail}`) }) }, ...DETAILS.map(d => ({ value: d, label: t(`lore.index.detail.${d}`) }))]} />}
                    </div>
                  )
                })}
        </PopoverContent>
      </Popover>
    </Field>
  )
}

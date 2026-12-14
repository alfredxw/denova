import { useEffect, useState, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, Loader2, Settings2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuGroup, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Field, FieldContent, FieldDescription, FieldError, FieldGroup, FieldTitle } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { getActorStates, getEventPackages, getRuleSystems } from '../../api'
import { normalizeImageIntervalTurns } from '../../image-settings'
import type { ActorStateModule, EventPackageModule, RuleSystemModule, StoryCheckSettings, StoryDirectorModuleRefs, StoryImageSettings } from '../../types'
import { useControlSectionLayout } from './SortableControlSections'

export type TuningSource = 'story' | 'off' | 'locked'
export type ModuleIDKey = 'narrative_style_id' | 'rule_system_id' | 'actor_state_id' | 'image_preset_id'
export type ModuleDisabledKey = 'narrative_style_disabled' | 'rule_system_disabled' | 'actor_state_disabled' | 'image_preset_disabled'
export interface TuningSelectOption { id: string; label: string }

export const cloneModuleRefs = (refs: StoryDirectorModuleRefs): StoryDirectorModuleRefs => ({
  ...refs,
  event_package_ids: [...(refs.event_package_ids || [])],
})

export const moduleSelectOption = (item: { id: string; name: string }): TuningSelectOption => ({
  id: item.id,
  label: item.name || item.id,
})

export function useStoryModuleCatalog(logTag: string) {
  const [catalog, setCatalog] = useState<{
    eventPackages: EventPackageModule[]
    ruleSystems: RuleSystemModule[]
    actorStates: ActorStateModule[]
  }>({ eventPackages: [], ruleSystems: [], actorStates: [] })

  useEffect(() => {
    let cancelled = false
    void Promise.all([getEventPackages(), getRuleSystems(), getActorStates()])
      .then(([eventPackages, ruleSystems, actorStates]) => {
        if (!cancelled) setCatalog({ eventPackages, ruleSystems, actorStates })
      })
      .catch((error) => console.error(`[${logTag}] Failed to load story module resources`, error))
    return () => { cancelled = true }
  }, [logTag])

  return catalog
}

export function ControlSection({ icon, title, action, summary, children }: {
  icon: ReactNode
  title: string
  action?: ReactNode
  summary?: ReactNode
  children: ReactNode
}) {
  const layout = useControlSectionLayout()
  return (
    <section className="overflow-hidden rounded-xl border border-border bg-card">
      <header className="flex min-h-9 items-center gap-2 px-2.5 py-1.5">
        {layout ? (
          <h3 className="min-w-0 flex-1">
            <button
              type="button" ref={layout.sortable.setActivatorNodeRef}
              {...layout.sortable.attributes} {...layout.sortable.listeners}
              aria-expanded={layout.expanded} onClick={layout.toggle}
              className="flex w-full touch-none select-none items-center gap-2 rounded-md text-left text-xs font-semibold text-foreground outline-none hover:text-[var(--director-brass)] focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-muted text-[var(--director-brass)]">{icon}</span>
              <span className="min-w-0 flex-1 truncate">{title}</span>
              <ChevronRight aria-hidden="true" className={`size-3 shrink-0 transition-transform ${layout.expanded ? 'rotate-90' : ''}`} />
            </button>
          </h3>
        ) : (
          <>
            <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-muted text-[var(--director-brass)]">{icon}</span>
            <h3 className="min-w-0 flex-1 truncate text-xs font-semibold text-foreground">{title}</h3>
          </>
        )}
        {action ? <div className="director-control-section__action shrink-0">{action}</div> : null}
      </header>
      {summary ? <FieldGroup className="gap-0 border-t border-border">{summary}</FieldGroup> : null}
      {children ? <div hidden={layout ? !layout.expanded : false}><FieldGroup className="gap-0 border-t border-border">{children}</FieldGroup></div> : null}
    </section>
  )
}

export function TuningRow({ title, description, source, busy, disabled, children }: {
  title: string
  description?: string
  source?: TuningSource
  busy?: boolean
  disabled?: boolean
  children: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <Field orientation="horizontal" data-disabled={disabled || undefined} className="director-control-row min-w-0 items-center gap-1.5 px-2.5 py-2 [&:not(:last-child)]:border-b [&:not(:last-child)]:border-border">
      <FieldContent className="min-w-0 overflow-hidden">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
          <FieldTitle className="max-w-full truncate whitespace-nowrap text-xs" title={title}>{title}</FieldTitle>
          {source ? <Badge variant={source === 'off' ? 'outline' : 'secondary'} className="h-4 px-1.5 text-[9px] font-medium">{t(`directorPanel.tuning.source.${source}`)}</Badge> : null}
          {busy ? <Loader2 className="size-3 animate-spin text-muted-foreground" aria-label={title} /> : null}
        </div>
        {description ? <FieldDescription className="text-[10px] leading-4">{description}</FieldDescription> : null}
      </FieldContent>
      <div className="director-control-row__value flex min-w-0 shrink-0 items-center justify-end">{children}</div>
    </Field>
  )
}

export function TuningSelect({ value, options, label, triggerLabel, disabled, onChange }: {
  value: string
  options: TuningSelectOption[]
  label: string
  triggerLabel?: string
  disabled?: boolean
  onChange: (value: string) => void
}) {
  const selectedLabel = triggerLabel ?? options.find((o) => o.id === value)?.label
  return (
    <Select value={value} disabled={disabled} onValueChange={onChange}>
      <SelectTrigger size="sm" aria-label={label} title={selectedLabel} className="director-control-select w-[min(10rem,60cqw)] min-w-0 max-w-full shrink-0 bg-background text-xs text-foreground">
        {triggerLabel ? <SelectValue>{triggerLabel}</SelectValue> : <SelectValue />}
      </SelectTrigger>
      <SelectContent position="popper">
        <SelectGroup>{options.map((o) => <SelectItem key={o.id} value={o.id}>{o.label}</SelectItem>)}</SelectGroup>
      </SelectContent>
    </Select>
  )
}

export function NumberSettingInput({ value, min, max, step = 1, label, disabled, onCommit }: {
  value: number
  min: number
  max?: number
  step?: number
  label: string
  disabled?: boolean
  onCommit: (value: number) => void
}) {
  const [draft, setDraft] = useState(String(value))
  const parsed = Number(draft)
  const valid = Number.isFinite(parsed) && (step < 1 || Number.isInteger(parsed)) && parsed >= min && (max === undefined || parsed <= max)

  useEffect(() => setDraft(String(value)), [value])

  const commit = () => {
    if (!valid) return
    setDraft(String(parsed))
    if (parsed !== value) onCommit(parsed)
  }

  return (
    <div className="flex min-w-0 flex-col items-end gap-1">
      <Input
        type="number" inputMode={step < 1 ? 'decimal' : 'numeric'} min={min} max={max} step={step}
        value={draft} disabled={disabled} aria-label={label} aria-invalid={!valid}
        className="h-7 w-20 bg-background text-right text-xs text-foreground tabular-nums"
        onChange={(e) => setDraft(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === 'Enter') { e.preventDefault(); commit() }
          if (e.key === 'Escape') setDraft(String(value))
        }}
      />
      {!valid ? <FieldError className="max-w-40 text-right text-[9px]">{max === undefined ? `≥ ${min}` : `${min}–${max}`}</FieldError> : null}
    </div>
  )
}

export function TuningLinkButton({ label, onClick }: { label: string; onClick?: () => void }) {
  return (
    <Button type="button" variant="ghost" size="xs" aria-label={label} title={label} disabled={!onClick} className="director-control-section__action-button" onClick={onClick}>
      <Settings2 className="director-control-section__action-icon hidden size-3.5" aria-hidden="true" />
      <span className="director-control-section__action-label">{label}</span>
    </Button>
  )
}

function includeIDs(options: TuningSelectOption[], unavailable: (id: string) => string, ...ids: string[]) {
  const result = [...options]
  for (const id of ids) if (id && !result.some((o) => o.id === id)) result.push({ id, label: unavailable(id) })
  return result
}

export function ModuleSelectRow({ label, value, moduleDisabled, options, busy = false, disabled = false, locked, onChange }: {
  label: string
  value: string
  moduleDisabled: boolean
  options: TuningSelectOption[]
  busy?: boolean
  disabled?: boolean
  locked?: boolean
  onChange: (value: string) => void
}) {
  const { t } = useTranslation()
  const visible = includeIDs(options, (id) => t('gameDefaults.resourceUnavailable', { id }), value)
  return (
    <TuningRow title={label} source={locked ? 'locked' : moduleDisabled ? 'off' : 'story'} busy={busy} disabled={disabled}>
      <TuningSelect value={value || visible[0]?.id || ''} options={visible} label={label} disabled={disabled} onChange={onChange} />
    </TuningRow>
  )
}

export function EventPackagesRow({ refs, options, busy = false, disabled = false, onChange }: {
  refs: StoryDirectorModuleRefs
  options: EventPackageModule[]
  busy?: boolean
  disabled?: boolean
  onChange: (ids: string[], disabled: boolean) => void
}) {
  const { t } = useTranslation()
  const selected = refs.event_package_ids || []
  const visible = includeIDs(options.map(moduleSelectOption), (id) => t('gameDefaults.resourceUnavailable', { id }), ...selected)
  const summary = refs.event_packages_disabled
    ? t('directorPanel.tuning.disabled')
    : selected.map((id) => visible.find((o) => o.id === id)?.label || id).join(', ') || t('directorPanel.tuning.none')
  return (
    <TuningRow title={t('directorPanel.tuning.agent.events')} source={refs.event_packages_disabled ? 'off' : 'story'} busy={busy} disabled={disabled}>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button type="button" variant="outline" size="sm" disabled={disabled} title={summary} className="director-control-select w-[min(10rem,60cqw)] min-w-0 max-w-full justify-between bg-background text-xs font-normal text-foreground">
            <span className="truncate">{summary}</span>
            <ChevronDown data-icon="inline-end" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-64">
          <DropdownMenuGroup>
            <DropdownMenuCheckboxItem checked={Boolean(refs.event_packages_disabled)} onCheckedChange={(c) => onChange(selected, c === true)}>
              {t('directorPanel.tuning.disabled')}
            </DropdownMenuCheckboxItem>
          </DropdownMenuGroup>
          {visible.length > 0 ? <DropdownMenuSeparator /> : null}
          <DropdownMenuGroup>
            {visible.map((o) => (
              <DropdownMenuCheckboxItem
                key={o.id}
                checked={!refs.event_packages_disabled && selected.includes(o.id)}
                onCheckedChange={(c) => onChange(c ? Array.from(new Set([...selected, o.id])) : selected.filter((id) => id !== o.id), false)}
              >
                {o.label}
              </DropdownMenuCheckboxItem>
            ))}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </TuningRow>
  )
}

export function CheckTuningRows({
  refs, checkSettings, ruleOptions, disabled = false, structureLocked = false, savingKey = '',
  onToggleEnabled, onRuleSystemChange, onCheckSettingsChange,
}: {
  refs: StoryDirectorModuleRefs
  checkSettings: StoryCheckSettings
  ruleOptions: TuningSelectOption[]
  disabled?: boolean
  structureLocked?: boolean
  savingKey?: string
  onToggleEnabled: (enabled: boolean) => void
  onRuleSystemChange: (id: string) => void
  onCheckSettingsChange: (key: string, next: StoryCheckSettings) => void
}) {
  const { t } = useTranslation()
  const ruleEnabled = !refs.rule_system_disabled
  const mod = checkSettings.roll_modifier
  return (
    <>
      <TuningRow title={t('directorPanel.tuning.check.enabled')} busy={savingKey === 'checks-enabled'}>
        <Switch checked={ruleEnabled} disabled={disabled} aria-label={t('directorPanel.tuning.check.enabled')} onCheckedChange={onToggleEnabled} />
      </TuningRow>
      <ModuleSelectRow
        label={t('directorPanel.tuning.check.system')} value={String(refs.rule_system_id || '')} moduleDisabled={!ruleEnabled}
        options={ruleOptions} busy={savingKey === 'rule-system'} disabled={disabled || !ruleEnabled || structureLocked} locked={structureLocked}
        onChange={onRuleSystemChange}
      />
      <TuningRow title={t('directorPanel.tuning.check.difficulty')} busy={savingKey === 'difficulty'}>
        <TuningSelect
          value={String(checkSettings.difficulty_shift)}
          options={[-2, -1, 0, 1, 2].map((v) => ({ id: String(v), label: t(`directorPanel.tuning.check.difficulty.${v}`) }))}
          label={t('directorPanel.tuning.check.difficulty')} disabled={disabled || !ruleEnabled}
          onChange={(v) => onCheckSettingsChange('difficulty', { ...checkSettings, difficulty_shift: Number(v) })}
        />
      </TuningRow>
      <TuningRow title={t('directorPanel.tuning.check.rollModifier')} description={t('directorPanel.tuning.check.formula', { modifier: mod > 0 ? `+${mod}` : String(mod) })} busy={savingKey === 'roll-modifier'}>
        <NumberSettingInput
          value={mod} min={-20} max={20} label={t('directorPanel.tuning.check.rollModifier')} disabled={disabled || !ruleEnabled}
          onCommit={(roll_modifier) => onCheckSettingsChange('roll-modifier', { ...checkSettings, roll_modifier })}
        />
      </TuningRow>
      <TuningRow title={t('directorPanel.tuning.check.stateConsumption')} busy={savingKey === 'state-consumption'}>
        <TuningSelect
          value={checkSettings.rule_state_consumption_mode || 'hybrid_auto'}
          options={(['hybrid_auto', 'suggestions_only'] as const).map((m) => ({ id: m, label: t(`directorPanel.tuning.check.stateConsumption.${m}`) }))}
          label={t('directorPanel.tuning.check.stateConsumption')} disabled={disabled || !ruleEnabled}
          onChange={(v) => onCheckSettingsChange('state-consumption', { ...checkSettings, rule_state_consumption_mode: v as StoryCheckSettings['rule_state_consumption_mode'] })}
        />
      </TuningRow>
    </>
  )
}

export function ImageTuningRows({
  refs, imageSettings, imageOptions, disabled = false, savingKey = '',
  onImageSettingsChange, onPresetChange,
}: {
  refs: StoryDirectorModuleRefs
  imageSettings: StoryImageSettings
  imageOptions: TuningSelectOption[]
  disabled?: boolean
  savingKey?: string
  onImageSettingsChange: (key: string, next: StoryImageSettings) => void
  onPresetChange: (id: string) => void
}) {
  const { t } = useTranslation()
  return (
    <>
      <TuningRow title={t('directorPanel.tuning.image.automatic')} busy={savingKey === 'image-mode'}>
        <Switch
          checked={imageSettings.mode === 'interval'} disabled={disabled} aria-label={t('directorPanel.tuning.image.automatic')}
          onCheckedChange={(auto) => onImageSettingsChange('image-mode', { ...imageSettings, mode: auto ? 'interval' : 'manual' })}
        />
      </TuningRow>
      <TuningRow title={t('directorPanel.tuning.image.interval')} busy={savingKey === 'image-interval'}>
        <NumberSettingInput
          value={imageSettings.interval_turns} min={1} max={50} label={t('directorPanel.tuning.image.interval')}
          disabled={disabled || imageSettings.mode !== 'interval'}
          onCommit={(turns) => onImageSettingsChange('image-interval', { ...imageSettings, interval_turns: normalizeImageIntervalTurns(turns) })}
        />
      </TuningRow>
      <ModuleSelectRow
        label={t('directorPanel.tuning.image.preset')} value={imageSettings.preset_id || String(refs.image_preset_id || '')}
        moduleDisabled={Boolean(refs.image_preset_disabled)} options={imageOptions} busy={savingKey === 'image-preset'} disabled={disabled}
        onChange={onPresetChange}
      />
    </>
  )
}

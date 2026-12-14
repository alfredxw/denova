import { useEffect, useId, useState, type ReactNode } from 'react'
import { Copy, Database, Dice5, ExternalLink, Plus, Scale, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import type { ActorStateModule, ActorStateTemplate, RuleCheck, RuleStateBinding, StoryDirectorActorStateSystem, StoryDirectorTRPGSystem } from '../../types'
import {
  presetActionButtonClassName as actionButtonClassName,
  presetDetailScrollPaneClassName as detailScrollPaneClassName,
  PresetField as Field,
  presetFieldGridClassName as fieldGridClassName,
  presetIconActionClassName as iconActionClassName,
  presetInputClassName as inputClassName,
  presetNestedEditorShellClassName as nestedEditorShellClassName,
  presetSelectClassName as selectClassName,
} from './PresetEditorChrome'
import { defaultRuleTemplates, normalizeRuleTemplate, normalizeTRPGSystem, RULE_FAILURE_POLICY_OPTIONS } from './ruleTemplates'
import { PresetTabsList } from './PresetTabsList'
import { cloneWithNewId, formatPresetJSON, itemKey, nextPresetId, parseNumberInput } from './utils'

const updateAt = <T,>(list: T[] | undefined, index: number, map: (item: T) => T) =>
  list?.map((item, i) => (i === index ? map(item) : item))

const TEXTAREA_CLS = 'nova-field resize-y text-xs leading-5 shadow-none focus-visible:ring-0'

/** Edits one d20 adjudication style through its operational decision flow. */
export function TRPGSystemVisualEditor({
  value, actorStateId, actorStates = [], onChange, onActorStateChange, onOpenActorState, onValidityChange,
}: {
  value: StoryDirectorTRPGSystem
  actorStateId?: string
  actorStates?: ActorStateModule[]
  onChange: (value: StoryDirectorTRPGSystem) => void
  onActorStateChange?: (id: string) => void
  onOpenActorState?: (id: string) => void
  onValidityChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const [bindingsValid, setBindingsValid] = useState(true)
  const [activeSection, setActiveSection] = useState('when')

  useEffect(() => onValidityChange(bindingsValid), [bindingsValid, onValidityChange])

  const active = normalizeTRPGSystem(value).rule_templates?.[0] || defaultRuleTemplates()[0]
  const selectedActorState = actorStates.find((item) => item.id === actorStateId)
  const patchActive = (patch: Partial<RuleCheck>) =>
    onChange({ ...value, rule_templates: [normalizeRuleTemplate({ ...active, ...patch }, 0)] })

  const splitExamples = (raw: string) => Array.from(new Set(raw.split(/\r?\n/).map((l) => l.trim()).filter(Boolean))).slice(0, 8)
  const workflowTabs = [
    { value: 'when', icon: Dice5, label: t('settingPanel.trpgRule.flow.when'), description: t('settingPanel.trpgRule.flow.whenDesc') },
    { value: 'outcome', icon: Scale, label: t('settingPanel.trpgRule.flow.outcome'), description: t('settingPanel.trpgRule.flow.outcomeDesc') },
    { value: 'state', icon: Database, label: t('settingPanel.trpgRule.flow.state'), description: t('settingPanel.trpgRule.flow.stateDesc') },
  ]

  return (
    <Tabs value={activeSection} onValueChange={setActiveSection} className="trpg-system-workspace min-h-0 gap-2.5">
      <div className="flex shrink-0 flex-col gap-2 px-1 pt-0.5">
        <p className="max-w-[76ch] text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.singleConfigDesc')}</p>
        <TabsList variant="line" className="trpg-workflow-tabs grid !h-auto w-full grid-cols-[repeat(auto-fit,minmax(min(100%,10rem),1fr))] items-stretch gap-1 overflow-x-clip rounded-none border-b border-[var(--nova-border)] bg-transparent p-0">
          {workflowTabs.map(({ value: tabVal, icon: Icon, label, description }) => (
            <TabsTrigger key={tabVal} value={tabVal} className="h-auto min-w-0 w-full justify-start gap-2 rounded-[8px_8px_0_0] px-2.5 py-2 text-left after:bottom-0">
              <Icon data-icon="inline-start" />
              <span className="flex min-w-0 flex-col items-start">
                <span className="text-xs font-semibold">{label}</span>
                <span className="trpg-workflow-tab-description line-clamp-2 text-[10px] font-normal leading-4 text-[var(--nova-text-faint)]">{description}</span>
              </span>
            </TabsTrigger>
          ))}
        </TabsList>
      </div>

      <TabsContent value="when" className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <Field label={t('settingPanel.orchestration.ruleLabel')}><Input className={inputClassName} value={active.label || ''} onChange={(e) => patchActive({ label: e.target.value })} /></Field>
          <Field label={t('settingPanel.trpgRule.trigger')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.trigger || ''} onChange={(e) => patchActive({ trigger: e.target.value })} /></Field>
          <div className={fieldGridClassName}>
            <Field label={t('settingPanel.trpgRule.mustCheckExamples')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-32`} value={(active.must_check_examples || []).join('\n')} onChange={(e) => patchActive({ must_check_examples: splitExamples(e.target.value) })} placeholder={t('settingPanel.trpgRule.examplesPlaceholder')} /></Field>
            <Field label={t('settingPanel.trpgRule.skipCheckExamples')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-32`} value={(active.skip_check_examples || []).join('\n')} onChange={(e) => patchActive({ skip_check_examples: splitExamples(e.target.value) })} placeholder={t('settingPanel.trpgRule.examplesPlaceholder')} /></Field>
          </div>
        </section>
      </TabsContent>

      <TabsContent value="outcome" className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <div className={fieldGridClassName}>
            <Field label={t('settingPanel.trpgRule.dice')}><Input className={inputClassName} value={t('settingPanel.trpgRule.fixedD20')} disabled /></Field>
            <Field label={t('settingPanel.trpgRule.modifier')}><Input className={inputClassName} inputMode="decimal" value={String(active.modifier ?? 0)} onChange={(e) => patchActive({ modifier: parseNumberInput(e.target.value) })} /></Field>
            <OptionSelect
              label={t('settingPanel.trpgRule.failurePolicy')}
              value={active.failure_policy || 'fail_forward'}
              options={RULE_FAILURE_POLICY_OPTIONS.map((v) => ({ value: v, label: t(`settingPanel.trpgRule.failurePolicy.${v}`) }))}
              onChange={(failure_policy) => patchActive({ failure_policy })}
            />
          </div>
          <div className={fieldGridClassName}>
            <Field label={t('settingPanel.trpgRule.difficultyGuidance')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-28`} value={active.difficulty_guidance || ''} onChange={(e) => patchActive({ difficulty_guidance: e.target.value })} /></Field>
            <Field label={t('settingPanel.trpgRule.stateEffectGuidance')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-28`} value={active.state_effect_guidance || ''} onChange={(e) => patchActive({ state_effect_guidance: e.target.value })} /></Field>
          </div>
          <div className={fieldGridClassName}>
            <Field label={t('settingPanel.trpgRule.successHint')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.success_hint || ''} onChange={(e) => patchActive({ success_hint: e.target.value })} /></Field>
            <Field label={t('settingPanel.trpgRule.failureHint')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.failure_hint || ''} onChange={(e) => patchActive({ failure_hint: e.target.value })} /></Field>
          </div>
        </section>
      </TabsContent>

      <TabsContent value="state" forceMount hidden={activeSection !== 'state'} className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <div className={`${fieldGridClassName} items-end`}>
            <OptionSelect
              label={t('settingPanel.trpgRule.actorStateBinding')}
              value={actorStateId || '__none__'}
              options={[
                { value: '__none__', label: t('settingPanel.trpgRule.noActorStateBinding') },
                ...actorStates.map((item) => ({ value: item.id, label: item.name || item.id })),
              ]}
              onChange={(next) => onActorStateChange?.(next === '__none__' ? '' : next)}
            />
            {selectedActorState && onOpenActorState && (
              <Button type="button" variant="outline" size="sm" className={actionButtonClassName} onClick={() => onOpenActorState(selectedActorState.id)}>
                <ExternalLink data-icon="inline-start" />
                {t('settingPanel.trpgRule.flow.openState')}
              </Button>
            )}
          </div>
          <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">
            {selectedActorState ? t('settingPanel.trpgRule.flow.stateDesc') : t('settingPanel.trpgRule.flow.chooseStateFirst')}
          </p>
        </section>
        {selectedActorState ? (
          <StateBindingEditor value={active.state_bindings || []} actorState={selectedActorState.actor_state} onChange={(state_bindings) => patchActive({ state_bindings })} onValidChange={setBindingsValid} />
        ) : (
          <div className="flex min-h-48 flex-col items-center justify-center gap-2 rounded-[14px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-6 py-8 text-center">
            <Database className="size-5 text-[var(--nova-text-faint)]" />
            <div className="text-sm font-medium text-[var(--nova-text)]">{t('settingPanel.trpgRule.flow.noStateTitle')}</div>
            <div className="max-w-[52ch] text-xs leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.flow.noStateDesc')}</div>
          </div>
        )}
      </TabsContent>
    </Tabs>
  )
}

function StateBindingEditor({ value, actorState, onChange, onValidChange }: {
  value: RuleStateBinding[]
  actorState?: StoryDirectorActorStateSystem
  onChange: (value: RuleStateBinding[]) => void
  onValidChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const [activeId, setActiveId] = useState('')
  const [validity, setValidity] = useState({ mod: true, ref: true, chg: true })
  const templates = actorState?.templates || []

  useEffect(() => onValidChange(validity.mod && validity.ref && validity.chg), [onValidChange, validity])
  useEffect(() => {
    if (!value.some((item, i) => itemKey(item, i, 'binding') === activeId)) {
      setActiveId(value[0] ? itemKey(value[0], 0, 'binding') : '')
    }
  }, [activeId, value])

  const activeIndex = value.findIndex((item, i) => itemKey(item, i, 'binding') === activeId)
  const active = activeIndex >= 0 ? value[activeIndex] : null
  const setItems = (items: RuleStateBinding[]) => onChange(items.slice(0, 12))
  const patchActive = (patch: Partial<RuleStateBinding>) => {
    if (!active) return
    const next = { ...active, ...patch }
    if (patch.id !== undefined) setActiveId(itemKey(next, activeIndex, 'binding'))
    setItems(value.map((item, i) => (i === activeIndex ? next : item)))
  }
  const appendItem = (item: RuleStateBinding) => { setItems([...value, item]); setActiveId(item.id || '') }
  const addBinding = () => appendItem({ id: nextPresetId('binding'), label: '', trigger: '', actor_template_id: templates[0]?.id || '', modifiers: [], narrative_state_refs: [], outcome_state_changes: [] })
  const deleteBinding = () => {
    if (!active) return
    const next = value.filter((_, i) => i !== activeIndex)
    setItems(next)
    setActiveId(next[0] ? itemKey(next[0], 0, 'binding') : '')
  }

  const templateField = (label: string, val: string, allowEmpty: boolean, onChangeVal: (v: string) => void) =>
    templates.length ? (
      <OptionSelect
        label={label}
        value={val || (allowEmpty ? '__none__' : templates[0]?.id || '__none__')}
        options={[
          ...(allowEmpty ? [{ value: '__none__', label: t('settingPanel.trpgRule.noTargetTemplate') }] : []),
          ...templates.filter((tpl) => tpl.id).map((tpl) => ({ value: tpl.id, label: tpl.name || tpl.id })),
        ]}
        onChange={(next) => onChangeVal(next === '__none__' ? '' : next)}
      />
    ) : (
      <Field label={label}><Input className={inputClassName} value={val} onChange={(e) => onChangeVal(e.target.value)} /></Field>
    )

  return (
    <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="text-xs font-medium text-[var(--nova-text)]">{t('settingPanel.trpgRule.stateBindings')}</div>
          <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.stateBindingsDesc')}</div>
        </div>
        <Button type="button" className={actionButtonClassName} variant="outline" size="sm" onClick={addBinding} disabled={value.length >= 12}>
          <Plus data-icon="inline-start" />
          {t('settingPanel.trpgRule.addBinding')}
        </Button>
      </div>
      <div className={nestedEditorShellClassName}>
        <PresetTabsList
          items={value}
          activeId={activeId}
          getId={(item, i) => itemKey(item, i, 'binding')}
          getTitle={(item, i) => item.label || item.id || `${t('settingPanel.trpgRule.binding')} ${i + 1}`}
          getSubtitle={(item) => `${item.actor_template_id || '-'}${item.target_template_id ? ` -> ${item.target_template_id}` : ''}`}
          addLabel={t('settingPanel.trpgRule.addBinding')}
          emptyLabel={t('settingPanel.trpgRule.emptyBindings')}
          layout="rail"
          testIdPrefix="trpg-state-bindings"
          onAdd={addBinding}
          onActiveIdChange={setActiveId}
          onItemsChange={setItems}
        />
        <div className={detailScrollPaneClassName}>
          {active ? (
            <div className="grid gap-3">
              <div className="flex justify-end gap-2">
                <Button type="button" className={iconActionClassName} variant="outline" size="icon" onClick={() => appendItem(cloneWithNewId(active, 'binding'))} aria-label={t('settingPanel.presetConfig.copy')}><Copy data-icon="inline-start" /></Button>
                <Button type="button" className={iconActionClassName} variant="outline" size="icon" onClick={deleteBinding} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
              </div>
              <div className={fieldGridClassName}>
                <Field label={t('settingPanel.presetConfig.id')}><Input className={inputClassName} value={active.id || ''} onChange={(e) => patchActive({ id: e.target.value })} /></Field>
                <Field label={t('settingPanel.field.name')}><Input className={inputClassName} value={active.label || ''} onChange={(e) => patchActive({ label: e.target.value })} /></Field>
                {templateField(t('settingPanel.trpgRule.actorTemplate'), active.actor_template_id || '', false, (actor_template_id) => patchActive({ actor_template_id }))}
                {templateField(t('settingPanel.trpgRule.targetTemplate'), active.target_template_id || '', true, (target_template_id) => patchActive({ target_template_id }))}
              </div>
              <Field label={t('settingPanel.trpgRule.trigger')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-16`} value={active.trigger || ''} onChange={(e) => patchActive({ trigger: e.target.value })} /></Field>
              <StateFieldReferenceEditor binding={active} templates={templates} onChange={patchActive} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.modifiers')} value={active.modifiers || []} onChange={(modifiers) => patchActive({ modifiers: modifiers as RuleStateBinding['modifiers'] })} onValidChange={(mod) => setValidity((v) => ({ ...v, mod }))} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.narrativeStateRefs')} value={active.narrative_state_refs || []} onChange={(narrative_state_refs) => patchActive({ narrative_state_refs: narrative_state_refs as RuleStateBinding['narrative_state_refs'] })} onValidChange={(ref) => setValidity((v) => ({ ...v, ref }))} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.outcomeStateChanges')} value={active.outcome_state_changes || []} onChange={(outcome_state_changes) => patchActive({ outcome_state_changes: outcome_state_changes as RuleStateBinding['outcome_state_changes'] })} onValidChange={(chg) => setValidity((v) => ({ ...v, chg }))} />
            </div>
          ) : (
            <div className="flex min-h-48 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-8 text-center text-xs text-[var(--nova-text-faint)]">
              {t('settingPanel.trpgRule.emptyBindings')}
            </div>
          )}
        </div>
      </div>
    </section>
  )
}

function StateFieldReferenceEditor({ binding, templates, onChange }: {
  binding: RuleStateBinding
  templates: ActorStateTemplate[]
  onChange: (patch: Partial<RuleStateBinding>) => void
}) {
  const { t } = useTranslation()
  const rows: ReactNode[] = []
  const pushSelect = (key: string, label: string, source: string | undefined, fieldId: string | undefined, onPick: (field_id: string) => void) => {
    const tplId = source === 'target' ? binding.target_template_id : binding.actor_template_id
    const current = String(fieldId || '').normalize('NFKC').trim()
    const options = (templates.find((tpl) => tpl.id === tplId)?.fields || [])
      .map((f) => String(f.name || '').normalize('NFKC').trim()).filter(Boolean)
    if (current && !options.includes(current)) options.push(current)
    rows.push(<OptionSelect key={key} label={label} ariaLabel={label} value={current} disabled={!options.length} options={options.map((o) => ({ value: o, label: o }))} onChange={onPick} />)
  }

  binding.modifiers?.forEach((item, i) =>
    pushSelect(`mod-${i}`, t('settingPanel.trpgRule.fieldReference.modifier', { index: i + 1 }), item.source, item.field_id, (field_id) =>
      onChange({ modifiers: updateAt(binding.modifiers, i, (c) => ({ ...c, field_id })) })))
  binding.narrative_state_refs?.forEach((item, i) => {
    if (item.source !== 'scene') {
      pushSelect(`nar-${i}`, t('settingPanel.trpgRule.fieldReference.narrative', { index: i + 1 }), item.source, item.field_id, (field_id) =>
        onChange({ narrative_state_refs: updateAt(binding.narrative_state_refs, i, (c) => ({ ...c, field_id })) }))
    }
  })
  binding.outcome_state_changes?.forEach((outcome, oi) =>
    outcome.state_changes?.forEach((item, ci) => {
      pushSelect(`out-${oi}-${ci}`, t('settingPanel.trpgRule.fieldReference.outcome', { outcome: outcome.outcome || '-', index: ci + 1 }), item.source, item.field_id, (field_id) =>
        onChange({ outcome_state_changes: updateAt(binding.outcome_state_changes, oi, (o) => ({ ...o, state_changes: updateAt(o.state_changes, ci, (c) => ({ ...c, field_id })) })) }))
      item.change_formula?.terms?.forEach((term, ti) =>
        pushSelect(`frm-${oi}-${ci}-${ti}`, t('settingPanel.trpgRule.fieldReference.formula', { index: ti + 1 }), term.source, term.field_id, (field_id) =>
          onChange({
            outcome_state_changes: updateAt(binding.outcome_state_changes, oi, (o) => ({
              ...o,
              state_changes: updateAt(o.state_changes, ci, (c) => ({
                ...c,
                change_formula: { ...c.change_formula, terms: updateAt(c.change_formula?.terms, ti, (tm) => ({ ...tm, field_id })) },
              })),
            })),
          })))
    }))

  return (
    <div role="group" aria-label={t('settingPanel.trpgRule.fieldReferences')} className="grid gap-2 rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2.5">
      <div>
        <div className="text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settingPanel.trpgRule.fieldReferences')}</div>
        <div className="mt-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.fieldReferencesDesc')}</div>
      </div>
      {rows.length ? <div className={fieldGridClassName}>{rows}</div> : <div className="text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.fieldReferencesEmpty')}</div>}
    </div>
  )
}

function OptionSelect({ label, ariaLabel, value, options, disabled, onChange }: {
  label: string
  ariaLabel?: string
  value: string
  options: Array<{ value: string; label: string }>
  disabled?: boolean
  onChange: (value: string) => void
}) {
  return (
    <Field label={label}>
      <Select value={value} onValueChange={onChange} disabled={disabled}>
        <SelectTrigger aria-label={ariaLabel} className={selectClassName}><SelectValue /></SelectTrigger>
        <SelectContent className="nova-panel border text-[var(--nova-text)]">
          <SelectGroup>
            {options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  )
}

function JsonArrayEditor({ label, value, onChange, onValidChange }: {
  label: string
  value: unknown
  onChange: (value: unknown) => void
  onValidChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const inputId = useId()
  const errorId = useId()
  const formatted = formatPresetJSON(value ?? [])
  const [text, setText] = useState(formatted)
  const [error, setError] = useState('')

  useEffect(() => { setText(formatted); setError(''); onValidChange(true) }, [formatted, onValidChange])

  const update = (next: string) => {
    setText(next)
    try {
      const parsed = JSON.parse(next)
      if (!Array.isArray(parsed)) throw new Error(t('settingPanel.presetConfig.jsonArrayRequired'))
      setError(''); onValidChange(true); onChange(parsed)
    } catch (err) {
      setError(err instanceof Error ? err.message : t('settingPanel.storyDirector.invalidJSON'))
      onValidChange(false)
    }
  }

  return (
    <Field label={label} htmlFor={inputId} error={error || undefined} errorId={error ? errorId : undefined}>
      <Textarea
        id={inputId}
        autoResize={false}
        className="nova-field min-h-28 resize-y font-mono text-xs leading-5 shadow-none focus-visible:ring-0"
        value={text}
        aria-invalid={Boolean(error)}
        aria-describedby={error ? errorId : undefined}
        onChange={(e) => update(e.target.value)}
      />
    </Field>
  )
}

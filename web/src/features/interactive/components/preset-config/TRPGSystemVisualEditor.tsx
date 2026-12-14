import { useEffect, useId, useState, type ReactNode } from 'react'
import { Copy, Database, Dice5, ExternalLink, Plus, Scale, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import { isRecord } from '../../story-helpers'
import type {
  ActorStateModule, ActorStateTemplate, EventPackageModule, RuleCheck, RuleComputedStateChange,
  RuleNarrativeStateRef, RuleOutcomeStateChangeBinding, RuleStateBinding, RuleStateBindingModifier,
  RuleStateChangeFormula, RuleStateFormulaTerm, StoryDirectorActorStateSystem, StoryDirectorTRPGSystem,
} from '../../types'
import {
  cloneWithNewId, formatPresetJSON, itemKey, joinListInput, nextPresetId, parseNumberInput,
  presetActionButtonClassName as actionBtnCls, presetDetailScrollPaneClassName as detailPaneCls,
  PresetField as Field, presetFieldGridClassName as fieldGridCls, presetIconActionClassName as iconBtnCls,
  presetInputClassName as inputCls, presetNestedEditorShellClassName as nestedShellCls,
  PresetSelect, PresetTabsList, splitListInput, useTabbedCollection,
} from './PresetEditorChrome'

export const RULE_FAILURE_POLICY_OPTIONS = ['fail_forward', 'success_at_cost', 'blocked', 'hard_failure'] as const
const ROUNDING_OPTIONS = ['none', 'floor', 'ceil', 'nearest'] as const
const ACTOR_TARGET = ['actor', 'target'] as const
const TEXTAREA_CLS = 'nova-field resize-y text-xs leading-5 shadow-none focus-visible:ring-0'

const DEFAULT_RULE_TEMPLATES: RuleCheck[] = [{
  id: 'balanced-dice-check', label: '均衡 d20 检定', dice: '1d20', modifier: 0, failure_policy: 'fail_forward',
  difficulty_guidance: '默认 normal。角色有明确能力、合适工具、合理计划或环境优势时降一档；时间压力、敌对环境、信息不足、受伤或连续失败后升一档。',
  state_effect_guidance: '失败优先落到可承接的状态变化：资源消耗、警戒度、关系损伤、位置暴露、时间压力或后续劣势；避免因一次失败直接卡死剧情。',
  trigger: '玩家行动存在风险、不确定性和有意义的失败后果时使用；没有风险、结果显然、或玩家方案已直接解决问题时不要检定。',
  must_check_examples: ['在守卫逼近时强行撬锁。', '试图说服立场摇摆的关键 NPC。', '冒险穿越正在崩塌的桥。'],
  skip_check_examples: ['观察没有风险的空房间。', '和友善同伴闲聊。', '使用正确钥匙打开普通门。'],
  success_hint: '成功时让行动达成核心目标，并给出清楚收益、线索、位置或关系推进。',
  failure_hint: '失败时保留剧情推进空间，但写清楚代价、阻碍、资源消耗、关系变化或新的危险选择。',
}]

export const defaultRuleTemplates = (): RuleCheck[] => DEFAULT_RULE_TEMPLATES.map((t) => ({ ...t, must_check_examples: [...(t.must_check_examples || [])], skip_check_examples: [...(t.skip_check_examples || [])] }))
export const normalizeTRPGSystem = (value: StoryDirectorTRPGSystem | undefined): StoryDirectorTRPGSystem => ({
  rule_templates: (value?.rule_templates?.length ? value.rule_templates : defaultRuleTemplates()).slice(0, 1).map((item, i) => normalizeRuleTemplate(item, i)),
})

function mapRecords<T>(value: unknown, limit: number, fn: (source: Partial<T>, index: number) => T | null): T[] | undefined {
  if (!Array.isArray(value)) return undefined
  const out = value.slice(0, limit).map((item, i) => (isRecord(item) ? fn(item as Partial<T>, i) : null)).filter((item): item is T => Boolean(item))
  return out.length ? out : undefined
}
const uniqLines = (v: unknown) => Array.from(new Set((Array.isArray(v) ? v : []).map((x) => String(x || '').trim()).filter(Boolean))).slice(0, 8)
const nfkc = (v: unknown) => String(v || '').normalize('NFKC').trim()
const num = (v: unknown, fallback: number) => (Number.isFinite(Number(v)) ? Number(v) : fallback)
const optNum = (v: unknown) => (Number.isFinite(Number(v)) ? Number(v) : undefined)
const opt = <T extends string>(v: unknown, options: readonly T[], fallback: T): T => (options.includes(String(v || '').trim() as T) ? (String(v || '').trim() as T) : fallback)
const valuePath = (v: unknown) => { if (!Array.isArray(v)) return undefined; const out = v.slice(0, 24).map(nfkc).filter(Boolean); return out.length ? out : undefined }
const updateAt = <T,>(list: T[] | undefined, index: number, map: (item: T) => T) => list?.map((item, i) => (i === index ? map(item) : item))

export function normalizeRuleTemplate(item: Partial<RuleCheck>, index = 0): RuleCheck {
  const id = String(item.id || `rule-${index + 1}`).trim()
  return {
    id, label: item.label == null ? id : String(item.label), dice: '1d20', modifier: num(item.modifier, 0),
    failure_policy: opt(item.failure_policy, RULE_FAILURE_POLICY_OPTIONS, 'fail_forward'),
    difficulty_guidance: String(item.difficulty_guidance || ''), state_effect_guidance: String(item.state_effect_guidance || ''),
    trigger: String(item.trigger || ''), must_check_examples: uniqLines(item.must_check_examples), skip_check_examples: uniqLines(item.skip_check_examples),
    success_hint: String(item.success_hint || ''), failure_hint: String(item.failure_hint || ''),
    state_bindings: mapRecords<RuleStateBinding>(item.state_bindings, 12, (s, i) => {
      const bindId = String(s.id || `binding-${i + 1}`).trim()
      return !bindId ? null : {
        id: bindId, label: String(s.label || bindId), trigger: String(s.trigger || ''),
        actor_template_id: String(s.actor_template_id || '').trim(), target_template_id: String(s.target_template_id || '').trim(),
        modifiers: mapRecords<RuleStateBindingModifier>(s.modifiers, 24, (m) => { const fid = nfkc(m.field_id); return fid ? { source: opt(m.source, ACTOR_TARGET, 'actor'), field_id: fid, value_path: valuePath(m.value_path), effect: opt(m.effect, ['advantage', 'resistance'] as const, 'advantage'), scale: num(m.scale, 1), offset: num(m.offset, 0), min: optNum(m.min), max: optNum(m.max), rounding: opt(m.rounding, ROUNDING_OPTIONS, 'nearest'), required: m.required !== false } : null }),
        narrative_state_refs: mapRecords<RuleNarrativeStateRef>(s.narrative_state_refs, 24, (r) => ({ source: opt(r.source, ['actor', 'target', 'scene'] as const, 'actor'), field_id: nfkc(r.field_id), usage: opt(r.usage, ['check_decision', 'difficulty', 'outcome_design', 'prose'] as const, 'outcome_design'), guidance: String(r.guidance || '') })),
        outcome_state_changes: mapRecords<RuleOutcomeStateChangeBinding>(s.outcome_state_changes, 24, (o) => {
          const state_changes = mapRecords<RuleComputedStateChange>(o.state_changes, 24, (c) => {
            const fid = nfkc(c.field_id), f = isRecord(c.change_formula) ? (c.change_formula as Partial<RuleStateChangeFormula>) : {}
            return fid ? {
              source: opt(c.source, ACTOR_TARGET, 'actor'), field_id: fid, reason: String(c.reason || ''),
              change_formula: {
                base: num(f.base, 0), min: optNum(f.min), max: optNum(f.max), rounding: opt(f.rounding, ROUNDING_OPTIONS, 'nearest'),
                terms: mapRecords<RuleStateFormulaTerm>(f.terms, 24, (t) => { const tf = nfkc(t.field_id); return tf ? { source: opt(t.source, ACTOR_TARGET, 'actor'), field_id: tf, value_path: valuePath(t.value_path), scale: num(t.scale, 1), offset: num(t.offset, 0) } : null }),
              },
            } : null
          })
          return state_changes?.length ? { outcome: opt(o.outcome, ['critical_success', 'success', 'failure', 'critical_failure'] as const, 'success'), state_changes } : null
        }),
      }
    }),
  }
}

export function TRPGSystemVisualEditor({
  value, actorStateId, actorStates = [], onChange, onActorStateChange, onOpenActorState, onValidityChange,
}: {
  value: StoryDirectorTRPGSystem; actorStateId?: string; actorStates?: ActorStateModule[]
  onChange: (value: StoryDirectorTRPGSystem) => void; onActorStateChange?: (id: string) => void; onOpenActorState?: (id: string) => void; onValidityChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const [bindingsValid, setBindingsValid] = useState(true), [activeSection, setActiveSection] = useState('when')
  useEffect(() => onValidityChange(bindingsValid), [bindingsValid, onValidityChange])

  const active = normalizeTRPGSystem(value).rule_templates?.[0] || defaultRuleTemplates()[0]
  const selectedActorState = actorStates.find((item) => item.id === actorStateId)
  const patchActive = (patch: Partial<RuleCheck>) => onChange({ ...value, rule_templates: [normalizeRuleTemplate({ ...active, ...patch }, 0)] })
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
              <span className="flex min-w-0 flex-col items-start"><span className="text-xs font-semibold">{label}</span><span className="trpg-workflow-tab-description line-clamp-2 text-[10px] font-normal leading-4 text-[var(--nova-text-faint)]">{description}</span></span>
            </TabsTrigger>
          ))}
        </TabsList>
      </div>
      <TabsContent value="when" className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <Field label={t('settingPanel.orchestration.ruleLabel')}><Input className={inputCls} value={active.label || ''} onChange={(e) => patchActive({ label: e.target.value })} /></Field>
          <Field label={t('settingPanel.trpgRule.trigger')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.trigger || ''} onChange={(e) => patchActive({ trigger: e.target.value })} /></Field>
          <div className={fieldGridCls}>
            <Field label={t('settingPanel.trpgRule.mustCheckExamples')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-32`} value={(active.must_check_examples || []).join('\n')} onChange={(e) => patchActive({ must_check_examples: uniqLines(e.target.value.split(/\r?\n/)) })} placeholder={t('settingPanel.trpgRule.examplesPlaceholder')} /></Field>
            <Field label={t('settingPanel.trpgRule.skipCheckExamples')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-32`} value={(active.skip_check_examples || []).join('\n')} onChange={(e) => patchActive({ skip_check_examples: uniqLines(e.target.value.split(/\r?\n/)) })} placeholder={t('settingPanel.trpgRule.examplesPlaceholder')} /></Field>
          </div>
        </section>
      </TabsContent>
      <TabsContent value="outcome" className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <div className={fieldGridCls}>
            <Field label={t('settingPanel.trpgRule.dice')}><Input className={inputCls} value={t('settingPanel.trpgRule.fixedD20')} disabled /></Field>
            <Field label={t('settingPanel.trpgRule.modifier')}><Input className={inputCls} inputMode="decimal" value={String(active.modifier ?? 0)} onChange={(e) => patchActive({ modifier: parseNumberInput(e.target.value) })} /></Field>
            <PresetSelect label={t('settingPanel.trpgRule.failurePolicy')} value={active.failure_policy || 'fail_forward'} options={RULE_FAILURE_POLICY_OPTIONS.map((v) => ({ value: v, label: t(`settingPanel.trpgRule.failurePolicy.${v}`) }))} onChange={(failure_policy) => patchActive({ failure_policy })} />
          </div>
          <div className={fieldGridCls}>
            <Field label={t('settingPanel.trpgRule.difficultyGuidance')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-28`} value={active.difficulty_guidance || ''} onChange={(e) => patchActive({ difficulty_guidance: e.target.value })} /></Field>
            <Field label={t('settingPanel.trpgRule.stateEffectGuidance')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-28`} value={active.state_effect_guidance || ''} onChange={(e) => patchActive({ state_effect_guidance: e.target.value })} /></Field>
          </div>
          <div className={fieldGridCls}>
            <Field label={t('settingPanel.trpgRule.successHint')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.success_hint || ''} onChange={(e) => patchActive({ success_hint: e.target.value })} /></Field>
            <Field label={t('settingPanel.trpgRule.failureHint')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-24`} value={active.failure_hint || ''} onChange={(e) => patchActive({ failure_hint: e.target.value })} /></Field>
          </div>
        </section>
      </TabsContent>
      <TabsContent value="state" forceMount hidden={activeSection !== 'state'} className="mt-0">
        <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
          <div className={`${fieldGridCls} items-end`}>
            <PresetSelect label={t('settingPanel.trpgRule.actorStateBinding')} value={actorStateId || '__none__'} options={[{ value: '__none__', label: t('settingPanel.trpgRule.noActorStateBinding') }, ...actorStates.map((item) => ({ value: item.id, label: item.name || item.id }))]} onChange={(next) => onActorStateChange?.(next === '__none__' ? '' : next)} />
            {selectedActorState && onOpenActorState && <Button type="button" variant="outline" size="sm" className={actionBtnCls} onClick={() => onOpenActorState(selectedActorState.id)}><ExternalLink data-icon="inline-start" />{t('settingPanel.trpgRule.flow.openState')}</Button>}
          </div>
          <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t(selectedActorState ? 'settingPanel.trpgRule.flow.stateDesc' : 'settingPanel.trpgRule.flow.chooseStateFirst')}</p>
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
  value: RuleStateBinding[]; actorState?: StoryDirectorActorStateSystem; onChange: (value: RuleStateBinding[]) => void; onValidChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const [validity, setValidity] = useState({ mod: true, ref: true, chg: true })
  const templates = actorState?.templates || []
  const setItems = (items: RuleStateBinding[]) => onChange(items.slice(0, 12))
  const { activeId, setActiveId, active, patchActive, appendItem, deleteActive } = useTabbedCollection(value, 'binding', setItems)
  useEffect(() => onValidChange(validity.mod && validity.ref && validity.chg), [onValidChange, validity])

  const addBinding = () => appendItem({ id: nextPresetId('binding'), label: '', trigger: '', actor_template_id: templates[0]?.id || '', modifiers: [], narrative_state_refs: [], outcome_state_changes: [] })
  const templateField = (label: string, val: string, allowEmpty: boolean, onChangeVal: (v: string) => void) =>
    templates.length ? (
      <PresetSelect label={label} value={val || (allowEmpty ? '__none__' : templates[0]?.id || '__none__')} options={[...(allowEmpty ? [{ value: '__none__', label: t('settingPanel.trpgRule.noTargetTemplate') }] : []), ...templates.filter((tpl) => tpl.id).map((tpl) => ({ value: tpl.id, label: tpl.name || tpl.id }))]} onChange={(next) => onChangeVal(next === '__none__' ? '' : next)} />
    ) : <Field label={label}><Input className={inputCls} value={val} onChange={(e) => onChangeVal(e.target.value)} /></Field>

  return (
    <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0"><div className="text-xs font-medium text-[var(--nova-text)]">{t('settingPanel.trpgRule.stateBindings')}</div><div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.stateBindingsDesc')}</div></div>
        <Button type="button" className={actionBtnCls} variant="outline" size="sm" onClick={addBinding} disabled={value.length >= 12}><Plus data-icon="inline-start" />{t('settingPanel.trpgRule.addBinding')}</Button>
      </div>
      <div className={nestedShellCls}>
        <PresetTabsList
          items={value} activeId={activeId} getId={(item, i) => itemKey(item, i, 'binding')}
          getTitle={(item, i) => item.label || item.id || `${t('settingPanel.trpgRule.binding')} ${i + 1}`}
          getSubtitle={(item) => `${item.actor_template_id || '-'}${item.target_template_id ? ` -> ${item.target_template_id}` : ''}`}
          addLabel={t('settingPanel.trpgRule.addBinding')} emptyLabel={t('settingPanel.trpgRule.emptyBindings')}
          layout="rail" testIdPrefix="trpg-state-bindings" onAdd={addBinding} onActiveIdChange={setActiveId} onItemsChange={setItems}
        />
        <div className={detailPaneCls}>
          {active ? (
            <div className="grid gap-3">
              <div className="flex justify-end gap-2">
                <Button type="button" className={iconBtnCls} variant="outline" size="icon" onClick={() => appendItem(cloneWithNewId(active, 'binding'))} aria-label={t('settingPanel.presetConfig.copy')}><Copy data-icon="inline-start" /></Button>
                <Button type="button" className={iconBtnCls} variant="outline" size="icon" onClick={deleteActive} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
              </div>
              <div className={fieldGridCls}>
                <Field label={t('settingPanel.presetConfig.id')}><Input className={inputCls} value={active.id || ''} onChange={(e) => patchActive({ id: e.target.value })} /></Field>
                <Field label={t('settingPanel.field.name')}><Input className={inputCls} value={active.label || ''} onChange={(e) => patchActive({ label: e.target.value })} /></Field>
                {templateField(t('settingPanel.trpgRule.actorTemplate'), active.actor_template_id || '', false, (actor_template_id) => patchActive({ actor_template_id }))}
                {templateField(t('settingPanel.trpgRule.targetTemplate'), active.target_template_id || '', true, (target_template_id) => patchActive({ target_template_id }))}
              </div>
              <Field label={t('settingPanel.trpgRule.trigger')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-16`} value={active.trigger || ''} onChange={(e) => patchActive({ trigger: e.target.value })} /></Field>
              <StateFieldReferenceEditor binding={active} templates={templates} onChange={patchActive} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.modifiers')} value={active.modifiers || []} onChange={(modifiers) => patchActive({ modifiers: modifiers as RuleStateBinding['modifiers'] })} onValidChange={(mod) => setValidity((v) => ({ ...v, mod }))} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.narrativeStateRefs')} value={active.narrative_state_refs || []} onChange={(narrative_state_refs) => patchActive({ narrative_state_refs: narrative_state_refs as RuleStateBinding['narrative_state_refs'] })} onValidChange={(ref) => setValidity((v) => ({ ...v, ref }))} />
              <JsonArrayEditor label={t('settingPanel.trpgRule.outcomeStateChanges')} value={active.outcome_state_changes || []} onChange={(outcome_state_changes) => patchActive({ outcome_state_changes: outcome_state_changes as RuleStateBinding['outcome_state_changes'] })} onValidChange={(chg) => setValidity((v) => ({ ...v, chg }))} />
            </div>
          ) : <div className="flex min-h-48 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-8 text-center text-xs text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.emptyBindings')}</div>}
        </div>
      </div>
    </section>
  )
}

function StateFieldReferenceEditor({ binding, templates, onChange }: { binding: RuleStateBinding; templates: ActorStateTemplate[]; onChange: (patch: Partial<RuleStateBinding>) => void }) {
  const { t } = useTranslation()
  const rows: ReactNode[] = []
  const pushSelect = (key: string, label: string, source: string | undefined, fieldId: string | undefined, onPick: (field_id: string) => void) => {
    const tplId = source === 'target' ? binding.target_template_id : binding.actor_template_id, current = nfkc(fieldId)
    const options = (templates.find((tpl) => tpl.id === tplId)?.fields || []).map((f) => nfkc(f.name)).filter(Boolean)
    if (current && !options.includes(current)) options.push(current)
    rows.push(<PresetSelect key={key} label={label} ariaLabel={label} value={current} disabled={!options.length} options={options.map((o) => ({ value: o, label: o }))} onChange={onPick} />)
  }
  binding.modifiers?.forEach((item, i) => pushSelect(`mod-${i}`, t('settingPanel.trpgRule.fieldReference.modifier', { index: i + 1 }), item.source, item.field_id, (field_id) => onChange({ modifiers: updateAt(binding.modifiers, i, (c) => ({ ...c, field_id })) })))
  binding.narrative_state_refs?.forEach((item, i) => { if (item.source !== 'scene') pushSelect(`nar-${i}`, t('settingPanel.trpgRule.fieldReference.narrative', { index: i + 1 }), item.source, item.field_id, (field_id) => onChange({ narrative_state_refs: updateAt(binding.narrative_state_refs, i, (c) => ({ ...c, field_id })) })) })
  binding.outcome_state_changes?.forEach((outcome, oi) => outcome.state_changes?.forEach((item, ci) => {
    pushSelect(`out-${oi}-${ci}`, t('settingPanel.trpgRule.fieldReference.outcome', { outcome: outcome.outcome || '-', index: ci + 1 }), item.source, item.field_id, (field_id) => onChange({ outcome_state_changes: updateAt(binding.outcome_state_changes, oi, (o) => ({ ...o, state_changes: updateAt(o.state_changes, ci, (c) => ({ ...c, field_id })) })) }))
    item.change_formula?.terms?.forEach((term, ti) => pushSelect(`frm-${oi}-${ci}-${ti}`, t('settingPanel.trpgRule.fieldReference.formula', { index: ti + 1 }), term.source, term.field_id, (field_id) => onChange({ outcome_state_changes: updateAt(binding.outcome_state_changes, oi, (o) => ({ ...o, state_changes: updateAt(o.state_changes, ci, (c) => ({ ...c, change_formula: { ...c.change_formula, terms: updateAt(c.change_formula?.terms, ti, (tm) => ({ ...tm, field_id })) } })) })) })))
  }))
  return (
    <div role="group" aria-label={t('settingPanel.trpgRule.fieldReferences')} className="grid gap-2 rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2.5">
      <div><div className="text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settingPanel.trpgRule.fieldReferences')}</div><div className="mt-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.fieldReferencesDesc')}</div></div>
      {rows.length ? <div className={fieldGridCls}>{rows}</div> : <div className="text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.trpgRule.fieldReferencesEmpty')}</div>}
    </div>
  )
}

function JsonArrayEditor({ label, value, onChange, onValidChange }: { label: string; value: unknown; onChange: (value: unknown) => void; onValidChange: (valid: boolean) => void }) {
  const { t } = useTranslation()
  const inputId = useId(), errorId = useId(), formatted = formatPresetJSON(value ?? [])
  const [text, setText] = useState(formatted), [error, setError] = useState('')
  useEffect(() => { setText(formatted); setError(''); onValidChange(true) }, [formatted, onValidChange])
  const update = (next: string) => {
    setText(next)
    try {
      const parsed = JSON.parse(next)
      if (!Array.isArray(parsed)) throw new Error(t('settingPanel.presetConfig.jsonArrayRequired'))
      setError(''); onValidChange(true); onChange(parsed)
    } catch (err) { setError(err instanceof Error ? err.message : t('settingPanel.storyDirector.invalidJSON')); onValidChange(false) }
  }
  return (
    <Field label={label} htmlFor={inputId} error={error || undefined} errorId={error ? errorId : undefined}>
      <Textarea id={inputId} autoResize={false} className="nova-field min-h-28 resize-y font-mono text-xs leading-5 shadow-none focus-visible:ring-0" value={text} aria-invalid={Boolean(error)} aria-describedby={error ? errorId : undefined} onChange={(e) => update(e.target.value)} />
    </Field>
  )
}

export function EventPackageVisualEditor({ value, onChange, onValidityChange }: { value: EventPackageModule; onChange: (value: EventPackageModule) => void; onValidityChange: (valid: boolean) => void }) {
  const { t } = useTranslation()
  const cards = value.events || [], setCards = (events: EventPackageModule['events']) => onChange({ ...value, events })
  const { activeId, setActiveId, active: activeCard, patchActive: patchCard, appendItem: appendCard, deleteActive: deleteCard } = useTabbedCollection(cards, 'card', setCards)
  useEffect(() => onValidityChange(true), [onValidityChange])
  return (
    <div className="preset-visual-editor-shell grid h-full min-h-0 min-w-0 gap-3 overflow-hidden" data-testid="event-package-card-editor">
      <PresetTabsList
        items={cards} activeId={activeId} getId={(c, i) => itemKey(c, i, 'card')}
        getTitle={(c, i) => c.type_name || c.id || `${t('settingPanel.presetConfig.eventCard')} ${i + 1}`}
        getSubtitle={(c) => [c.category, c.intensity].filter(Boolean).join(' · ')}
        addLabel={t('settingPanel.presetConfig.addEventCard')} emptyLabel={t('settingPanel.presetConfig.eventCards')}
        layout="rail" testIdPrefix="event-package-cards" onAdd={() => appendCard({ id: nextPresetId('event-card'), type_name: '', enabled: true })} onActiveIdChange={setActiveId} onItemsChange={setCards}
      />
      <div className={detailPaneCls} data-testid="event-package-card-detail-scroll">
        {activeCard ? (
          <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
            <div className="flex justify-end gap-2">
              <Button className={iconBtnCls} variant="outline" size="icon-sm" onClick={() => appendCard(cloneWithNewId(activeCard, 'event-card'))} aria-label={t('settingPanel.presetConfig.copy')}><Copy data-icon="inline-start" /></Button>
              <Button className={iconBtnCls} variant="outline" size="icon-sm" onClick={deleteCard} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
            </div>
            <div className={fieldGridCls}>
              <Field label={t('settingPanel.presetConfig.id')}><Input className={inputCls} value={activeCard.id || ''} onChange={(e) => patchCard({ id: e.target.value })} /></Field>
              <Field label={t('settingPanel.presetConfig.typeName')}><Input className={inputCls} value={activeCard.type_name || ''} onChange={(e) => patchCard({ type_name: e.target.value })} /></Field>
              <Field label={t('settingPanel.orchestration.category')}><Input className={inputCls} value={activeCard.category || ''} onChange={(e) => patchCard({ category: e.target.value })} /></Field>
              <Field label={t('settingPanel.field.tags')}><Input className={inputCls} value={joinListInput(activeCard.tags)} onChange={(e) => patchCard({ tags: splitListInput(e.target.value) })} /></Field>
              <Field label={t('settingPanel.presetConfig.intensity')}><Input className={inputCls} value={activeCard.intensity || ''} onChange={(e) => patchCard({ intensity: e.target.value })} /></Field>
              <div className="flex items-end">
                <div className="flex h-9 w-full items-center justify-between gap-2 rounded-[14px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 shadow-[inset_0_1px_0_rgba(255,255,255,0.04)]">
                  <span className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.field.enabled')}</span>
                  <Switch checked={activeCard.enabled !== false} onCheckedChange={(enabled) => patchCard({ enabled })} />
                </div>
              </div>
            </div>
            <Field label={t('settingPanel.presetConfig.descriptionMarkdown')}><Textarea autoResize={false} className={`${TEXTAREA_CLS} min-h-28`} value={activeCard.description_markdown || ''} onChange={(e) => patchCard({ description_markdown: e.target.value })} /></Field>
          </section>
        ) : <div className="flex min-h-48 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-8 text-center text-xs text-[var(--nova-text-faint)]">{t('settingPanel.presetConfig.emptyEventCards')}</div>}
      </div>
    </div>
  )
}

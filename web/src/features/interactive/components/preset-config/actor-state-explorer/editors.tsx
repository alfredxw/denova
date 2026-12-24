import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { DndContext, DragOverlay, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { Braces, Eye, GripVertical, Hash, Layers, Plus, Sparkle, Trash2, type LucideIcon } from 'lucide-react'
import { AnimatePresence, motion } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { novaEase } from '@/features/motion/motion-tokens'
import { cn } from '@/lib/utils'
import type { ActorStateField, ActorStateInitialActor, ActorStateTemplate, ActorTraitDefinition, ActorTraitPool } from '../../../types'
import { formatPresetJSON, nextPresetId, parseNumberInput } from '../PresetEditorChrome'
import {
  actorNodeId, actorStateFieldNameHasPathSeparator, fieldNodeId, findNode, normalizeStateName,
  poolNodeId, replaceAt, templateNodeId, traitNodeId, type ExplorerProps, type TreeNode,
} from './ActorStateExplorer'

const FIELD_TYPES = ['number', 'string', 'bool', 'enum', 'object', 'list'] as const
const KNOWN_FIELD_TYPES = new Set<string>(FIELD_TYPES)
const DISPLAY_OPTIONS = ['auto', 'stat', 'inline', 'block', 'list'] as const
const TYPE_DEFAULTS: Record<string, unknown> = { number: 0, string: '', bool: false, object: {}, list: [] }
const INPUT_CLS = 'nova-field h-8 text-xs focus-visible:ring-0'
const TEXTAREA_CLS = 'nova-field min-h-[48px] resize-none text-xs focus-visible:ring-0'
const KV_ICON_CLS = 'flex size-8 shrink-0 items-center justify-center text-[var(--nova-text-faint)] opacity-0 transition-opacity hover:bg-[var(--nova-hover)] group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 [@media(pointer:coarse)]:opacity-100'

const FieldTypeBadge = ({ type }: { type: string }) => (
  <Badge variant="outline" className={cn('h-5 rounded-full border-[var(--nova-border)] px-1.5 text-[10px] font-medium', KNOWN_FIELD_TYPES.has(type) ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]' : 'bg-[var(--nova-surface)] text-[var(--nova-text-faint)]')}>{type}</Badge>
)
const DetailGrid = ({ children, className }: { children: ReactNode; className?: string }) => (
  <div className={cn('grid items-start gap-5', className)} style={{ gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 320px), 1fr))' }}>{children}</div>
)
const DetailField = ({ label, children }: { label: string; children: ReactNode }) => (
  <div className="space-y-1"><label className="text-[11px] text-[var(--nova-text-faint)]">{label}</label>{children}</div>
)
const DetailSelect = ({ label, ariaLabel, value, options, onChange, contentClassName = 'nova-panel border text-[var(--nova-text)]' }: {
  label: string; ariaLabel?: string; value: string; options: Array<{ value: string; label: string }>; onChange: (v: string) => void; contentClassName?: string
}) => (
  <DetailField label={label}>
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger className="nova-field h-8 text-xs focus:ring-0" aria-label={ariaLabel}><SelectValue /></SelectTrigger>
      <SelectContent className={contentClassName}><SelectGroup>{options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectGroup></SelectContent>
    </Select>
  </DetailField>
)
const DetailSectionHeader = ({ title, badge, onAdd, addLabel }: { title: string; badge?: string | number; onAdd?: () => void; addLabel?: string }) => (
  <div className="flex items-center justify-between">
    <div className="flex items-center gap-2">
      <span className="text-[11px] font-semibold text-[var(--nova-text-faint)]">{title}</span>
      {badge !== undefined && <span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{badge}</span>}
    </div>
    {onAdd && addLabel && <Button type="button" variant="ghost" size="sm" className="h-7 rounded-full px-2.5 text-[11px] text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={onAdd}><Plus className="mr-1 h-3.5 w-3.5" />{addLabel}</Button>}
  </div>
)
const DetailEmptyHint = ({ text, compact = false }: { text: string; compact?: boolean }) => (
  <div className={cn('rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 text-center text-[11px] text-[var(--nova-text-faint)]', compact ? 'py-4' : 'py-6')}>{text}</div>
)
const DetailInlineRow = ({ icon: Icon, selected, onClick, title, badge, subtitle }: { icon: LucideIcon; selected: boolean; onClick: () => void; title: string; badge?: ReactNode; subtitle?: string }) => (
  <motion.div layout initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -4 }} transition={{ duration: 0.15, ease: novaEase }} className={cn('group flex min-h-10 cursor-pointer items-center gap-2 rounded-[9px] border px-2.5 py-1.5 transition-colors', selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)]' : 'border-transparent bg-transparent hover:bg-[var(--nova-hover)]')} onClick={onClick}>
    <Icon className={cn('h-3.5 w-3.5 shrink-0', selected ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-faint)]')} />
    <div className="min-w-0 flex-1">
      <div className="flex flex-wrap items-center gap-1.5"><span className="truncate text-[12px] font-medium text-[var(--nova-text)]">{title}</span>{badge}</div>
      {subtitle && <div className="mt-0.5 truncate text-[10px] text-[var(--nova-text-faint)]">{subtitle}</div>}
    </div>
  </motion.div>
)

function EntityInfoSection({ title, badge, id, name, namePlaceholder, onIdChange, onNameChange, children }: {
  title: string; badge?: string; id: string; name: string; namePlaceholder: string; onIdChange: (v: string) => void; onNameChange: (v: string) => void; children?: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <motion.section initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.2, ease: novaEase }} className="space-y-3">
      <DetailSectionHeader title={title} badge={badge} />
      <div className="grid gap-3 sm:grid-cols-2">
        <DetailField label="ID"><Input className={INPUT_CLS} value={id} onChange={(e) => onIdChange(e.target.value)} /></DetailField>
        <DetailField label={t('settingPanel.field.name')}><Input className={INPUT_CLS} value={name} onChange={(e) => onNameChange(e.target.value)} placeholder={namePlaceholder} /></DetailField>
      </div>
      {children}
    </motion.section>
  )
}

export function TemplateDetailEditor({ template, templateIndex, selectedId, tree, value, onChange, onIdChange, onSelect }: {
  template: ActorStateTemplate; templateIndex: number; selectedId: string; tree: TreeNode[]; value: ExplorerProps['value']
  onChange: (v: ExplorerProps['value']) => void; onIdChange: (nextId: string) => void; onSelect: (id: string) => void
}) {
  const { t } = useTranslation()
  const fields = template.fields || [], traitRules = template.trait_rules || [], traitPools = value.trait_pools || []
  const update = (patch: Partial<ActorStateTemplate>) => {
    const next = { ...template, ...patch }, templates = replaceAt(value.templates, templateIndex, next)
    if (patch.id === undefined || patch.id === template.id) { onChange({ ...value, templates }); return }
    onIdChange(templateNodeId(next, templateIndex))
    onChange({ ...value, templates, initial_actors: (value.initial_actors || []).map((a) => (a.template_id === template.id ? { ...a, template_id: next.id } : a)) })
  }
  return (
    <div className="space-y-5">
      <EntityInfoSection title={t('settingPanel.actorState.explorer.templateInfo')} id={template.id} name={template.name || ''} namePlaceholder={t('settingPanel.actorState.explorer.templateNamePlaceholder')} onIdChange={(id) => update({ id })} onNameChange={(name) => update({ name })}>
        <DetailField label={t('common.description')}><Textarea className="nova-field min-h-[60px] resize-none text-xs focus-visible:ring-0" value={template.description || ''} onChange={(e) => update({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.templateDescriptionPlaceholder')} /></DetailField>
      </EntityInfoSection>
      <DetailGrid>
        <section className="space-y-2">
          <DetailSectionHeader title={t('settingPanel.actorState.fields')} badge={fields.length} onAdd={() => update({ fields: [...fields, { name: t('settingPanel.actorState.explorer.newField', { count: fields.length + 1 }), type: 'string' }] })} addLabel={t('settingPanel.actorState.addField')} />
          <div className="space-y-1.5">
            <AnimatePresence initial={false}>
              {fields.map((field, fIndex) => {
                const nodeId = fieldNodeId(template.id, field, fIndex)
                return <DetailInlineRow key={fIndex} icon={Hash} selected={Boolean(findNode(tree, nodeId)) && nodeId === selectedId} onClick={() => onSelect(nodeId)} title={field.name || t('settingPanel.actorState.explorer.unnamedField')} badge={<FieldTypeBadge type={field.type} />} subtitle={t('settingPanel.actorState.explorer.nameIsId')} />
              })}
            </AnimatePresence>
            {!fields.length && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyTemplateFields')} />}
          </div>
        </section>
        <section className="space-y-2">
          <DetailSectionHeader title={t('settingPanel.actorState.explorer.templateTraitRules')} badge={traitRules.length} />
          <div className="space-y-1.5">
            {traitPools.map((pool) => {
              const rule = traitRules.find((c) => c.pool_id === pool.id)
              return (
                <motion.div layout key={pool.id} className={cn('rounded-[12px] border bg-[var(--nova-surface)] px-3 py-2.5 transition-colors', rule ? 'border-[var(--nova-accent)]/30' : 'border-[var(--nova-border)]')}>
                  <div className="flex items-center gap-2.5">
                    <Layers className={cn('h-3.5 w-3.5 shrink-0', rule ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-faint)]')} />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-[12px] font-medium text-[var(--nova-text)]">{pool.name || pool.id}</div>
                      <div className="truncate font-mono text-[10px] text-[var(--nova-text-faint)]">{pool.id} · {t('settingPanel.actorState.explorer.traitCount', { count: pool.traits?.length || 0 })}</div>
                    </div>
                    <Switch checked={Boolean(rule)} onCheckedChange={(checked) => update({ trait_rules: checked ? [...traitRules, { pool_id: pool.id, draw_count: 1 }] : traitRules.filter((r) => r.pool_id !== pool.id) })} aria-label={t('settingPanel.actorState.explorer.togglePoolForTemplate', { pool: pool.name || pool.id })} />
                  </div>
                  {rule && (
                    <div className="mt-2.5 flex items-center justify-between gap-3 border-t border-[var(--nova-border)] pt-2.5">
                      <label className="text-[11px] text-[var(--nova-text-faint)]" htmlFor={`trait-count-${template.id}-${pool.id}`}>{t('settingPanel.actorState.explorer.drawCountForPool')}</label>
                      <Input id={`trait-count-${template.id}-${pool.id}`} type="number" min={1} max={Math.max(1, pool.traits?.length || 1)} className="nova-field h-7 w-20 text-xs focus-visible:ring-0" value={rule.draw_count} onChange={(e) => update({ trait_rules: traitRules.map((r) => (r.pool_id === pool.id ? { ...r, draw_count: Math.max(1, Math.floor(Number(e.target.value) || 1)) } : r)) })} />
                    </div>
                  )}
                </motion.div>
              )
            })}
            {!traitPools.length && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyTraitLibrary')} />}
          </div>
        </section>
      </DetailGrid>
    </div>
  )
}

export function FieldDetailEditor({ field, fieldIndex, template, templateIndex, value, onChange, onIdChange }: {
  field: ActorStateField; fieldIndex: number; template: ActorStateTemplate; templateIndex: number; value: ExplorerProps['value']
  onChange: (v: ExplorerProps['value']) => void; onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()
  const updateField = (patch: Partial<ActorStateField>) => {
    const nextField = { ...field, ...patch }
    if (nextField.type !== 'number') nextField.max_field = undefined
    const fields = replaceAt(template.fields, fieldIndex, nextField).map((c) => (c.max_field === field.name ? { ...c, max_field: nextField.type === 'number' ? nextField.name : undefined } : c))
    const nextNodeId = fieldNodeId(template.id, nextField, fieldIndex)
    if (nextNodeId !== fieldNodeId(template.id, field, fieldIndex)) onIdChange(nextNodeId)
    const initial_actors = (value.initial_actors || []).map((actor) => {
      if (actor.template_id !== template.id || nextField.name === field.name || !actor.state || !(field.name in actor.state)) return actor
      const { [field.name]: prevVal, ...rest } = actor.state
      return { ...actor, state: { ...rest, [nextField.name]: prevVal } }
    })
    onChange({ ...value, templates: replaceAt(value.templates, templateIndex, { ...template, fields }), initial_actors })
  }

  const normalizedName = normalizeStateName(field.name)
  const nameConflict = normalizedName !== '' && (template.fields || []).some((c, i) => i !== fieldIndex && normalizeStateName(c.name) === normalizedName)
  const hasPathSeparator = actorStateFieldNameHasPathSeparator(field.name)
  const capacityCandidates = (template.fields || []).filter((c, i) => i !== fieldIndex && c.name && c.type === 'number' && !c.max_field)

  return (
    <div className="space-y-5">
      <motion.div initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.2, ease: novaEase }} className="flex flex-wrap items-center gap-2">
        <FieldTypeBadge type={field.type} /><span className="text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.nameIsId')}</span>
      </motion.div>
      <DetailGrid>
        <section className="space-y-3">
          <DetailSectionHeader title={t('settingPanel.actorState.explorer.fieldInfo')} />
          <DetailField label={t('settingPanel.field.name')}><Input className={INPUT_CLS} value={field.name || ''} onChange={(e) => updateField({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.fieldNamePlaceholder')} aria-invalid={hasPathSeparator || nameConflict || undefined} /></DetailField>
          {hasPathSeparator || nameConflict
            ? <div role="alert" className="rounded-[12px] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[11px] text-[var(--nova-danger)]">{t(hasPathSeparator ? 'settingPanel.actorState.explorer.pathSeparatorInvalid' : 'settingPanel.actorState.explorer.nameConflict')}</div>
            : <div className="rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-muted)]">{t('settingPanel.actorState.explorer.nameIdHelp')}</div>}
          <DetailSelect label={t('settingPanel.actorState.explorer.type')} value={field.type} options={FIELD_TYPES.map((ft) => ({ value: ft, label: ft }))} onChange={(type) => updateField({ type })} />
          <div className="grid gap-3 sm:grid-cols-2">
            <DetailField label={t('settingPanel.actorState.explorer.displayGroup')}><Input className={INPUT_CLS} value={field.group || ''} onChange={(e) => updateField({ group: e.target.value })} placeholder={t('settingPanel.actorState.explorer.displayGroupPlaceholder')} /></DetailField>
            <DetailSelect label={t('settingPanel.actorState.explorer.display')} value={field.display || 'auto'} options={DISPLAY_OPTIONS.map((d) => ({ value: d, label: t(`settingPanel.actorState.explorer.display.${d}`) }))} onChange={(v) => updateField({ display: v === 'auto' ? undefined : (v as ActorStateField['display']) })} />
          </div>
          <AnimatePresence>
            {field.type === 'number' && (
              <motion.div key="number-fields" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.15, ease: novaEase }} className="overflow-hidden">
                <div className="grid gap-3 pt-1 sm:grid-cols-2">
                  <DetailField label={t('settingPanel.actorState.explorer.minimum')}><Input className={INPUT_CLS} inputMode="decimal" value={field.min !== undefined ? String(field.min) : ''} onChange={(e) => updateField({ min: parseNumberInput(e.target.value) })} /></DetailField>
                  <DetailField label={t('settingPanel.actorState.explorer.maximum')}><Input className={INPUT_CLS} inputMode="decimal" disabled={Boolean(field.max_field)} value={field.max !== undefined ? String(field.max) : ''} onChange={(e) => updateField({ max: parseNumberInput(e.target.value) })} /></DetailField>
                </div>
                <DetailSelect label={t('settingPanel.actorState.explorer.capacityField')} ariaLabel={t('settingPanel.actorState.explorer.capacityField')} value={field.max_field ? `field:${field.max_field}` : 'none'} contentClassName="" options={[{ value: 'none', label: t('settingPanel.actorState.explorer.capacityFieldNone') }, ...capacityCandidates.map((c) => ({ value: `field:${c.name}`, label: c.name }))]} onChange={(name) => updateField({ max_field: name === 'none' ? undefined : name.slice('field:'.length), max: undefined })} />
                <p className="mt-1 text-xs text-muted-foreground">{t('settingPanel.actorState.explorer.capacityFieldHelp')}</p>
              </motion.div>
            )}
          </AnimatePresence>
          <AnimatePresence>
            {field.type === 'enum' && (
              <motion.div key="enum-fields" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.15, ease: novaEase }} className="overflow-hidden pt-1">
                <DetailField label={t('settingPanel.actorState.explorer.optionsLabel')}><Input className={INPUT_CLS} value={(field.options || []).join('，')} onChange={(e) => updateField({ options: e.target.value.split(/[，,]/).map((s) => s.trim()).filter(Boolean) })} placeholder={t('settingPanel.actorState.explorer.optionsPlaceholder')} /></DetailField>
              </motion.div>
            )}
          </AnimatePresence>
        </section>
        <div className="space-y-5">
          <section className="space-y-2">
            <DetailSectionHeader title={t('settingPanel.actorState.explorer.defaultValue')} />
            <StateValueEditor key={`${template.id}:${fieldIndex}:${field.type}`} type={field.type} value={field.default} onChange={(v) => updateField({ default: v })} options={field.options} min={field.min} max={field.max} maxLabel={field.max_field} />
          </section>
          <section className="space-y-3">
            <DetailSectionHeader title={t('settingPanel.actorState.explorer.instructions')} />
            <DetailField label={t('common.description')}><Textarea className={TEXTAREA_CLS} value={field.description || ''} onChange={(e) => updateField({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.fieldDescriptionPlaceholder')} /></DetailField>
            <DetailField label={t('settingPanel.actorState.updateInstruction')}><Textarea className={TEXTAREA_CLS} value={field.update_instruction || ''} onChange={(e) => updateField({ update_instruction: e.target.value })} placeholder={t('settingPanel.actorState.explorer.updateInstructionPlaceholder')} /></DetailField>
          </section>
        </div>
      </DetailGrid>
    </div>
  )
}

export function ActorDetailEditor({ actor, actorIndex, template, value, onChange, onIdChange }: {
  actor: ActorStateInitialActor; actorIndex: number; template?: ActorStateTemplate; value: ExplorerProps['value']
  onChange: (v: ExplorerProps['value']) => void; onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()
  const updateActor = (patch: Partial<ActorStateInitialActor>) => {
    const next = { ...actor, ...patch }, nextNodeId = actorNodeId(next, actorIndex)
    if (nextNodeId !== actorNodeId(actor, actorIndex)) onIdChange(nextNodeId)
    onChange({ ...value, initial_actors: replaceAt(value.initial_actors, actorIndex, next) })
  }
  return (
    <DetailGrid>
      <EntityInfoSection title={t('settingPanel.actorState.explorer.actorInfo')} id={actor.id} name={actor.name || ''} namePlaceholder={t('settingPanel.actorState.explorer.actorNamePlaceholder')} onIdChange={(id) => updateActor({ id })} onNameChange={(name) => updateActor({ name })}>
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailSelect label={t('settingPanel.actorState.template')} value={actor.template_id} options={(value.templates || []).map((item) => ({ value: item.id, label: item.name || item.id }))} onChange={(template_id) => updateActor({ template_id })} />
          <DetailField label={t('settingPanel.actorState.role')}><Input className={INPUT_CLS} value={actor.role || ''} onChange={(e) => updateActor({ role: e.target.value })} placeholder="protagonist / supporting / ..." /></DetailField>
        </div>
        <DetailField label={t('common.description')}><Textarea className={TEXTAREA_CLS} value={actor.description || ''} onChange={(e) => updateActor({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.actorDescriptionPlaceholder')} /></DetailField>
      </EntityInfoSection>
      <section className="space-y-2">
        <DetailSectionHeader title={t('settingPanel.actorState.initialState')} badge={template ? template.name || template.id : undefined} />
        {!template ? <DetailEmptyHint compact text={t('settingPanel.actorState.explorer.chooseTemplateFirst')} /> : !(template.fields?.length) ? <DetailEmptyHint compact text={t('settingPanel.actorState.explorer.noTemplateFields')} /> : (
          <div className="space-y-2">
            {template.fields.map((field) => (
              <div key={field.name} className="rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
                <div className="mb-1.5 flex flex-wrap items-center gap-1.5"><span className="text-[12px] font-medium text-[var(--nova-text)]">{field.name}</span><FieldTypeBadge type={field.type} /></div>
                <div className="mt-2"><StateValueEditor type={field.type} value={actor.state?.[field.name]} onChange={(v) => { const state = { ...(actor.state || {}) }; if (v === undefined || v === null || v === '') delete state[field.name]; else state[field.name] = v; updateActor({ state }) }} options={field.options} min={field.min} max={field.max} maxLabel={field.max_field} compact /></div>
              </div>
            ))}
          </div>
        )}
      </section>
    </DetailGrid>
  )
}

export function PoolDetailEditor({ pool, poolIndex, selectedId, value, onChange, onIdChange, onSelect }: {
  pool: ActorTraitPool; poolIndex: number; selectedId: string; value: ExplorerProps['value']
  onChange: (v: ExplorerProps['value']) => void; onIdChange: (nextId: string) => void; onSelect: (id: string) => void
}) {
  const { t } = useTranslation()
  const traits = pool.traits || []
  const updatePool = (patch: Partial<ActorTraitPool>) => {
    const next = { ...pool, ...patch }, nextNodeId = poolNodeId(next, poolIndex)
    const templates = patch.id !== undefined && patch.id !== pool.id ? (value.templates || []).map((tpl) => ({ ...tpl, trait_rules: (tpl.trait_rules || []).map((r) => (r.pool_id === pool.id ? { ...r, pool_id: next.id } : r)) })) : value.templates
    if (nextNodeId !== poolNodeId(pool, poolIndex)) onIdChange(nextNodeId)
    onChange({ ...value, templates, trait_pools: replaceAt(value.trait_pools, poolIndex, next) })
  }
  return (
    <DetailGrid>
      <EntityInfoSection title={t('settingPanel.actorState.explorer.poolInfo')} id={pool.id || ''} name={pool.name || ''} namePlaceholder={t('settingPanel.actorState.explorer.poolNamePlaceholder')} onIdChange={(id) => updatePool({ id })} onNameChange={(name) => updatePool({ name })}>
        <DetailField label={t('common.description')}><Textarea className="nova-field min-h-[64px] resize-none text-xs focus-visible:ring-0" value={pool.description || ''} onChange={(e) => updatePool({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.poolDescriptionPlaceholder')} /></DetailField>
      </EntityInfoSection>
      <div className="space-y-2">
        <DetailSectionHeader title={t('settingPanel.actorState.explorer.traits')} badge={traits.length} onAdd={() => updatePool({ traits: [...traits, { id: nextPresetId('trait'), name: t('settingPanel.actorState.explorer.newTrait', { count: traits.length + 1 }), weight: 1 }] })} addLabel={t('settingPanel.actorState.explorer.addTrait')} />
        <div className="space-y-1.5">
          <AnimatePresence initial={false}>
            {traits.map((trait, tIndex) => {
              const nodeId = traitNodeId(pool, trait, tIndex)
              return <DetailInlineRow key={trait.id || tIndex} icon={Sparkle} selected={nodeId === selectedId} onClick={() => onSelect(nodeId)} title={trait.name || trait.id || t('settingPanel.actorState.explorer.unnamedTrait')} badge={<span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.weight', { count: trait.weight ?? 1 })}</span>} subtitle={trait.summary} />
            })}
          </AnimatePresence>
          {!traits.length && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyPool')} />}
        </div>
      </div>
    </DetailGrid>
  )
}

export function TraitDetailEditor({ trait, traitIndex, pool, poolIndex, value, onChange, onIdChange }: {
  trait: ActorTraitDefinition; traitIndex: number; pool: ActorTraitPool; poolIndex: number; value: ExplorerProps['value']
  onChange: (v: ExplorerProps['value']) => void; onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()
  const updateTrait = (patch: Partial<ActorTraitDefinition>) => {
    const next = { ...trait, ...patch }, nextNodeId = traitNodeId(pool, next, traitIndex)
    if (nextNodeId !== traitNodeId(pool, trait, traitIndex)) onIdChange(nextNodeId)
    onChange({ ...value, trait_pools: replaceAt(value.trait_pools, poolIndex, { ...pool, traits: replaceAt(pool.traits, traitIndex, next) }) })
  }
  return (
    <EntityInfoSection title={t('settingPanel.actorState.explorer.traitInfo')} badge={pool.name || pool.id} id={trait.id || ''} name={trait.name || ''} namePlaceholder={t('settingPanel.actorState.explorer.traitNamePlaceholder')} onIdChange={(id) => updateTrait({ id })} onNameChange={(name) => updateTrait({ name })}>
      <DetailField label={t('settingPanel.actorState.explorer.weightLabel')}><Input className={INPUT_CLS} inputMode="decimal" value={trait.weight !== undefined ? String(trait.weight) : ''} onChange={(e) => updateTrait({ weight: parseNumberInput(e.target.value) ?? 1 })} /></DetailField>
      <DetailField label={t('settingPanel.actorState.explorer.summary')}><Textarea className={TEXTAREA_CLS} value={trait.summary || ''} onChange={(e) => updateTrait({ summary: e.target.value })} placeholder={t('settingPanel.actorState.explorer.traitDescriptionPlaceholder')} /></DetailField>
    </EntityInfoSection>
  )
}

interface KeyValEntry { key: string; value: unknown }
const valueNeedsJsonEditor = (type: string, value: unknown) =>
  (type === 'object' || type === 'list') && (Array.isArray(value) ? value : value && typeof value === 'object' ? Object.values(value as Record<string, unknown>) : []).some((e) => e !== null && typeof e === 'object')

function StateValueEditor({ type, value, onChange, options = [], min, max, maxLabel, compact = false }: {
  type: string; value: unknown; onChange: (value: unknown) => void; options?: string[]; min?: number; max?: number; maxLabel?: string; compact?: boolean
}) {
  const { t } = useTranslation()
  const [viewMode, setViewMode] = useState<'structured' | 'json'>(() => (valueNeedsJsonEditor(type, value) ? 'json' : 'structured'))
  const [jsonText, setJsonText] = useState(() => formatPresetJSON(value ?? TYPE_DEFAULTS[type] ?? '')), [jsonError, setJsonError] = useState('')
  useEffect(() => { setJsonText(formatPresetJSON(value ?? TYPE_DEFAULTS[type] ?? '')); setJsonError('') }, [type, value])

  const objectEntries = useMemo<KeyValEntry[]>(() => (value && typeof value === 'object' && !Array.isArray(value) ? Object.entries(value as Record<string, unknown>).map(([key, v]) => ({ key, value: v })) : []), [value])
  const listEntries = useMemo<KeyValEntry[]>(() => (Array.isArray(value) ? value.map((v) => ({ key: '', value: v })) : []), [value])
  const needsJsonFallback = type === 'object' || type === 'list', requiresJson = valueNeedsJsonEditor(type, value), displayedMode = requiresJson ? 'json' : viewMode
  const inputCls = cn('nova-field h-8 text-xs focus-visible:ring-0', compact && 'h-7')
  const modeBtnCls = (active: boolean) => cn('flex h-7 items-center gap-1 rounded-full px-2 text-[10px] transition-colors', active ? 'bg-[var(--nova-text)] text-[var(--nova-surface)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]')

  const handleJsonChange = (text: string) => {
    setJsonText(text)
    try {
      const parsed = JSON.parse(text)
      if (type === 'list' && !Array.isArray(parsed)) throw new Error(t('settingPanel.actorState.explorer.arrayRequired'))
      if (type === 'object' && (typeof parsed !== 'object' || Array.isArray(parsed))) throw new Error(t('settingPanel.actorState.explorer.objectRequired'))
      setJsonError(''); onChange(parsed)
    } catch (err) { setJsonError(err instanceof Error ? err.message : t('settingPanel.actorState.explorer.invalidJSON')) }
  }

  return (
    <div className="space-y-1.5">
      {needsJsonFallback && (
        <div className="flex items-center justify-end gap-1">
          <button type="button" className={modeBtnCls(displayedMode === 'structured')} disabled={requiresJson} onClick={() => setViewMode('structured')}><Eye className="h-3 w-3" />{t('settingPanel.actorState.explorer.structured')}</button>
          <button type="button" className={modeBtnCls(displayedMode === 'json')} onClick={() => setViewMode('json')}><Braces className="h-3 w-3" />JSON</button>
        </div>
      )}
      {needsJsonFallback && displayedMode === 'json' ? (
        <>
          <Textarea className="nova-field min-h-24 resize-y font-mono text-xs leading-5 shadow-none focus-visible:ring-0" value={jsonText} onChange={(e) => handleJsonChange(e.target.value)} />
          {jsonError && <div className="rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-2 py-1 text-[11px] text-[var(--nova-danger)]">{jsonError}</div>}
        </>
      ) : (
        <AnimatePresence mode="wait">
          <motion.div key={type} initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -4 }} transition={{ duration: 0.15, ease: novaEase }}>
            {type === 'number' ? (
              <div className="space-y-1">
                <Input className={inputCls} inputMode="decimal" value={value !== undefined && value !== null ? String(value) : ''} onChange={(e) => onChange(parseNumberInput(e.target.value))} placeholder={t('settingPanel.actorState.explorer.numberPlaceholder')} />
                {(min !== undefined || max !== undefined || maxLabel) && <div className="text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.range', { min: min ?? '-∞', max: maxLabel ?? max ?? '+∞' })}</div>}
              </div>
            ) : type === 'bool' ? (
              <div className="flex h-8 items-center gap-2 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3"><Switch checked={value === true} onCheckedChange={onChange} /><span className="text-xs text-[var(--nova-text-muted)]">{value === true ? 'true' : 'false'}</span></div>
            ) : type === 'enum' ? (
              !options.length ? <div className="rounded-[10px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.addEnumFirst')}</div> : (
                <Select value={String(value ?? '')} onValueChange={onChange}>
                  <SelectTrigger className={cn('nova-field h-8 text-xs focus:ring-0', compact && 'h-7')}><SelectValue placeholder={t('settingPanel.actorState.explorer.chooseValue')} /></SelectTrigger>
                  <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>{options.map((o) => <SelectItem key={o} value={o}>{o}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              )
            ) : type === 'object' ? (
              <KeyValEditor mode="object" entries={objectEntries} onChange={(next) => onChange(Object.fromEntries(next.filter((e) => e.key).map((e) => [e.key, e.value])))} />
            ) : type === 'list' ? (
              <KeyValEditor mode="list" entries={listEntries} onChange={(next) => onChange(next.map((e) => e.value))} />
            ) : <Input className={inputCls} value={String(value ?? '')} onChange={(e) => onChange(e.target.value)} placeholder={t(type === 'string' ? 'settingPanel.actorState.explorer.textPlaceholder' : 'settingPanel.actorState.explorer.valuePlaceholder')} />}
          </motion.div>
        </AnimatePresence>
      )}
    </div>
  )
}

function KeyValEditor({ entries, onChange, mode }: { entries: KeyValEntry[]; onChange: (entries: KeyValEntry[]) => void; mode: 'object' | 'list' }) {
  const { t } = useTranslation()
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 4 } }), useSensor(KeyboardSensor))
  const [draggingId, setDraggingId] = useState<string | null>(null)
  const ids = entries.map((_, i) => `kv-${i}`)
  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    setDraggingId(null)
    if (!over || active.id === over.id) return
    const [from, to] = [ids.indexOf(String(active.id)), ids.indexOf(String(over.id))]
    if (from >= 0 && to >= 0) onChange(arrayMove(entries, from, to))
  }
  return (
    <div className="space-y-1.5">
      <DndContext sensors={sensors} collisionDetection={closestCenter} onDragStart={(e) => setDraggingId(String(e.active.id))} onDragCancel={() => setDraggingId(null)} onDragEnd={handleDragEnd}>
        <SortableContext items={ids} strategy={verticalListSortingStrategy}>
          <AnimatePresence initial={false}>
            {entries.map((entry, i) => <KeyValRow key={`kv-${i}`} id={`kv-${i}`} entry={entry} mode={mode} onChange={(patch) => onChange(entries.map((e, idx) => (idx === i ? { ...e, ...patch } : e)))} onRemove={() => onChange(entries.filter((_, idx) => idx !== i))} />)}
          </AnimatePresence>
        </SortableContext>
        <DragOverlay>{draggingId && <div className="rounded-[10px] bg-[var(--nova-surface)] px-2 py-1.5 text-xs text-[var(--nova-text)] shadow-[0_8px_24px_rgba(0,0,0,0.3)] ring-1 ring-[var(--nova-accent)]/25">{t('settingPanel.actorState.explorer.dragging')}</div>}</DragOverlay>
      </DndContext>
      <Button type="button" variant="ghost" size="sm" className="h-7 w-full rounded-[10px] border border-dashed border-[var(--nova-border)] text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={() => onChange([...entries, { key: mode === 'list' ? '' : `field_${entries.length}`, value: '' }])}>
        <Plus data-icon="inline-start" />{t(mode === 'list' ? 'settingPanel.actorState.explorer.addItem' : 'settingPanel.actorState.addField')}
      </Button>
    </div>
  )
}

function KeyValRow({ id, entry, mode, onChange, onRemove }: { id: string; entry: KeyValEntry; mode: 'object' | 'list'; onChange: (patch: Partial<KeyValEntry>) => void; onRemove: () => void }) {
  const { t } = useTranslation()
  const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } = useSortable({ id })
  return (
    <motion.div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -4 }} transition={{ duration: 0.15, ease: novaEase }} className={cn('group flex items-center gap-1.5 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-1.5 py-1', isDragging && 'opacity-50')}>
      <button ref={setActivatorNodeRef} type="button" className={`${KV_ICON_CLS} rounded-[8px]`} aria-label={t('settingPanel.actorState.explorer.drag')} {...attributes} {...listeners}><GripVertical className="h-3.5 w-3.5" /></button>
      {mode === 'object' && <Input className="h-7 min-w-0 flex-1 border-0 bg-transparent px-1 font-mono text-xs focus-visible:ring-0 focus-visible:ring-offset-0" value={entry.key} onChange={(e) => onChange({ key: e.target.value })} placeholder={t('settingPanel.actorState.explorer.keyPlaceholder')} />}
      <Input className={cn('h-7 min-w-0 flex-1 border-0 bg-transparent px-1 text-xs focus-visible:ring-0 focus-visible:ring-offset-0', mode === 'list' && 'flex-[2]')} value={String(entry.value ?? '')} onChange={(e) => onChange({ value: e.target.value })} placeholder={t('settingPanel.actorState.explorer.valuePlaceholder')} />
      <button type="button" className={`${KV_ICON_CLS} rounded-full hover:text-[var(--nova-danger)]`} onClick={onRemove} aria-label={t('common.delete')}><Trash2 className="h-3.5 w-3.5" /></button>
    </motion.div>
  )
}

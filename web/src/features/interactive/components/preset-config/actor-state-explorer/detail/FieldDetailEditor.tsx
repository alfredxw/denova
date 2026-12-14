import { AnimatePresence, motion } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { novaEase } from '@/features/motion/motion-tokens'
import { parseNumberInput } from '../../utils'
import type { ActorStateField, ActorStateTemplate } from '../../../../types'
import { actorStateFieldNameHasPathSeparator, fieldNodeId, normalizeStateName } from '../build-tree'
import { StateValueEditor } from '../shared/StateValueEditor'
import type { ExplorerProps } from '../types'
import { DetailField, DetailResponsiveGrid, DetailSectionHeader, DetailSelect, DetailStack, EXPLORER_INPUT_CLS, EXPLORER_TEXTAREA_CLS, FieldTypeBadge } from './DetailLayout'

const FIELD_TYPES = ['number', 'string', 'bool', 'enum', 'object', 'list'] as const
const DISPLAY_OPTIONS = ['auto', 'stat', 'inline', 'block', 'list'] as const

export function FieldDetailEditor({ field, fieldIndex, template, templateIndex, value, onChange, onIdChange }: {
  field: ActorStateField
  fieldIndex: number
  template: ActorStateTemplate
  templateIndex: number
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()

  const updateField = (patch: Partial<ActorStateField>) => {
    const templates = [...(value.templates || [])]
    const tpl = { ...templates[templateIndex] }
    const fields = [...(tpl.fields || [])]
    const nextField = { ...field, ...patch }
    if (nextField.type !== 'number') nextField.max_field = undefined
    fields[fieldIndex] = nextField
    tpl.fields = fields.map((c) => (c.max_field === field.name ? { ...c, max_field: nextField.type === 'number' ? nextField.name : undefined } : c))
    templates[templateIndex] = tpl
    const nextNodeId = fieldNodeId(template.id, nextField, fieldIndex)
    if (nextNodeId !== fieldNodeId(template.id, field, fieldIndex)) onIdChange(nextNodeId)
    const initial_actors = (value.initial_actors || []).map((actor) => {
      if (actor.template_id !== template.id || nextField.name === field.name || !actor.state || !(field.name in actor.state)) return actor
      const { [field.name]: prevVal, ...rest } = actor.state
      return { ...actor, state: { ...rest, [nextField.name]: prevVal } }
    })
    onChange({ ...value, templates, initial_actors })
  }

  const normalizedName = normalizeStateName(field.name)
  const nameConflict = normalizedName !== '' && (template.fields || []).some((c, i) => i !== fieldIndex && normalizeStateName(c.name) === normalizedName)
  const hasPathSeparator = actorStateFieldNameHasPathSeparator(field.name)
  const capacityCandidates = (template.fields || []).filter((c, i) => i !== fieldIndex && c.name && c.type === 'number' && !c.max_field)

  return (
    <DetailStack>
      <motion.div initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.2, ease: novaEase }} className="flex flex-wrap items-center gap-2">
        <FieldTypeBadge type={field.type} />
        <span className="text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.nameIsId')}</span>
      </motion.div>

      <DetailResponsiveGrid className="items-start">
        <section className="space-y-3">
          <DetailSectionHeader title={t('settingPanel.actorState.explorer.fieldInfo')} />
          <DetailField label={t('settingPanel.field.name')}>
            <Input className={EXPLORER_INPUT_CLS} value={field.name || ''} onChange={(e) => updateField({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.fieldNamePlaceholder')} aria-invalid={hasPathSeparator || nameConflict || undefined} />
          </DetailField>
          {hasPathSeparator || nameConflict ? (
            <div role="alert" className="rounded-[12px] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-[11px] text-[var(--nova-danger)]">
              {t(hasPathSeparator ? 'settingPanel.actorState.explorer.pathSeparatorInvalid' : 'settingPanel.actorState.explorer.nameConflict')}
            </div>
          ) : (
            <div className="rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-muted)]">
              {t('settingPanel.actorState.explorer.nameIdHelp')}
            </div>
          )}

          <DetailSelect label={t('settingPanel.actorState.explorer.type')} value={field.type} options={FIELD_TYPES.map((ft) => ({ value: ft, label: ft }))} onChange={(type) => updateField({ type })} />

          <div className="grid gap-3 sm:grid-cols-2">
            <DetailField label={t('settingPanel.actorState.explorer.displayGroup')}>
              <Input className={EXPLORER_INPUT_CLS} value={field.group || ''} onChange={(e) => updateField({ group: e.target.value })} placeholder={t('settingPanel.actorState.explorer.displayGroupPlaceholder')} />
            </DetailField>
            <DetailSelect
              label={t('settingPanel.actorState.explorer.display')}
              value={field.display || 'auto'}
              options={DISPLAY_OPTIONS.map((d) => ({ value: d, label: t(`settingPanel.actorState.explorer.display.${d}`) }))}
              onChange={(v) => updateField({ display: v === 'auto' ? undefined : v as ActorStateField['display'] })}
            />
          </div>

          <AnimatePresence>
            {field.type === 'number' && (
              <motion.div key="number-fields" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.15, ease: novaEase }} className="overflow-hidden">
                <div className="grid gap-3 pt-1 sm:grid-cols-2">
                  <DetailField label={t('settingPanel.actorState.explorer.minimum')}>
                    <Input className={EXPLORER_INPUT_CLS} inputMode="decimal" value={field.min !== undefined ? String(field.min) : ''} onChange={(e) => updateField({ min: parseNumberInput(e.target.value) })} />
                  </DetailField>
                  <DetailField label={t('settingPanel.actorState.explorer.maximum')}>
                    <Input className={EXPLORER_INPUT_CLS} inputMode="decimal" disabled={Boolean(field.max_field)} value={field.max !== undefined ? String(field.max) : ''} onChange={(e) => updateField({ max: parseNumberInput(e.target.value) })} />
                  </DetailField>
                </div>
                <DetailSelect
                  label={t('settingPanel.actorState.explorer.capacityField')}
                  ariaLabel={t('settingPanel.actorState.explorer.capacityField')}
                  value={field.max_field ? `field:${field.max_field}` : 'none'}
                  contentClassName=""
                  options={[
                    { value: 'none', label: t('settingPanel.actorState.explorer.capacityFieldNone') },
                    ...capacityCandidates.map((c) => ({ value: `field:${c.name}`, label: c.name })),
                  ]}
                  onChange={(name) => updateField({ max_field: name === 'none' ? undefined : name.slice('field:'.length), max: undefined })}
                />
                <p className="mt-1 text-xs text-muted-foreground">{t('settingPanel.actorState.explorer.capacityFieldHelp')}</p>
              </motion.div>
            )}
          </AnimatePresence>

          <AnimatePresence>
            {field.type === 'enum' && (
              <motion.div key="enum-fields" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.15, ease: novaEase }} className="overflow-hidden pt-1">
                <DetailField label={t('settingPanel.actorState.explorer.optionsLabel')}>
                  <Input className={EXPLORER_INPUT_CLS} value={(field.options || []).join('，')} onChange={(e) => updateField({ options: e.target.value.split(/[，,]/).map((s) => s.trim()).filter(Boolean) })} placeholder={t('settingPanel.actorState.explorer.optionsPlaceholder')} />
                </DetailField>
              </motion.div>
            )}
          </AnimatePresence>
        </section>

        <DetailStack>
          <section className="space-y-2">
            <DetailSectionHeader title={t('settingPanel.actorState.explorer.defaultValue')} />
            <StateValueEditor key={`${template.id}:${fieldIndex}:${field.type}`} type={field.type} value={field.default} onChange={(v) => updateField({ default: v })} options={field.options} min={field.min} max={field.max} maxLabel={field.max_field} />
          </section>
          <section className="space-y-3">
            <DetailSectionHeader title={t('settingPanel.actorState.explorer.instructions')} />
            <DetailField label={t('common.description')}>
              <Textarea className={EXPLORER_TEXTAREA_CLS} value={field.description || ''} onChange={(e) => updateField({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.fieldDescriptionPlaceholder')} />
            </DetailField>
            <DetailField label={t('settingPanel.actorState.updateInstruction')}>
              <Textarea className={EXPLORER_TEXTAREA_CLS} value={field.update_instruction || ''} onChange={(e) => updateField({ update_instruction: e.target.value })} placeholder={t('settingPanel.actorState.explorer.updateInstructionPlaceholder')} />
            </DetailField>
          </section>
        </DetailStack>
      </DetailResponsiveGrid>
    </DetailStack>
  )
}

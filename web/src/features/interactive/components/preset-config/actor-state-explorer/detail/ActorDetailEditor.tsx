import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import type { ActorStateInitialActor, ActorStateTemplate } from '../../../../types'
import { actorNodeId } from '../build-tree'
import { StateValueEditor } from '../shared/StateValueEditor'
import type { ExplorerProps } from '../types'
import { DetailAnimatedSection, DetailEmptyHint, DetailField, DetailResponsiveGrid, DetailSectionHeader, DetailSelect, EXPLORER_INPUT_CLS, EXPLORER_TEXTAREA_CLS, FieldTypeBadge } from './DetailLayout'

export function ActorDetailEditor({ actor, actorIndex, template, value, onChange, onIdChange }: {
  actor: ActorStateInitialActor
  actorIndex: number
  template?: ActorStateTemplate
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()
  const templates = value.templates || []

  const updateActor = (patch: Partial<ActorStateInitialActor>) => {
    const actors = [...(value.initial_actors || [])]
    const next = { ...actor, ...patch }
    actors[actorIndex] = next
    const nextNodeId = actorNodeId(next, actorIndex)
    if (nextNodeId !== actorNodeId(actor, actorIndex)) onIdChange(nextNodeId)
    onChange({ ...value, initial_actors: actors })
  }

  const updateFieldValue = (name: string, nextValue: unknown) => {
    const state = { ...(actor.state || {}) }
    if (nextValue === undefined || nextValue === null || nextValue === '') delete state[name]
    else state[name] = nextValue
    updateActor({ state })
  }

  return (
    <DetailResponsiveGrid className="items-start">
      <DetailAnimatedSection>
        <DetailSectionHeader title={t('settingPanel.actorState.explorer.actorInfo')} />
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailField label="ID">
            <Input className={EXPLORER_INPUT_CLS} value={actor.id} onChange={(e) => updateActor({ id: e.target.value })} />
          </DetailField>
          <DetailField label={t('settingPanel.field.name')}>
            <Input className={EXPLORER_INPUT_CLS} value={actor.name || ''} onChange={(e) => updateActor({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.actorNamePlaceholder')} />
          </DetailField>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailSelect label={t('settingPanel.actorState.template')} value={actor.template_id} options={templates.map((item) => ({ value: item.id, label: item.name || item.id }))} onChange={(template_id) => updateActor({ template_id })} />
          <DetailField label={t('settingPanel.actorState.role')}>
            <Input className={EXPLORER_INPUT_CLS} value={actor.role || ''} onChange={(e) => updateActor({ role: e.target.value })} placeholder="protagonist / supporting / ..." />
          </DetailField>
        </div>
        <DetailField label={t('common.description')}>
          <Textarea className={EXPLORER_TEXTAREA_CLS} value={actor.description || ''} onChange={(e) => updateActor({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.actorDescriptionPlaceholder')} />
        </DetailField>
      </DetailAnimatedSection>

      <section className="space-y-2">
        <DetailSectionHeader title={t('settingPanel.actorState.initialState')} badge={template ? (template.name || template.id) : undefined} />
        {!template ? (
          <DetailEmptyHint compact text={t('settingPanel.actorState.explorer.chooseTemplateFirst')} />
        ) : !(template.fields?.length) ? (
          <DetailEmptyHint compact text={t('settingPanel.actorState.explorer.noTemplateFields')} />
        ) : (
          <div className="space-y-2">
            {template.fields.map((field) => (
              <div key={field.name} className="rounded-[12px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
                <div className="mb-1.5 flex flex-wrap items-center gap-1.5">
                  <span className="text-[12px] font-medium text-[var(--nova-text)]">{field.name}</span>
                  <FieldTypeBadge type={field.type} />
                </div>
                <div className="mt-2">
                  <StateValueEditor type={field.type} value={actor.state?.[field.name]} onChange={(v) => updateFieldValue(field.name, v)} options={field.options} min={field.min} max={field.max} maxLabel={field.max_field} compact />
                </div>
              </div>
            ))}
          </div>
        )}
      </section>
    </DetailResponsiveGrid>
  )
}

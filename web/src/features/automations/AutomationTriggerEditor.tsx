import { useState } from 'react'
import { Bell, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { FormField } from '@/components/forms/form-field'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { AutomationNotifyPolicy, AutomationTask, AutomationTriggerDefinition, AutomationTriggerType } from '@/lib/api'
import { defaultScheduleTrigger } from './automation-helpers'

const controlClassName = 'nova-field w-full min-w-0 rounded-[var(--nova-radius)] border text-xs'
const triggerTypes: AutomationTriggerType[] = ['schedule', 'chapter_batch', 'semantic']
const defaultNotifyPolicy = (type: AutomationTriggerType): AutomationNotifyPolicy => type === 'schedule' ? 'silent' : 'inbox'

function normalizeDraftTrigger(trigger: AutomationTriggerDefinition, fallbackSchedule: AutomationTask['schedule']): AutomationTriggerDefinition {
  const isSchedule = trigger.type === 'schedule'
  const isBatch = trigger.type === 'chapter_batch' || trigger.type === 'semantic'
  const policy = trigger.notify_policy === 'silent' || trigger.notify_policy === 'inbox' ? trigger.notify_policy : defaultNotifyPolicy(trigger.type)
  return {
    ...trigger,
    notify_policy: policy,
    schedule: isSchedule ? (trigger.schedule || fallbackSchedule) : undefined,
    chapter_batch_size: isBatch ? (trigger.chapter_batch_size || 5) : undefined,
  }
}

function NumberInput({ label, value, min, max, onChange }: { label: string; value: number; min: number; max: number; onChange: (v: number) => void }) {
  return (
    <FormField label={label}>
      <Input type="number" min={min} max={max} value={value} onChange={(e) => onChange(Number(e.target.value))} aria-label={label} className={controlClassName} />
    </FormField>
  )
}

function ScheduleEditor({ schedule, onChange }: { schedule: AutomationTask['schedule']; onChange: (s: AutomationTask['schedule']) => void }) {
  const { t } = useTranslation()
  const patch = (next: Partial<AutomationTask['schedule']>) => onChange({ ...schedule, ...next })
  const kinds = [
    ['manual', 'automations.schedule.manual'], ['daily', 'automations.schedule.daily'],
    ['weekly', 'automations.schedule.weekly'], ['monthly', 'automations.schedule.monthly'],
    ['every_hours', 'automations.schedule.everyHours'],
  ] as const
  return (
    <div className="grid gap-3 md:grid-cols-5">
      <FormField label={t('automations.schedule.kind')}>
        <Select value={schedule.kind} onValueChange={(kind) => patch({ kind: kind as AutomationTask['schedule']['kind'] })}>
          <SelectTrigger className={controlClassName} aria-label={t('automations.schedule.kind')}><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{kinds.map(([value, key]) => <SelectItem key={value} value={value}>{t(key)}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
      </FormField>
      {schedule.kind === 'weekly' && <NumberInput label={t('automations.schedule.weekday')} value={schedule.weekday ?? 1} min={0} max={6} onChange={(weekday) => patch({ weekday })} />}
      {schedule.kind === 'monthly' && <NumberInput label={t('automations.schedule.day')} value={schedule.day_of_month ?? 1} min={1} max={31} onChange={(day_of_month) => patch({ day_of_month })} />}
      {schedule.kind === 'every_hours' && <NumberInput label={t('automations.schedule.hours')} value={schedule.every_hours ?? 6} min={1} max={168} onChange={(every_hours) => patch({ every_hours })} />}
      {schedule.kind !== 'manual' && schedule.kind !== 'every_hours' && <NumberInput label={t('automations.schedule.hour')} value={schedule.hour} min={0} max={23} onChange={(hour) => patch({ hour })} />}
      {schedule.kind !== 'manual' && <NumberInput label={t('automations.schedule.minute')} value={schedule.minute} min={0} max={59} onChange={(minute) => patch({ minute })} />}
    </div>
  )
}

export function TriggerEditor({ task, onChange }: { task: AutomationTask; onChange: (triggers: AutomationTriggerDefinition[]) => void }) {
  const { t } = useTranslation()
  const triggers = task.triggers?.length ? task.triggers : [defaultScheduleTrigger(task.schedule)]
  const [newType, setNewType] = useState<AutomationTriggerType>('schedule')
  const selectedNewType = triggerTypes.includes(newType) ? newType : triggerTypes[0]
  const updateTrigger = (id: string, patch: Partial<AutomationTriggerDefinition>) =>
    onChange(triggers.map((tr) => tr.id === id ? normalizeDraftTrigger({ ...tr, ...patch }, task.schedule) : tr))

  return (
    <div className="flex flex-col gap-3">
      {triggers.map((trigger) => {
        const notifyLabel = t(trigger.type === 'schedule' ? 'automations.trigger.notifyOnSchedule' : 'automations.trigger.notify')
        const policies: AutomationNotifyPolicy[] = trigger.type === 'schedule' ? ['silent', 'inbox'] : ['inbox', 'silent']
        return (
          <div key={trigger.id} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-3">
            <div className="grid gap-3 md:grid-cols-3">
              <FormField label={t('automations.trigger.enabled')}>
                <div className="flex h-8 items-center gap-2">
                  <Switch checked={trigger.enabled} onCheckedChange={(enabled) => updateTrigger(trigger.id, { enabled })} aria-label={t('automations.trigger.enabled')} />
                  <span className="text-[11px] text-muted-foreground">{t(trigger.enabled ? 'automations.enabled' : 'automations.disabled')}</span>
                </div>
              </FormField>
              <FormField label={t('automations.trigger.type')}>
                <Select value={trigger.type} onValueChange={(type) => updateTrigger(trigger.id, { type: type as AutomationTriggerType })}>
                  <SelectTrigger className={controlClassName} aria-label={t('automations.trigger.type')}><SelectValue /></SelectTrigger>
                  <SelectContent><SelectGroup>{triggerTypes.map((type) => <SelectItem key={type} value={type}>{t(`automations.trigger.type.${type}`)}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              </FormField>
              <FormField label={notifyLabel}>
                <Select value={trigger.notify_policy || defaultNotifyPolicy(trigger.type)} onValueChange={(p) => updateTrigger(trigger.id, { notify_policy: p as AutomationNotifyPolicy })}>
                  <SelectTrigger className={controlClassName} aria-label={notifyLabel}><SelectValue /></SelectTrigger>
                  <SelectContent><SelectGroup>{policies.map((p) => <SelectItem key={p} value={p}>{t(`automations.notify.${p}`)}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              </FormField>
            </div>
            {trigger.type === 'schedule' && <div className="mt-3"><ScheduleEditor schedule={trigger.schedule || task.schedule} onChange={(schedule) => updateTrigger(trigger.id, { schedule })} /></div>}
            {trigger.type === 'semantic' && (
              <div className="mt-3 flex flex-col gap-3">
                <FormField label={t('automations.trigger.semanticCondition')}>
                  <Textarea autoResize value={trigger.semantic_condition || ''} onChange={(e) => updateTrigger(trigger.id, { semantic_condition: e.target.value })} placeholder={t('automations.trigger.semanticPlaceholder')} aria-label={t('automations.trigger.semanticCondition')} className={`${controlClassName} min-h-20 resize-y leading-5 shadow-none focus-visible:ring-0`} />
                </FormField>
                <div className="grid gap-3 md:grid-cols-4">
                  <NumberInput label={t('automations.trigger.semanticBatchSize')} value={trigger.chapter_batch_size ?? 5} min={1} max={100} onChange={(chapter_batch_size) => updateTrigger(trigger.id, { chapter_batch_size })} />
                </div>
              </div>
            )}
            {trigger.type === 'chapter_batch' && (
              <div className="mt-3 grid gap-3 md:grid-cols-4">
                <NumberInput label={t('automations.trigger.chapterBatchSize')} value={trigger.chapter_batch_size ?? 5} min={1} max={100} onChange={(chapter_batch_size) => updateTrigger(trigger.id, { chapter_batch_size })} />
              </div>
            )}
            <div className="mt-3 flex justify-end">
              <Button type="button" size="sm" variant="ghost" onClick={() => onChange(triggers.filter((tr) => tr.id !== trigger.id))} className="nova-nav-item text-[var(--nova-text-muted)]">
                <Trash2 data-icon="inline-start" />{t('common.delete')}
              </Button>
            </div>
          </div>
        )
      })}
      <div className="flex items-center gap-2">
        <Select value={selectedNewType} onValueChange={(type) => setNewType(type as AutomationTriggerType)}>
          <SelectTrigger className={`${controlClassName} w-auto min-w-40`} aria-label={t('automations.trigger.type')}><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{triggerTypes.map((type) => <SelectItem key={type} value={type}>{t(`automations.trigger.type.${type}`)}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
        <Button type="button" size="sm" variant="secondary" onClick={() => onChange([...triggers, normalizeDraftTrigger({ id: `${selectedNewType}_${Date.now().toString(36)}`, type: selectedNewType, enabled: true, notify_policy: defaultNotifyPolicy(selectedNewType) }, task.schedule)])} className="nova-nav-item border border-[var(--nova-border)] bg-[var(--nova-active)]">
          <Bell data-icon="inline-start" />{t('automations.trigger.add')}
        </Button>
      </div>
    </div>
  )
}

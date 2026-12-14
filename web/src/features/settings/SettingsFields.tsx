import { cloneElement, isValidElement, useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsFieldRow } from '@/components/forms/settings-field-row'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { LOCALE_OPTIONS } from '@/i18n'
import { AGENT_APPROVAL_MODES } from '@/features/agent-approval/modes'
import type { AgentApprovalMode, AgentTraceDisplay, ShellEnvironmentMode } from './types'

const fieldCls = 'nova-field min-h-7 flex-1 rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]'
const ROW_CLS = 'nova-settings-row rounded-md border-0 bg-transparent px-2 py-1.5'
const FIELD_INHERIT_VALUE = '__inherit__'

type SelectOpt = { readonly value: string; readonly labelKey: string }

const TRACE_CAPTURE_OPTIONS: readonly SelectOpt[] = [
  { value: 'summary', labelKey: 'settings.debug.traceCaptureSummary' },
  { value: 'debug', labelKey: 'settings.debug.traceCaptureDebug' },
  { value: 'off', labelKey: 'settings.debug.traceCaptureOff' },
]
const TRACE_EXPORTER_OPTIONS: readonly SelectOpt[] = [
  { value: 'local', labelKey: 'settings.debug.traceExporterLocal' },
]
const SHELL_ENV_OPTIONS: readonly SelectOpt[] = [
  { value: 'auto', labelKey: 'settings.agent.shellEnvironment.auto' },
  { value: 'process', labelKey: 'settings.agent.shellEnvironment.process' },
]
const THEME_OPTIONS: readonly SelectOpt[] = [
  { value: 'dark', labelKey: 'settings.theme.dark' },
  { value: 'light', labelKey: 'settings.theme.light' },
  { value: 'system', labelKey: 'settings.theme.system' },
]
const MOTION_INTENSITY_OPTIONS: readonly SelectOpt[] = [
  { value: 'system', labelKey: 'settings.motion.system' },
  { value: 'full', labelKey: 'settings.motion.full' },
  { value: 'reduced', labelKey: 'settings.motion.reduced' },
  { value: 'off', labelKey: 'settings.motion.off' },
]

export function FieldRow({ label, description, children }: { label: string; description?: string; children: ReactNode }) {
  const generatedID = useId()
  const controlID = (isValidElement<{ id?: string }>(children) ? children.props.id : undefined) || generatedID
  const control = isValidElement<{ id?: string }>(children) ? cloneElement(children, { id: controlID }) : children
  return (
    <SettingsFieldRow title={label} description={description} htmlFor={controlID} className={ROW_CLS} contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1">
      {control}
    </SettingsFieldRow>
  )
}

export function TextSizeRow({ label, description, children }: { label: string; description: string; children: ReactNode }) {
  return (
    <SettingsFieldRow title={label} description={description} className="nova-settings-row rounded-md border-0 bg-transparent px-2 py-2" contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 sm:max-w-md">
      {children}
    </SettingsFieldRow>
  )
}

export function ReadOnly({ label, value, description, action }: { label: string; value?: string; description?: string; action?: ReactNode }) {
  const { t } = useTranslation()
  return (
    <SettingsFieldRow title={label} description={description} className={ROW_CLS} contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1 gap-2">
      <code title={value} className="min-h-7 min-w-0 flex-1 truncate rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-1.5 text-[var(--nova-text-muted)]">
        {value || t('common.notSet')}
      </code>
      {action}
    </SettingsFieldRow>
  )
}

export function Text({ label, value, placeholder, type = 'text', disabled, onChange }: {
  label: string; value?: string; placeholder?: string; type?: string; disabled?: boolean; onChange: (v: string) => void
}) {
  return (
    <FieldRow label={label}>
      <input type={type} value={value ?? ''} placeholder={placeholder} disabled={disabled}
        onChange={e => onChange(e.target.value)} className={`${fieldCls} disabled:opacity-50`} />
    </FieldRow>
  )
}

export function Num({ label, value, placeholder, step = 1, min, max, onChange }: {
  label: string; value: number | null; placeholder?: string; step?: number; min?: number; max?: number; onChange: (v: number | null) => void
}) {
  return (
    <FieldRow label={label}>
      <input type="number" step={step} min={min} max={max} value={value ?? ''} placeholder={placeholder}
        onChange={e => onChange(e.target.value === '' ? null : Number(e.target.value))} className={fieldCls} />
    </FieldRow>
  )
}

function InheritedSelect({ label, description, value, inheritedLabel, options, ariaLabel, onChange }: {
  label: string; description?: string; value: string; inheritedLabel: string; options: readonly SelectOpt[]; ariaLabel?: string; onChange: (v: string) => void
}) {
  const { t } = useTranslation()
  return (
    <FieldRow label={label} description={description}>
      <Select value={value || FIELD_INHERIT_VALUE} onValueChange={v => onChange(v === FIELD_INHERIT_VALUE ? '' : v)}>
        <SelectTrigger size="sm" className="w-full" aria-label={ariaLabel}><SelectValue /></SelectTrigger>
        <SelectContent className="nova-panel border text-[var(--nova-text)]">
          <SelectGroup>
            <SelectItem value={FIELD_INHERIT_VALUE}>{t('common.defaultValue', { value: inheritedLabel })}</SelectItem>
            {options.map(option => <SelectItem key={option.value} value={option.value}>{t(option.labelKey)}</SelectItem>)}
          </SelectGroup>
        </SelectContent>
      </Select>
    </FieldRow>
  )
}

function makeOptionSelect(options: readonly SelectOpt[], fallbackValue: string, fallbackKey: string, strict = false, descriptionKey?: string) {
  return function OptionSelect({ label, value, inherited, onChange }: { label: string; value?: string; inherited?: string; onChange: (v: string) => void }) {
    const { t } = useTranslation()
    const resolvedInherited = strict
      ? (options.some(o => o.value === inherited) ? inherited || fallbackValue : fallbackValue)
      : (inherited || fallbackValue)
    const selectValue = strict && !options.some(o => o.value === value) ? '' : (value || '')
    const inheritedLabel = t(options.find(o => o.value === resolvedInherited)?.labelKey || fallbackKey)
    return <InheritedSelect label={label} description={descriptionKey ? t(descriptionKey) : undefined} value={selectValue} inheritedLabel={inheritedLabel} options={options} onChange={onChange} />
  }
}

export function BoolTri({ label, value, inherited, onChange }: {
  label: string; value: boolean | null; inherited?: boolean | null; onChange: (v: boolean | null) => void
}) {
  const { t } = useTranslation()
  const inheritedLabel = inherited == null ? t('common.notSet') : t(inherited ? 'settings.bool.true' : 'settings.bool.false')
  return (
    <InheritedSelect
      label={label}
      ariaLabel={label}
      value={value === null ? '' : String(value)}
      inheritedLabel={inheritedLabel}
      options={[{ value: 'true', labelKey: 'settings.bool.true' }, { value: 'false', labelKey: 'settings.bool.false' }]}
      onChange={v => onChange(v === '' ? null : v === 'true')}
    />
  )
}

export function AgentApprovalModeSelect({ value, disabled, onChange }: {
  value: AgentApprovalMode; disabled?: boolean; onChange: (value: AgentApprovalMode) => void
}) {
  const { t } = useTranslation()
  return (
    <FieldRow label={t('settings.agent.approvalMode')}>
      <div className="grid gap-1.5">
        <Select value={value} disabled={disabled} onValueChange={next => onChange(next as AgentApprovalMode)}>
          <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent className="nova-panel border text-[var(--nova-text)]">
            {AGENT_APPROVAL_MODES.map(mode => <SelectItem key={mode} value={mode}>{t(`agentApproval.mode.${mode}.label`)}</SelectItem>)}
          </SelectContent>
        </Select>
        <span className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(`agentApproval.mode.${value}.description`)}</span>
      </div>
    </FieldRow>
  )
}

export function ShellEnvironmentSelect({ value, inherited, onChange }: {
  value?: ShellEnvironmentMode; inherited?: ShellEnvironmentMode; onChange: (value: ShellEnvironmentMode | undefined) => void
}) {
  const { t } = useTranslation()
  return (
    <InheritedSelect
      label={t('settings.agent.shellEnvironmentMode')}
      value={value || ''}
      inheritedLabel={t(`settings.agent.shellEnvironment.${inherited || 'auto'}`)}
      options={SHELL_ENV_OPTIONS}
      onChange={v => onChange(v ? v as ShellEnvironmentMode : undefined)}
    />
  )
}

export const TraceCaptureSelect = makeOptionSelect(TRACE_CAPTURE_OPTIONS, 'summary', 'settings.debug.traceCaptureSummary')
export const TraceExporterSelect = makeOptionSelect(TRACE_EXPORTER_OPTIONS, 'local', 'settings.debug.traceExporterLocal', true)
export const LanguageSelect = makeOptionSelect(LOCALE_OPTIONS, 'auto', 'locale.auto')
export const ThemeSelect = makeOptionSelect(THEME_OPTIONS, 'dark', 'settings.theme.dark')
export const MotionIntensitySelect = makeOptionSelect(MOTION_INTENSITY_OPTIONS, 'system', 'settings.motion.system', false, 'settings.appearance.motionIntensityDescription')

export function AgentTraceDisplaySelect({ value, onChange }: { value?: AgentTraceDisplay; onChange: (value: AgentTraceDisplay) => void }) {
  const { t } = useTranslation()
  return (
    <FieldRow label={t('settings.appearance.agentTraceDisplay')} description={t('settings.appearance.agentTraceDisplayDescription')}>
      <Select value={value || 'compact'} onValueChange={next => onChange(next as AgentTraceDisplay)}>
        <SelectTrigger size="sm" className="w-full" aria-label={t('settings.appearance.agentTraceDisplay')}><SelectValue /></SelectTrigger>
        <SelectContent className="nova-panel border text-[var(--nova-text)]">
          <SelectItem value="compact">{t('settings.agentTrace.compact')}</SelectItem>
          <SelectItem value="live">{t('settings.agentTrace.live')}</SelectItem>
        </SelectContent>
      </Select>
    </FieldRow>
  )
}

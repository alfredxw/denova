import Form from '@rjsf/shadcn'
import { customizeValidator } from '@rjsf/validator-ajv8'
import Ajv2020 from 'ajv/dist/2020'
import { rangeSpec, TranslatableString, type FieldTemplateProps, type WidgetProps } from '@rjsf/utils'
import { useId } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Field, FieldContent, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Slider } from '@/components/ui/slider'
import { Switch } from '@/components/ui/switch'
import { getAgentChatProjects } from '@/features/agent-chat/api'
import { fetchSettings } from '@/features/settings/api'
import { imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { selectableModelProfiles } from '@/features/settings/model-profiles'
import { management, platformError, platformLocale, type ConfigurationDocument, type Manifest, type RuntimeSetupDocument } from './api'

export const configurationValidator = customizeValidator({ AjvClass: Ajv2020, ajvOptionsOverrides: { strict: false } })
const translationKeys = new Map(Object.entries(TranslatableString).map(([k, v]) => [v, k]))

export interface Setup { projectId: string; models: Record<string, string>; configuration: Record<string, unknown> }
export const emptySetup: Setup = { projectId: '', models: {}, configuration: {} }

function ConfigurationField({ id, children, displayLabel, label, required, rawDescription, rawErrors, hidden, disabled, schema, uiSchema }: FieldTemplateProps) {
  if (hidden) return <div hidden>{children}</div>
  const invalid = Boolean(rawErrors?.length)
  if (schema.type !== 'object' && schema.type !== 'array' && uiSchema?.['ui:widget'] !== 'textarea') {
    return (
      <Field orientation={schema.type === 'boolean' ? 'horizontal' : 'responsive'} data-invalid={invalid} data-disabled={disabled} className="min-w-0 gap-3 border-t py-2.5">
        <FieldContent className="min-w-0">
          <FieldLabel htmlFor={id} className="[overflow-wrap:anywhere]">{label}{required && ' *'}</FieldLabel>
          {rawDescription && <FieldDescription className="text-xs leading-relaxed [overflow-wrap:anywhere]">{rawDescription}</FieldDescription>}
          {invalid && <FieldError>{rawErrors!.join(' · ')}</FieldError>}
        </FieldContent>
        <div className={schema.type === 'boolean' ? 'flex shrink-0 items-center' : 'min-w-0 @md/field-group:basis-64 @md/field-group:shrink-0 @md/field-group:max-w-[50%]'}>{children}</div>
      </Field>
    )
  }
  return (
    <Field data-invalid={invalid} data-disabled={disabled} className="min-w-0">
      {displayLabel && <FieldLabel htmlFor={id} className="break-words">{label}{required && ' *'}</FieldLabel>}
      {children}
      {rawDescription && <FieldDescription className="break-words">{rawDescription}</FieldDescription>}
      {invalid && <FieldError>{rawErrors!.join(' · ')}</FieldError>}
    </Field>
  )
}

const BooleanSetting = ({ id, value, disabled, readonly, onChange, rawErrors }: WidgetProps) => (
  <Switch id={id} checked={Boolean(value)} disabled={disabled || readonly} onCheckedChange={onChange} aria-invalid={Boolean(rawErrors?.length)} />
)

function RangeSetting({ id, label, value, schema, options, disabled, readonly, onChange }: WidgetProps) {
  const suffix = typeof options.suffix === 'string' ? options.suffix : ''
  return (
    <div className="flex min-w-0 items-center gap-3 py-2">
      <Slider id={id} aria-label={label} aria-valuetext={`${value}${suffix}`} {...rangeSpec(schema)} value={[value ?? schema.minimum ?? 0]} disabled={disabled || readonly} onValueChange={([next]) => onChange(next)} />
      <output className="min-w-9 shrink-0 text-right text-xs tabular-nums text-muted-foreground">{value}{suffix}</output>
    </div>
  )
}

function ChoiceSetting({ id, value, options, disabled, readonly, onChange, rawErrors, multiple }: WidgetProps) {
  const { t } = useTranslation()
  const choices = options.enumOptions ?? []
  if (multiple) {
    return (
      <select id={id} multiple value={(value ?? []).map((item: unknown) => String(choices.findIndex((o) => o.value === item)))} disabled={disabled || readonly}
        aria-invalid={Boolean(rawErrors?.length)} onChange={(e) => onChange(Array.from(e.target.selectedOptions, (o) => choices[Number(o.value)].value))}>
        {choices.map((o, i) => <option key={i} value={String(i)}>{o.label}</option>)}
      </select>
    )
  }
  const selected = choices.findIndex((o) => o.value === value)
  return (
    <Select value={selected < 0 ? '' : String(selected)} disabled={disabled || readonly} onValueChange={(next) => onChange(choices[Number(next)].value)}>
      <SelectTrigger id={id} aria-invalid={Boolean(rawErrors?.length)} className="w-full"><SelectValue placeholder={t('platform.settings.choose')} /></SelectTrigger>
      <SelectContent><SelectGroup>{choices.map((o, i) => <SelectItem key={i} value={String(i)}>{o.label}</SelectItem>)}</SelectGroup></SelectContent>
    </Select>
  )
}

/** Declarative host-owned settings/setup form renderer. */
export function ConfigurationForm({ definition, values, disabled, onChange }: {
  definition: NonNullable<ConfigurationDocument['form']>; values: Record<string, unknown>; disabled: boolean
  onChange: (values: Record<string, unknown>) => void; onValidityChange?: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const idPrefix = useId()
  return (
    <FieldGroup className="gap-0">
      <Form schema={definition.schema} uiSchema={definition.uiSchema} formData={values} validator={configurationValidator}
        idPrefix={idPrefix} tagName="div" disabled={disabled} showErrorList={false} liveValidate="onChange" omitExtraData={false}
        templates={{ FieldTemplate: ConfigurationField }} widgets={{ CheckboxWidget: BooleanSetting, SelectWidget: ChoiceSetting, RangeWidget: RangeSetting }}
        translateString={(text, params = []) => params.reduce((res, p, i) => res.replaceAll(`%${i + 1}`, p), t(`platform.form.${translationKeys.get(text)}`))}
        transformErrors={(errors) => errors.map((e) => ({ ...e, message: t('platform.settings.invalidValue') }))}
        onChange={(e) => onChange(e.formData ?? {})}><span /></Form>
    </FieldGroup>
  )
}

/** Store only deviations from defaults; removing a table override inherits it. */
export function configurationOverrides(values: Record<string, unknown>, defaults: Record<string, unknown>): Record<string, unknown> {
  const result: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(values)) {
    if (value === undefined) continue
    const fallback = defaults[key]
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      const table = fallback && typeof fallback === 'object' && !Array.isArray(fallback) ? (fallback as Record<string, unknown>) : undefined
      const nested = configurationOverrides(value as Record<string, unknown>, table ?? {})
      if (Object.keys(nested).length || !table) result[key] = nested
    } else if (JSON.stringify(value) !== JSON.stringify(fallback)) result[key] = value
  }
  return result
}

/** Explicit Project and model assignments never contain provider credentials. */
export function RuntimeSetup({ manifest, value, onChange, projectLocked = false, configurationEndpoint, modelRequirements }: {
  manifest?: Manifest; value: Setup; onChange: (value: Setup) => void
  projectLocked?: boolean; configurationEndpoint?: string; modelRequirements?: RuntimeSetupDocument['models']
}) {
  const { t, i18n } = useTranslation()
  const inputId = useId()
  const form = useQuery({
    queryKey: ['platform', 'setup', configurationEndpoint, i18n.language],
    queryFn: () => management<RuntimeSetupDocument>(`${configurationEndpoint}${configurationEndpoint!.includes('?') ? '&' : '?'}locale=${platformLocale(i18n.language)}`),
    enabled: Boolean(configurationEndpoint), staleTime: 'static', refetchOnWindowFocus: false,
  })
  const projects = useQuery({ queryKey: ['platform', 'projects'], queryFn: () => getAgentChatProjects(), enabled: !projectLocked })
  const settings = useQuery({ queryKey: ['platform', 'settings'], queryFn: fetchSettings })
  const slots = modelRequirements ?? form.data?.models ?? []
  const profiles = selectableModelProfiles(settings.data?.effective).filter((p): p is typeof p & { id: string } => Boolean(p.id))
  const imageProfiles = imageAPIProfilesWithDefault(settings.data?.effective).filter((p): p is typeof p & { id: string } => Boolean(p.id))

  return (
    <FieldGroup>
      {!projectLocked && (
        <Field>
          <FieldLabel htmlFor={`${inputId}-project`}>{t('platform.project')}</FieldLabel>
          <Select value={value.projectId} onValueChange={(projectId) => onChange({ ...value, projectId })}>
            <SelectTrigger id={`${inputId}-project`} className="w-full"><SelectValue placeholder={t('platform.selectProject')} /></SelectTrigger>
            <SelectContent><SelectGroup>{(projects.data ?? []).filter((p) => p.status === 'available').map((p) => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}</SelectGroup></SelectContent>
          </Select>
        </Field>
      )}
      {slots.map((slot, index) => (
        <Field key={slot.key}>
          <FieldLabel htmlFor={`${inputId}-model-${index}`}>
            {t(slot.kind === 'image' ? 'platform.imageModel' : 'platform.model')}{slots.length > 1 ? ` ${index + 1}` : ''}{slot.required ? ` (${t('platform.required')})` : ''}
          </FieldLabel>
          <Select value={value.models[slot.key] ?? (slot.required ? '' : '__unconfigured')} onValueChange={(profile) => {
            const models = { ...value.models }
            if (profile === '__unconfigured') delete models[slot.key]; else models[slot.key] = profile
            onChange({ ...value, models })
          }}>
            <SelectTrigger id={`${inputId}-model-${index}`} className="w-full"><SelectValue placeholder={t('platform.selectModel')} /></SelectTrigger>
            <SelectContent><SelectGroup>
              {!slot.required && <SelectItem value="__unconfigured">{t('platform.selectModel')}</SelectItem>}
              {(slot.kind === 'image' ? imageProfiles : profiles).map((p) => <SelectItem key={p.id} value={p.id}>{p.name || p.id}</SelectItem>)}
            </SelectGroup></SelectContent>
          </Select>
        </Field>
      ))}
      {form.error && <InlineErrorNotice message={platformError(form.error)} />}
      {form.data?.form && (
        <div className="flex min-w-0 flex-col gap-3">
          <p className="text-sm text-muted-foreground">{t(manifest?.game ? 'platform.settings.setupHelp' : 'platform.previewDescription')}</p>
          <ConfigurationForm definition={form.data.form} values={Object.keys(value.configuration).length ? value.configuration : form.data.values} disabled={false} onChange={(configuration) => onChange({ ...value, configuration })} />
        </div>
      )}
    </FieldGroup>
  )
}

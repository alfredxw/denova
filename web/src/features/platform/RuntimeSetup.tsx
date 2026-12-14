import { useId } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { getAgentChatProjects } from '@/features/agent-chat/api'
import { fetchSettings } from '@/features/settings/api'
import { imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { selectableModelProfiles } from '@/features/settings/model-profiles'
import { management, platformError, platformLocale, type Manifest, type RuntimeSetupDocument } from './api'
import { ConfigurationForm } from './ConfigurationForm'

export interface Setup { projectId: string; models: Record<string, string>; configuration: Record<string, unknown> }
export const emptySetup: Setup = { projectId: '', models: {}, configuration: {} }

/** Explicit Project and model assignments never contain provider credentials. */
export function RuntimeSetup({ manifest, value, onChange, projectLocked = false, configurationEndpoint, modelRequirements }: {
  manifest?: Manifest
  value: Setup
  onChange: (value: Setup) => void
  projectLocked?: boolean
  configurationEndpoint?: string
  modelRequirements?: RuntimeSetupDocument['models']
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
            <SelectContent><SelectGroup>
              {(projects.data ?? []).filter((p) => p.status === 'available').map((p) => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}
            </SelectGroup></SelectContent>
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

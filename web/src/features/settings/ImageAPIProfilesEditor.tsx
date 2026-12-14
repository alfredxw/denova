import { Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { pingImageProfile } from './api'
import { ApiKeyInput } from './ApiKeyInput'
import { ComfyUIWorkflowBrowser } from './ComfyUIWorkflowBrowser'
import { EndpointModelsSection, EndpointProfilesShell, nextProfileIDAfterRemoval, ProfileField, ProfilePingButton, profileSummary, uniqueID, useStableKeys } from './EndpointProfilesShell'
import {
  DEFAULT_IMAGE_API_PROFILE_ID, IMAGE_API_PROTOCOLS, imageAPIEndpointDefaults, imageAPIEndpointID,
  imageAPIEndpointLabel, imageAPIProfileDefaults, imageAPIProfileID, imageAPIProfileLabel, imageAPIProvider,
  newImageAPIEndpoint, newImageAPIProfile, type ImageAPIProvider,
} from './image-profiles'
import { SettingsDisclosureCard } from './SettingsDisclosureCard'
import { IMAGE_ENDPOINT_FIELD_KEYS, type SettingsFieldRequest } from './settings-sections'
import type { ImageAPIEndpointSettings, ImageAPIProfileSettings } from './types'

const PROVIDER_DEFAULT = '__provider_default__'
const MAX_PROMPT_GUIDE = 64 * 1024
const FORMAT_OPTIONS = ['png', 'jpeg', 'webp']
const IMAGE_PROVIDERS: ImageAPIProvider[] = ['openai', 'xai', 'comfyui', 'volcengine', 'google', 'custom']
const PROTOCOL_OPTIONS: Record<string, { aspect?: string[]; resolution?: string[]; quality?: string[] }> = {
  'xai-images': { aspect: ['1:1', '16:9', '9:16', '4:3', '3:4', '3:2', '2:3', '2:1', '1:2', '19.5:9', '9:19.5', '20:9', '9:20'], resolution: ['1k', '2k'], quality: ['medium', 'low'] },
  'gemini-images': { aspect: ['1:1', '1:4', '1:8', '2:3', '3:2', '3:4', '4:1', '4:3', '4:5', '5:4', '8:1', '9:16', '16:9', '21:9'], resolution: ['512', '1K', '2K', '4K'] },
  'ark-images': { resolution: ['1K', '2K', '4K'] },
  'openai-images': { quality: ['auto', 'high', 'medium', 'low', 'standard', 'hd'] },
}

const providerLabel = (p: ImageAPIProvider, t: (k: string) => string) =>
  p === 'volcengine' ? t('settings.imageApi.providerVolcengine') : p === 'custom' ? t('settings.imageApi.providerCustom')
    : { openai: 'OpenAI', xai: 'xAI / Grok', comfyui: 'ComfyUI', google: 'Google Gemini' }[p]

const protocolLabel = (p: string, t: (k: string) => string) =>
  p === 'ark-images' ? t('settings.imageApi.protocolArk')
    : ({ 'openai-images': 'OpenAI Images API', 'xai-images': 'xAI Images API', 'gemini-images': 'Gemini generateContent', 'comfyui-workflow': 'ComfyUI Workflow API' } as Record<string, string>)[p] ?? p

function imageProfileFieldKeys(protocol: string): string[] {
  const opts = PROTOCOL_OPTIONS[protocol] ?? {}
  return [
    'settings.imageApi.profileAliasLabel', 'settings.imageApi.promptGuide',
    ...(protocol !== 'comfyui-workflow' ? ['settings.imageApi.profileModelLabel'] : []),
    ...(protocol === 'openai-images' || protocol === 'comfyui-workflow' ? ['settings.imageApi.defaultSize'] : []),
    ...(opts.aspect ? ['settings.imageApi.defaultAspectRatio'] : []),
    ...(opts.resolution ? ['settings.imageApi.defaultResolution'] : []),
    ...(opts.quality ? ['settings.imageApi.defaultQuality'] : []),
    ...(protocol === 'openai-images' || protocol === 'ark-images' ? ['settings.imageApi.defaultOutputFormat'] : []),
  ]
}

export function ImageAPIProfilesEditor({
  endpoints, effectiveEndpoints, profiles, effectiveProfiles, defaultProfileID, effectiveDefaultProfileID,
  fieldRequest, onDefaultProfileChange, onEndpointsChange, onProfilesChange,
}: {
  endpoints: ImageAPIEndpointSettings[]; effectiveEndpoints: ImageAPIEndpointSettings[]
  profiles: ImageAPIProfileSettings[]; effectiveProfiles: ImageAPIProfileSettings[]
  defaultProfileID: string; effectiveDefaultProfileID: string; fieldRequest?: SettingsFieldRequest
  onDefaultProfileChange: (id: string) => void; onEndpointsChange: (e: ImageAPIEndpointSettings[]) => void; onProfilesChange: (p: ImageAPIProfileSettings[]) => void
}) {
  const { t } = useTranslation()
  const { keys: profileKeys, ref: profileKeysRef } = useStableKeys(profiles.length, 'image-profile')
  const seen = new Set<string>()
  const profileOptions = [...effectiveProfiles, ...profiles].flatMap((p) => {
    const id = imageAPIProfileID(p)
    if (!id || seen.has(id)) return []
    seen.add(id)
    return [{ id, label: imageAPIProfileLabel(p) || id }]
  })
  const effectiveDefaultLabel = profileOptions.find((p) => p.id === effectiveDefaultProfileID)?.label || effectiveDefaultProfileID || DEFAULT_IMAGE_API_PROFILE_ID
  const selectedDefaultID = defaultProfileID || effectiveDefaultProfileID || DEFAULT_IMAGE_API_PROFILE_ID

  const fieldKey = fieldRequest?.fieldKey || ''
  const endpointSearch = IMAGE_ENDPOINT_FIELD_KEYS.includes(fieldKey)
  const searchEndpointIndex = endpoints.findIndex((e) => {
    const provider = imageAPIProvider(e.provider)
    if (endpointSearch) {
      if (fieldKey === 'settings.imageApi.protocol') return provider === 'custom'
      if (fieldKey === 'settings.imageApi.profileKeyLabel') return provider !== 'comfyui'
      return true
    }
    const protocol = e.protocol || imageAPIEndpointDefaults(provider).protocol || 'openai-images'
    return imageProfileFieldKeys(protocol).includes(fieldKey) && profiles.some((p) => p.endpoint_id?.trim() === imageAPIEndpointID(e))
  })

  const updateEndpoint = (i: number, patch: Partial<ImageAPIEndpointSettings>) => onEndpointsChange(endpoints.map((e, idx) => idx === i ? { ...e, ...patch } : e))
  const updateProfile = (i: number, patch: Partial<ImageAPIProfileSettings>) => onProfilesChange(profiles.map((p, idx) => idx === i ? { ...p, ...patch } : p))
  const uniqueProfileID = (base: string, skipIndex: number) => uniqueID(base.trim() || 'image-model', profiles.flatMap((p, i) => i === skipIndex ? [] : [imageAPIProfileID(p)]))

  return (
    <EndpointProfilesShell
      heading={t('settings.imageApi.profiles')}
      routingHint={t('settings.imageApi.endpointRoutingHint')}
      defaultLabel={t('settings.imageApi.defaultProfile')}
      defaultValue={defaultProfileID}
      effectiveDefaultLabel={effectiveDefaultLabel}
      options={profileOptions}
      onDefaultChange={onDefaultProfileChange}
      emptyNotice={endpoints.length === 0 ? t('settings.imageApi.endpointEmpty', { count: effectiveEndpoints.length }) : undefined}
      addEndpointLabel={t('settings.imageApi.addEndpoint')}
      onAddEndpoint={() => onEndpointsChange([...endpoints, { id: uniqueID('image-endpoint', endpoints.map(imageAPIEndpointID)), name: '', ...newImageAPIEndpoint('openai') }])}
    >
      {endpoints.map((endpoint, endpointIndex) => {
        const endpointID = imageAPIEndpointID(endpoint)
        const provider = imageAPIProvider(endpoint.provider)
        const endpointDefaults = imageAPIEndpointDefaults(provider)
        const protocol = endpoint.protocol || endpointDefaults.protocol || 'openai-images'
        const endpointProfiles = profiles.map((profile, index) => ({ profile, index })).filter(({ profile }) => profile.endpoint_id?.trim() === endpointID)
        const opts = PROTOCOL_OPTIONS[protocol] ?? {}
        const fields = imageProfileFieldKeys(protocol)
        return (
          <SettingsDisclosureCard
            key={endpointID || `image-endpoint-${endpointIndex}`}
            level="connection"
            badge={t('settings.imageApi.endpointName', { index: endpointIndex + 1 })}
            title={imageAPIEndpointLabel(endpoint) || t('settings.imageApi.endpointUntitled')}
            subtitle={t('settings.imageApi.endpointSummary', { route: endpoint.base_url?.trim() || providerLabel(provider, t), count: endpointProfiles.length })}
            defaultOpen={!endpoint.base_url?.trim() || endpointProfiles.length === 0}
            revealRequest={endpointIndex === searchEndpointIndex ? fieldRequest : undefined}
            actions={<Button type="button" variant="ghost" size="icon-sm" disabled={endpointProfiles.length > 0} title={t(endpointProfiles.length > 0 ? 'settings.imageApi.endpointDeleteBlocked' : 'settings.imageApi.deleteEndpoint')} aria-label={t('settings.imageApi.deleteEndpoint')} onClick={() => onEndpointsChange(endpoints.filter((_, idx) => idx !== endpointIndex))}><Trash2 /></Button>}
          >
            <div className="px-3 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settings.imageApi.endpointSettings')}</div>
            <div className="grid gap-2 p-3 pt-2 md:grid-cols-12">
              <ProfileField label={t('settings.imageApi.endpointAliasLabel')} className="md:col-span-3">
                <Input value={endpoint.name ?? ''} placeholder={t('settings.imageApi.endpointAliasPlaceholder')} onChange={(e) => updateEndpoint(endpointIndex, { name: e.target.value })} />
              </ProfileField>
              <ProfileField label={t('settings.imageApi.provider')} className="md:col-span-3">
                <Select value={provider} onValueChange={(v) => onEndpointsChange(endpoints.map((ep, idx) => idx === endpointIndex ? { id: ep.id, name: ep.name, ...newImageAPIEndpoint(v as ImageAPIProvider) } : ep))}>
                  <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>{IMAGE_PROVIDERS.map((p) => <SelectItem key={p} value={p}>{providerLabel(p, t)}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              </ProfileField>
              {provider === 'custom' && (
                <ProfileField label={t('settings.imageApi.protocol')} className="md:col-span-3">
                  <Select value={protocol} onValueChange={(v) => updateEndpoint(endpointIndex, { protocol: v })}>
                    <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
                    <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>{IMAGE_API_PROTOCOLS.map((p) => <SelectItem key={p} value={p}>{protocolLabel(p, t)}</SelectItem>)}</SelectGroup></SelectContent>
                  </Select>
                </ProfileField>
              )}
              <ProfileField label={t('common.baseUrl')} className={provider === 'custom' ? 'md:col-span-3' : 'md:col-span-6'}>
                <Input value={endpoint.base_url ?? ''} placeholder={endpointDefaults.base_url || t('settings.imageApi.baseUrlPlaceholder')} onChange={(e) => updateEndpoint(endpointIndex, { base_url: e.target.value })} />
              </ProfileField>
              {provider !== 'comfyui' && (
                <ProfileField label={t('settings.imageApi.profileKeyLabel')} className="md:col-span-6">
                  <ApiKeyInput label={t('settings.imageApi.profileKeyLabel')} value={endpoint.api_key ?? ''} placeholder={t('settings.imageApi.profileKeyInheritPlaceholder')} onChange={(api_key) => updateEndpoint(endpointIndex, { api_key })} />
                </ProfileField>
              )}
            </div>
            <EndpointModelsSection
              heading={t('settings.imageApi.endpointModels', { count: endpointProfiles.length })}
              emptyText={t('settings.imageApi.endpointModelsEmpty')}
              hasItems={endpointProfiles.length > 0}
              actions={
                <Button type="button" variant="outline" size="sm" onClick={() => {
                  const p = newImageAPIProfile(provider, endpointID)
                  p.id = uniqueProfileID(p.model || `${provider}-image`, -1)
                  p.model = ''
                  onProfilesChange([...profiles, p])
                }}>
                  <Plus data-icon="inline-start" />{t('settings.imageApi.addProfile')}
                </Button>
              }
            >
              {endpointProfiles.map(({ profile, index }, childIndex) => {
                const defaults = imageAPIProfileDefaults(provider)
                const usesComfyUI = protocol === 'comfyui-workflow'
                const title = imageAPIProfileLabel(profile) || t('settings.imageApi.profileUntitled')
                const identity = (usesComfyUI ? profile.comfyui?.workflow_name?.trim() : profile.model?.trim()) ?? ''
                return (
                  <SettingsDisclosureCard
                    key={profileKeys[index]} level="model"
                    badge={imageAPIProfileID(profile) === selectedDefaultID ? t('settings.imageApi.defaultProfileName') : t('settings.imageApi.profileName', { index: childIndex + 1 })}
                    title={title} subtitle={profileSummary(identity, imageAPIEndpointLabel(endpoint), title, t('settings.imageApi.profileModelMissing'))}
                    defaultOpen={!(usesComfyUI ? profile.comfyui?.workflow : profile.model?.trim())}
                    revealRequest={!endpointSearch && endpointIndex === searchEndpointIndex && childIndex === 0 ? fieldRequest : undefined}
                    actions={
                      <Button type="button" variant="ghost" size="icon-sm" aria-label={t('settings.imageApi.deleteProfile')} onClick={() => {
                        const removedID = imageAPIProfileID(profiles[index])
                        if (removedID && selectedDefaultID === removedID) onDefaultProfileChange(nextProfileIDAfterRemoval(profiles, index, imageAPIProfileID))
                        profileKeysRef.current.splice(index, 1)
                        onProfilesChange(profiles.filter((_, idx) => idx !== index))
                      }}><Trash2 /></Button>
                    }
                  >
                    <div className="px-2.5 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settings.imageApi.profileSettings')}</div>
                    <div className="grid gap-2 p-2.5 pt-2 md:grid-cols-12">
                      {!usesComfyUI && (
                        <ProfileField label={t('settings.imageApi.profileModelLabel')} className="md:col-span-8">
                          <Input value={profile.model ?? ''} placeholder={defaults.model || t('settings.imageApi.profileModelPlaceholder')} onChange={(e) => {
                            const prevID = imageAPIProfileID(profile)
                            const syncID = !prevID || prevID === (profile.model?.trim() ?? '')
                            const nextID = syncID ? uniqueProfileID(e.target.value, index) : profile.id
                            updateProfile(index, { id: nextID, model: e.target.value })
                            if (syncID && prevID && selectedDefaultID === prevID && nextID !== prevID) onDefaultProfileChange(nextID || '')
                          }} />
                        </ProfileField>
                      )}
                      <ProfileField label={t('settings.imageApi.profileAliasLabel')} className={usesComfyUI ? 'md:col-span-12' : 'md:col-span-4'}>
                        <Input value={profile.name ?? ''} placeholder={t('settings.imageApi.profileAliasPlaceholder')} onChange={(e) => updateProfile(index, { name: e.target.value })} />
                      </ProfileField>
                      {usesComfyUI && <ComfyUIWorkflowBrowser endpoint={endpoint} profile={profile} onChange={(comfyui) => updateProfile(index, { comfyui })} />}
                      {fields.includes('settings.imageApi.defaultSize') && (
                        <ProfileField label={t('settings.imageApi.defaultSize')} className="md:col-span-3">
                          <Input value={profile.default_size ?? ''} placeholder={defaults.default_size || t('settings.imageApi.providerDefault')} onChange={(e) => updateProfile(index, { default_size: e.target.value })} />
                        </ProfileField>
                      )}
                      {opts.aspect && <OptionSelect label={t('settings.imageApi.defaultAspectRatio')} value={profile.default_aspect_ratio ?? ''} options={opts.aspect} onChange={(v) => updateProfile(index, { default_aspect_ratio: v })} />}
                      {opts.resolution && <OptionSelect label={t('settings.imageApi.defaultResolution')} value={profile.default_resolution ?? ''} options={opts.resolution} onChange={(v) => updateProfile(index, { default_resolution: v })} />}
                      {opts.quality && <OptionSelect label={t('settings.imageApi.defaultQuality')} value={profile.default_quality ?? ''} options={opts.quality} onChange={(v) => updateProfile(index, { default_quality: v })} />}
                      {fields.includes('settings.imageApi.defaultOutputFormat') && <OptionSelect label={t('settings.imageApi.defaultOutputFormat')} value={profile.default_output_format ?? ''} options={FORMAT_OPTIONS} onChange={(v) => updateProfile(index, { default_output_format: v })} />}
                      <ProfileField label={t('settings.imageApi.promptGuide')} className="md:col-span-12">
                        <Textarea aria-label={t('settings.imageApi.promptGuide')} value={profile.prompt_guide ?? ''} maxLength={MAX_PROMPT_GUIDE} rows={5} placeholder={t('settings.imageApi.promptGuidePlaceholder')} onChange={(e) => updateProfile(index, { prompt_guide: e.target.value })} />
                        <span className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('settings.imageApi.promptGuideHint')}</span>
                      </ProfileField>
                    </div>
                    <div className="border-t border-[var(--nova-border-soft)] px-2.5 py-2">
                      <ProfilePingButton
                        endpoint={endpoint} profile={profile} onPing={pingImageProfile}
                        actionLabel={t('settings.imageApi.pingAction')} testingLabel={t('settings.imageApi.pingTesting')} hintLabel={t('settings.imageApi.pingHint')}
                        formatSuccess={(r) => t('settings.imageApi.pingSuccess', { latency: r.latency_ms, provider: r.provider })}
                        formatError={(error) => t('settings.imageApi.pingFailure', { error })}
                      />
                    </div>
                  </SettingsDisclosureCard>
                )
              })}
            </EndpointModelsSection>
          </SettingsDisclosureCard>
        )
      })}
    </EndpointProfilesShell>
  )
}

function OptionSelect({ label, value, options, onChange }: { label: string; value: string; options: string[]; onChange: (v: string) => void }) {
  const { t } = useTranslation()
  return (
    <ProfileField label={label} className="md:col-span-3">
      <Select value={value || PROVIDER_DEFAULT} onValueChange={(next) => onChange(next === PROVIDER_DEFAULT ? '' : next)}>
        <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
        <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>
          <SelectItem value={PROVIDER_DEFAULT}>{t('settings.imageApi.providerDefault')}</SelectItem>
          {options.map((o) => <SelectItem key={o} value={o}>{o}</SelectItem>)}
        </SelectGroup></SelectContent>
      </Select>
    </ProfileField>
  )
}

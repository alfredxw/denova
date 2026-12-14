import { Fragment, useEffect, useState } from 'react'
import { Check, ChevronDown, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'
import { fetchModelCatalog, pingModelProfile } from './api'
import { ApiKeyInput } from './ApiKeyInput'
import { EndpointModelsSection, EndpointProfilesShell, ProfileField, ProfilePingButton, profileSummary, uniqueID, useStableKeys } from './EndpointProfilesShell'
import { ModelDiscoveryInput, ModelDiscoveryPicker } from './ModelDiscovery'
import {
  DEFAULT_MODEL_PROFILE_ID, FALLBACK_MODEL_PROTOCOLS, MODEL_PROTOCOL_ANTHROPIC_MESSAGES,
  MODEL_PROTOCOL_CHAT_COMPLETIONS, MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI, MODEL_PROTOCOL_RESPONSES,
  MODEL_PROVIDER_OPENAI_COMPATIBLE, modelEndpointID, modelEndpointLabel, modelProfileID, modelProfileLabel,
} from './model-profiles'
import { SettingsDisclosureCard } from './SettingsDisclosureCard'
import { MODEL_ENDPOINT_FIELD_KEYS, MODEL_PROFILE_FIELD_KEYS, type SettingsFieldRequest } from './settings-sections'
import type { ModelCatalog, ModelEndpointSettings, ModelInfo, ModelProfileSettings, ModelProviderPreset } from './types'

const DEFAULT_CONTEXT_WINDOW = 400000
const MIN_CONTEXT_WINDOW = 1024
const MAX_CONTEXT_WINDOW = 2000000
const CONTEXT_PRESETS = [200000, DEFAULT_CONTEXT_WINDOW, 1000000]
const PROVIDER_DEFAULT = '__provider_default__'
const EMPTY_CATALOG: ModelCatalog = { providers: [], protocols: FALLBACK_MODEL_PROTOCOLS }
const PROTOCOL_LABEL_KEYS: Record<string, string> = {
  [MODEL_PROTOCOL_CHAT_COMPLETIONS]: 'settings.model.profileProtocolChatCompletions',
  [MODEL_PROTOCOL_RESPONSES]: 'settings.model.profileProtocolResponses',
  [MODEL_PROTOCOL_ANTHROPIC_MESSAGES]: 'settings.model.profileProtocolAnthropicMessages',
  [MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI]: 'settings.model.profileProtocolGoogleGenerativeAI',
}
const normalizeURL = (v?: string) => v?.trim().toLowerCase().replace(/\/+$/, '') ?? ''

export function ModelProfilesEditor({
  endpoints, effectiveEndpoints, profiles, effectiveProfiles, defaultProfileID, effectiveDefaultProfileID,
  fieldRequest, onDefaultProfileChange, onEndpointsChange, onProfilesChange,
}: {
  endpoints: ModelEndpointSettings[]; effectiveEndpoints: ModelEndpointSettings[]
  profiles: ModelProfileSettings[]; effectiveProfiles: ModelProfileSettings[]
  defaultProfileID: string; effectiveDefaultProfileID: string; fieldRequest?: SettingsFieldRequest
  onDefaultProfileChange: (id: string) => void; onEndpointsChange: (e: ModelEndpointSettings[]) => void; onProfilesChange: (p: ModelProfileSettings[]) => void
}) {
  const { t } = useTranslation()
  const [catalog, setCatalog] = useState<ModelCatalog>(EMPTY_CATALOG)
  const { keys: profileKeys, ref: profileKeysRef } = useStableKeys(profiles.length, 'model-profile')

  useEffect(() => {
    const req = new AbortController()
    void fetchModelCatalog(req.signal).then(
      (next) => setCatalog({ providers: next.providers ?? [], protocols: next.protocols?.length ? next.protocols : FALLBACK_MODEL_PROTOCOLS }),
      () => undefined,
    )
    return () => req.abort()
  }, [])

  const connections = new Map([...effectiveEndpoints, ...endpoints].map((e) => [modelEndpointID(e), e]))
  const optionsMap = new Map<string, { id: string; label: string; disabled: boolean; disabledLabel?: string }>()
  for (const p of [...effectiveProfiles, ...profiles]) {
    const id = modelProfileID(p)
    if (!id) continue
    const label = modelProfileLabel(p) || id
    optionsMap.set(id, { id, label, disabled: p.enabled === false || connections.get(p.endpoint_id?.trim() || '')?.enabled === false, disabledLabel: t('settings.model.disabledOption', { name: label }) })
  }
  const profileOptions = Array.from(optionsMap.values())
  const selectedDefaultID = defaultProfileID || effectiveDefaultProfileID || DEFAULT_MODEL_PROFILE_ID
  const effectiveDefaultLabel = profileOptions.find((p) => p.id === effectiveDefaultProfileID)?.label || t('settings.model.noDefaultProfile')

  const fieldKey = fieldRequest?.fieldKey || ''
  const profileSearch = MODEL_PROFILE_FIELD_KEYS.includes(fieldKey)
  const searchProfile = profileSearch ? profiles.find((p) => endpoints.some((e) => modelEndpointID(e) === p.endpoint_id?.trim())) : undefined
  const searchEndpointIndex = endpoints.findIndex((e) => {
    if (profileSearch) return modelEndpointID(e) === searchProfile?.endpoint_id?.trim()
    if (!MODEL_ENDPOINT_FIELD_KEYS.includes(fieldKey)) return false
    if (fieldKey === 'settings.model.sessionKeyMappingLabel' || fieldKey === 'settings.model.sessionKeyFieldLabel') {
      if (e.provider !== MODEL_PROVIDER_OPENAI_COMPATIBLE) return false
      if (fieldKey === 'settings.model.sessionKeyFieldLabel') return e.session_key_mapping?.location === 'header' || e.session_key_mapping?.location === 'body'
    }
    return true
  })

  const baseURLAfterRoute = (currentValue: string | undefined, providerID?: string, protocolID?: string) => {
    const current = currentValue?.trim() ?? ''
    const known = new Set(catalog.providers.flatMap((p) => Object.values(p.endpoints).map((ep) => normalizeURL(ep.base_url)).filter(Boolean)))
    if (current && !known.has(normalizeURL(current))) return current
    const provider = catalog.providers.find((c) => c.id === providerID?.trim())
    const protocol = protocolID?.trim() || provider?.default_protocol
    return (protocol && provider?.endpoints[protocol]?.base_url?.trim()) || ''
  }

  const updateEndpoint = (i: number, patch: Partial<ModelEndpointSettings>) => onEndpointsChange(endpoints.map((e, idx) => idx === i ? { ...e, ...patch } : e))
  const updateProfile = (i: number, patch: Partial<ModelProfileSettings>) => onProfilesChange(profiles.map((p, idx) => idx === i ? { ...p, ...patch } : p))
  const uniqueProfileID = (base: string, list: ModelProfileSettings[], skipIndex: number) =>
    uniqueID(base.trim() || 'model', list.flatMap((p, i) => i === skipIndex ? [] : [modelProfileID(p)]))

  const updateProfileModel = (i: number, model: string) => {
    const p = profiles[i]
    const prevID = modelProfileID(p)
    const syncID = !prevID || prevID === (p.model?.trim() ?? '')
    const nextID = syncID ? uniqueProfileID(model, profiles, i) : p.id
    updateProfile(i, { id: nextID, model })
    if (nextID && profileOptions.length === 0) onDefaultProfileChange(nextID)
    else if (syncID && prevID && selectedDefaultID === prevID && nextID !== prevID) onDefaultProfileChange(nextID || '')
  }

  const removeProfile = (i: number) => {
    const removedID = modelProfileID(profiles[i])
    if (removedID && selectedDefaultID === removedID) onDefaultProfileChange(profileOptions.find((p) => !p.disabled && p.id !== removedID)?.id || '')
    profileKeysRef.current.splice(i, 1)
    onProfilesChange(profiles.filter((_, idx) => idx !== i))
  }

  const addModels = (endpoint: ModelEndpointSettings, models: ModelInfo[]) => {
    const next = [...profiles]
    for (const m of models) {
      next.push({ id: uniqueProfileID(m.id, next, -1), name: m.display_name && m.display_name !== m.id ? m.display_name : undefined, endpoint_id: modelEndpointID(endpoint), model: m.id, context_window_tokens: DEFAULT_CONTEXT_WINDOW })
    }
    onProfilesChange(next)
    if (profileOptions.length === 0 && models.length > 0) onDefaultProfileChange(modelProfileID(next[profiles.length]))
  }

  return (
    <EndpointProfilesShell
      heading={t('settings.model.modelProfiles')}
      routingHint={t('settings.model.endpointRoutingHint')}
      defaultLabel={t('settings.model.defaultProfile')}
      defaultValue={defaultProfileID}
      effectiveDefaultLabel={effectiveDefaultLabel}
      options={profileOptions}
      onDefaultChange={onDefaultProfileChange}
      emptyNotice={endpoints.length === 0 ? (effectiveEndpoints.length > 0 ? t('settings.model.endpointInherited', { count: effectiveEndpoints.length }) : t('settings.model.endpointEmpty')) : undefined}
      addEndpointLabel={t('settings.model.addEndpoint')}
      onAddEndpoint={() => onEndpointsChange([...endpoints, { id: uniqueID('endpoint', endpoints.map(modelEndpointID)), name: '', provider: '', protocol: MODEL_PROTOCOL_CHAT_COMPLETIONS }])}
    >
      {endpoints.map((endpoint, endpointIndex) => {
        const endpointID = modelEndpointID(endpoint)
        const endpointProfiles = profiles.map((profile, index) => ({ profile, index })).filter(({ profile }) => profile.endpoint_id?.trim() === endpointID)
        const defaultProtocol = catalog.providers.find((p) => p.id === endpoint.provider)?.default_protocol
        const endpointName = modelEndpointLabel(endpoint) || t('settings.model.endpointUntitled')
        return (
          <SettingsDisclosureCard
            key={endpointID || `endpoint-${endpointIndex}`}
            level="connection"
            badge={t('settings.model.endpointName', { index: endpointIndex + 1 })}
            title={endpointName}
            subtitle={t('settings.model.endpointSummary', { route: endpoint.base_url?.trim() || endpoint.provider?.trim() || t('settings.model.endpointRouteMissing'), count: endpointProfiles.length })}
            defaultOpen={!(endpoint.provider?.trim() && endpoint.base_url?.trim() && endpointProfiles.length > 0)}
            revealRequest={endpointIndex === searchEndpointIndex ? fieldRequest : undefined}
            actions={
              <div className="flex items-center gap-3 pl-2">
                <Switch checked={endpoint.enabled !== false} onCheckedChange={(enabled) => updateEndpoint(endpointIndex, { enabled })} aria-label={t('settings.model.endpointEnabled', { name: endpointName })} title={t('settings.model.endpointEnabled', { name: endpointName })} />
                <Button type="button" variant="ghost" size="icon-sm" disabled={endpointProfiles.length > 0} title={t(endpointProfiles.length > 0 ? 'settings.model.endpointDeleteBlocked' : 'settings.model.deleteEndpoint')} aria-label={t('settings.model.deleteEndpoint')} onClick={() => onEndpointsChange(endpoints.filter((_, idx) => idx !== endpointIndex))}><Trash2 /></Button>
              </div>
            }
          >
            <div className="px-3 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settings.model.endpointSettings')}</div>
            <div className="grid gap-2 p-3 pt-2 md:grid-cols-12">
              <ProfileField label={t('settings.model.endpointAliasLabel')} className="md:col-span-4">
                <Input value={endpoint.name ?? ''} placeholder={t('settings.model.endpointAliasPlaceholder')} onChange={(e) => updateEndpoint(endpointIndex, { name: e.target.value })} />
              </ProfileField>
              <ProfileField label={t('settings.model.profileProviderLabel')} className="md:col-span-4">
                <ProviderPicker label={t('settings.model.profileProviderLabel')} providers={catalog.providers} value={endpoint.provider ?? ''} placeholder={t('settings.model.profileProviderPlaceholder')} onChange={(provider) => updateEndpoint(endpointIndex, { provider, base_url: baseURLAfterRoute(endpoint.base_url, provider, endpoint.protocol), session_key_mapping: endpoint.provider === provider ? endpoint.session_key_mapping : undefined })} />
              </ProfileField>
              <ProfileField label={t('settings.model.profileProtocolLabel')} className="md:col-span-4">
                <Select value={endpoint.protocol || PROVIDER_DEFAULT} onValueChange={(v) => { const protocol = v === PROVIDER_DEFAULT ? '' : v; updateEndpoint(endpointIndex, { protocol, base_url: baseURLAfterRoute(endpoint.base_url, endpoint.provider, protocol) }) }}>
                  <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent className="nova-panel border text-[var(--nova-text)]">
                    <SelectItem value={PROVIDER_DEFAULT}>{t('settings.model.profileProtocolProviderDefault')}</SelectItem>
                    {catalog.protocols.map((p) => <SelectItem key={p} value={p}>{PROTOCOL_LABEL_KEYS[p] ? t(PROTOCOL_LABEL_KEYS[p]) : p}</SelectItem>)}
                  </SelectContent>
                </Select>
              </ProfileField>
              <ProfileField label={t('common.baseUrl')} className="md:col-span-6">
                <Input value={endpoint.base_url ?? ''} placeholder={t('common.baseUrl')} onChange={(e) => updateEndpoint(endpointIndex, { base_url: e.target.value })} />
              </ProfileField>
              <ProfileField label={t('settings.model.profileKeyLabel')} className="md:col-span-6">
                <ApiKeyInput label={t('settings.model.profileKeyLabel')} value={endpoint.api_key ?? ''} placeholder={t('settings.model.profileKeyInheritPlaceholder')} onChange={(api_key) => updateEndpoint(endpointIndex, { api_key })} />
              </ProfileField>
              {endpoint.provider === MODEL_PROVIDER_OPENAI_COMPATIBLE && (
                <>
                  <ProfileField label={t('settings.model.sessionKeyMappingLabel')} className="md:col-span-4">
                    <Select value={endpoint.session_key_mapping?.location ?? PROVIDER_DEFAULT} onValueChange={(loc) => updateEndpoint(endpointIndex, {
                      session_key_mapping: loc === 'none' ? { location: 'none' } : loc === 'header' ? { location: 'header', name: 'X-Session-Id' } : loc === 'body' ? { location: 'body', name: 'session_id' } : undefined,
                    })}>
                      <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
                      <SelectContent className="nova-panel border text-[var(--nova-text)]">
                        <SelectItem value={PROVIDER_DEFAULT}>{t('settings.model.sessionKeyMappingProviderDefault')}</SelectItem>
                        <SelectItem value="none">{t('settings.model.sessionKeyMappingDisabled')}</SelectItem>
                        <SelectItem value="header">{t('settings.model.sessionKeyMappingHeader')}</SelectItem>
                        <SelectItem value="body">{t('settings.model.sessionKeyMappingBody')}</SelectItem>
                      </SelectContent>
                    </Select>
                  </ProfileField>
                  {(endpoint.session_key_mapping?.location === 'header' || endpoint.session_key_mapping?.location === 'body') && (
                    <ProfileField label={t('settings.model.sessionKeyFieldLabel')} className="md:col-span-4">
                      <Input value={endpoint.session_key_mapping.name ?? ''} placeholder={endpoint.session_key_mapping.location === 'header' ? 'X-Session-Id' : 'session_id'} onChange={(e) => updateEndpoint(endpointIndex, { session_key_mapping: { ...endpoint.session_key_mapping!, name: e.target.value } })} />
                    </ProfileField>
                  )}
                  <div className="text-[11px] leading-5 text-[var(--nova-text-faint)] md:col-span-12">{t('settings.model.sessionKeyMappingHint')}</div>
                </>
              )}
            </div>
            <EndpointModelsSection
              heading={t('settings.model.endpointModels', { count: endpointProfiles.length })}
              emptyText={t('settings.model.endpointModelsEmpty')}
              hasItems={endpointProfiles.length > 0}
              actions={
                <div className="flex flex-wrap gap-2">
                  <ModelDiscoveryPicker endpoint={endpoint} defaultProtocol={defaultProtocol} existingModels={endpointProfiles.map(({ profile }) => profile.model ?? '')} onAdd={(models) => addModels(endpoint, models)} />
                  <Button type="button" variant="outline" size="sm" onClick={() => onProfilesChange([...profiles, { endpoint_id: endpointID, context_window_tokens: DEFAULT_CONTEXT_WINDOW }])}>
                    <Plus data-icon="inline-start" />{t('settings.model.addProfileManual')}
                  </Button>
                </div>
              }
            >
              {endpointProfiles.map(({ profile, index }, childIndex) => {
                const title = modelProfileLabel(profile) || t('settings.model.profileUntitled')
                return (
                  <SettingsDisclosureCard
                    key={profileKeys[index]} level="model"
                    badge={modelProfileID(profile) === selectedDefaultID ? t('settings.model.defaultProfileName') : t('settings.model.profileName', { index: childIndex + 1 })}
                    title={title} subtitle={profileSummary(profile.model?.trim() ?? '', modelEndpointLabel(endpoint), title, t('settings.model.profileModelMissing'))}
                    defaultOpen={!profile.model?.trim()} revealRequest={profile === searchProfile ? fieldRequest : undefined}
                    actions={
                      <div className="flex items-center gap-3 pl-2">
                        <Switch checked={profile.enabled !== false} onCheckedChange={(enabled) => updateProfile(index, { enabled })} aria-label={t('settings.model.profileEnabled', { name: title })} title={t('settings.model.profileEnabled', { name: title })} />
                        <Button type="button" variant="ghost" size="icon-sm" onClick={() => removeProfile(index)} aria-label={t('settings.model.deleteProfile')}><Trash2 /></Button>
                      </div>
                    }
                  >
                    <div className="px-2.5 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t('settings.model.profileSettings')}</div>
                    <div className="grid gap-2 p-2.5 pt-2 md:grid-cols-12">
                      <ProfileField label={t('settings.model.profileModelLabel')} className="md:col-span-8">
                        <ModelDiscoveryInput endpoint={endpoint} profile={profile} defaultProtocol={defaultProtocol} value={profile.model ?? ''} placeholder={t('settings.model.profileModelPlaceholder')} onChange={(model) => updateProfileModel(index, model)} />
                      </ProfileField>
                      <ProfileField label={t('settings.model.profileAliasLabel')} className="md:col-span-4">
                        <Input value={profile.name ?? ''} placeholder={t('settings.model.profileAliasPlaceholder')} onChange={(e) => updateProfile(index, { name: e.target.value })} />
                      </ProfileField>
                      <ProfileField label={t('settings.model.profileTemperatureLabel')} className="md:col-span-3">
                        <Input type="number" step={0.01} min={0} max={1} value={profile.temperature ?? ''} placeholder="0-1" onChange={(e) => updateProfile(index, { temperature: e.target.value === '' ? null : Number(e.target.value) })} className="max-w-24" />
                      </ProfileField>
                      <ProfileField label={t('settings.model.maxTokens')} className="md:col-span-3">
                        <Input type="number" min={1} step={1024} value={profile.max_tokens ?? ''} placeholder={t('settings.model.maxTokensPlaceholder')} onChange={(e) => updateProfile(index, { max_tokens: e.target.value === '' ? null : Math.trunc(Number(e.target.value)) })} />
                      </ProfileField>
                      <ProfileField label={t('settings.model.contextWindow')} className="md:col-span-6">
                        <ContextWindowInput value={profile.context_window_tokens ?? DEFAULT_CONTEXT_WINDOW} onChange={(v) => updateProfile(index, { context_window_tokens: v })} />
                      </ProfileField>
                    </div>
                    <div className="border-t border-[var(--nova-border-soft)] px-2.5 py-2">
                      <ProfilePingButton
                        endpoint={endpoint} profile={profile} onPing={pingModelProfile}
                        actionLabel={t('settings.model.pingAction')} testingLabel={t('settings.model.pingTesting')} hintLabel={t('settings.model.pingHint')}
                        formatSuccess={(r) => t('settings.model.pingSuccess', { latency: r.latency_ms, provider: r.provider, protocol: r.protocol })}
                        formatError={(error) => t('settings.model.pingFailure', { error })}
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

function ProviderPicker({ label, providers, value, placeholder, onChange }: { label: string; providers: ModelProviderPreset[]; value: string; placeholder: string; onChange: (v: string) => void }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const normalized = value.trim()
  const customLabel = t('settings.model.providerCustom')
  const selected = providers.find((p) => p.id === normalized)
  const custom = providers.find((p) => p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE)
  const options = [
    ...(custom ? [custom] : []),
    ...(normalized && !selected ? [{ id: normalized, name: normalized, default_protocol: '', endpoints: {} }] : []),
    ...providers.filter((p) => p.id !== MODEL_PROVIDER_OPENAI_COMPATIBLE),
  ]
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button type="button" variant="outline" size="sm" role="combobox" aria-label={label} aria-expanded={open} className="nova-field w-full min-w-0 justify-between px-2.5 text-xs font-normal text-[var(--nova-text)]">
          <span className="min-w-0 flex-1 truncate text-left">{normalized === MODEL_PROVIDER_OPENAI_COMPATIBLE ? customLabel : selected?.name || normalized || placeholder}</span>
          <ChevronDown className={cn('size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform', open && 'rotate-180')} />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" sideOffset={4} collisionPadding={8} className="nova-panel w-[var(--radix-popover-trigger-width)] max-w-[calc(100vw-1rem)] gap-0 border p-1 text-[var(--nova-text)]">
        <div role="listbox" aria-label={label} className="max-h-64 overflow-y-auto overscroll-contain [scrollbar-gutter:stable]">
          {options.map((p) => (
            <Fragment key={p.id}>
              <button type="button" role="option" aria-selected={p.id === normalized} className={cn('flex h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-xs', p.id === normalized ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')} onClick={() => { setOpen(false); onChange(p.id) }}>
                <span className="min-w-0 flex-1 truncate">{p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE ? customLabel : p.name}</span>
                {p.id === normalized && <Check className="size-3.5 shrink-0" />}
              </button>
              {p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE && options.length > 1 && <div role="separator" className="my-1 border-t border-[var(--nova-border)]" />}
            </Fragment>
          ))}
        </div>
      </PopoverContent>
    </Popover>
  )
}

function ContextWindowInput({ value, onChange }: { value: number; onChange: (value: number | null) => void }) {
  const { t } = useTranslation()
  const [customDraft, setCustomDraft] = useState<string | null>(null)
  const preset = customDraft === null && CONTEXT_PRESETS.includes(value) ? String(value) : 'custom'
  return (
    <div className="flex w-full min-w-0 flex-1 flex-col gap-2 sm:flex-row">
      <Select value={preset} onValueChange={(v) => { if (v === 'custom') setCustomDraft(String(value)); else { setCustomDraft(null); onChange(Number(v)) } }}>
        <SelectTrigger size="sm" className="w-full min-w-0 flex-1"><SelectValue /></SelectTrigger>
        <SelectContent className="nova-panel border text-[var(--nova-text)]"><SelectGroup>
          <SelectItem value="200000">{t('settings.model.contextWindow200k')}</SelectItem>
          <SelectItem value={String(DEFAULT_CONTEXT_WINDOW)}>{t('settings.model.contextWindow400k')}</SelectItem>
          <SelectItem value="1000000">{t('settings.model.contextWindow1m')}</SelectItem>
          <SelectItem value="custom">{t('settings.model.contextWindowCustom')}</SelectItem>
        </SelectGroup></SelectContent>
      </Select>
      {preset === 'custom' && (
        <Input
          type="number" min={MIN_CONTEXT_WINDOW} max={MAX_CONTEXT_WINDOW} step={1000}
          value={customDraft ?? String(value)} placeholder={t('settings.model.contextWindowPlaceholder')} className="sm:max-w-40"
          onBlur={() => {
            if (customDraft === null) return
            const trimmed = customDraft.trim()
            const num = Number(trimmed)
            const normalized = trimmed === '' ? '' : Number.isFinite(num) ? String(Math.min(Math.max(Math.trunc(num), MIN_CONTEXT_WINDOW), MAX_CONTEXT_WINDOW)) : trimmed
            setCustomDraft(normalized); onChange(normalized === '' ? null : Number(normalized))
          }}
          onChange={(e) => {
            setCustomDraft(e.target.value)
            const num = Number(e.target.value)
            if (e.target.value.trim() && Number.isFinite(num) && num >= MIN_CONTEXT_WINDOW && num <= MAX_CONTEXT_WINDOW) onChange(Math.trunc(num))
          }}
        />
      )}
    </div>
  )
}

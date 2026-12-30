import { Fragment, useEffect, useId, useMemo, useRef, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { Check, ChevronDown, CircleCheck, Loader2, PlugZap, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import { randomUUID } from '@/lib/uuid'
import { ComfyUIWorkflowBrowser } from './ComfyUIWorkflowBrowser'
import { decisionModelDiscoveryFilter, imageModelDiscoveryFilter, isBailianTokenPlanURL } from './bailian-model-discovery'
import { DecisionProfilePingButton } from './DecisionProfilePingButton'
import { ProviderModelDiscoveryInput } from './ProviderModelDiscoveryInput'
import { bailianSystemOneURL, DEFAULT_DECISION_MODEL } from './decision-template'
import { discoverModels, fetchModelCatalog, pingImageProfile, pingModelProfile } from './api'
import { DEFAULT_IMAGE_API_PROFILE_ID, IMAGE_API_PROTOCOLS, imageAPIEndpointDefaults, imageAPIEndpointID, imageAPIEndpointLabel, imageAPIEndpointsWithDefault, imageAPIProfileDefaults, imageAPIProfileID, imageAPIProfileLabel, imageAPIProfilesWithDefault, imageAPIProvider, newImageAPIEndpoint, newImageAPIProfile, type ImageAPIProvider } from './image-profiles'
import { DEFAULT_MODEL_PROFILE_ID, FALLBACK_MODEL_PROTOCOLS, MODEL_PROTOCOL_ANTHROPIC_MESSAGES, MODEL_PROTOCOL_CHAT_COMPLETIONS, MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI, MODEL_PROTOCOL_RESPONSES, MODEL_PROVIDER_OPENAI_COMPATIBLE, modelEndpointID, modelEndpointLabel, modelEndpointsWithDefault, modelProfileID, modelProfileLabel, modelProfilesWithDefault } from './model-profiles'
import { ApiKeyInput, FIELD_INHERIT_VALUE, ProfileField, SelectBox, SettingsDisclosureCard, useAbortableRequest, type SelectOption } from './settings-primitives'
import { DECISION_ENDPOINT_FIELD_KEYS, DECISION_PROFILE_FIELD_KEYS, IMAGE_ENDPOINT_FIELD_KEYS, MODEL_ENDPOINT_FIELD_KEYS, MODEL_PROFILE_FIELD_KEYS, type SettingsFieldRequest } from './settings-sections'
import type { DecisionEndpointSettings, DecisionProfileSettings, DecisionSettings, ImageAPIEndpointSettings, ImageAPIProfileSettings, ModelCatalog, ModelEndpointSettings, ModelInfo, ModelProfileSettings, ModelProviderPreset, Settings } from './types'

const DEFAULT_CTX = 400000, MIN_CTX = 1024, MAX_CTX = 2000000, CTX_PRESETS = [200000, DEFAULT_CTX, 1000000]
const PROVIDER_DEFAULT = '__provider_default__', NO_PROFILE = '__none__', EMPTY_CATALOG: ModelCatalog = { providers: [], protocols: FALLBACK_MODEL_PROTOCOLS }
const PROTOCOL_KEYS: Record<string, string> = { [MODEL_PROTOCOL_CHAT_COMPLETIONS]: 'settings.model.profileProtocolChatCompletions', [MODEL_PROTOCOL_RESPONSES]: 'settings.model.profileProtocolResponses', [MODEL_PROTOCOL_ANTHROPIC_MESSAGES]: 'settings.model.profileProtocolAnthropicMessages', [MODEL_PROTOCOL_GOOGLE_GENERATIVE_AI]: 'settings.model.profileProtocolGoogleGenerativeAI' }
const IMAGE_PROVIDERS: ImageAPIProvider[] = ['openai', 'xai', 'comfyui', 'volcengine', 'google', 'bailian', 'custom']
const BAILIAN_IMAGE_PROTOCOLS = ['bailian-openai-images', 'bailian-multimodal-images'] as const
const IMAGE_PROTOCOL_OPTS: Record<string, { aspect?: string[]; resolution?: string[]; quality?: string[]; size?: boolean; format?: boolean }> = {
  'xai-images': { aspect: ['1:1', '16:9', '9:16', '4:3', '3:4', '3:2', '2:3', '2:1', '1:2', '19.5:9', '9:19.5', '20:9', '9:20'], resolution: ['1k', '2k'], quality: ['medium', 'low'] },
  'gemini-images': { aspect: ['1:1', '1:4', '1:8', '2:3', '3:2', '3:4', '4:1', '4:3', '4:5', '5:4', '8:1', '9:16', '16:9', '21:9'], resolution: ['512', '1K', '2K', '4K'] },
  'ark-images': { resolution: ['1K', '2K', '4K'], format: true }, 'openai-images': { quality: ['auto', 'high', 'medium', 'low', 'standard', 'hd'], size: true, format: true }, 'comfyui-workflow': { size: true },
  'bailian-openai-images': { size: true }, 'bailian-multimodal-images': { size: true },
}
const normalizeURL = (v?: string) => v?.trim().toLowerCase().replace(/\/+$/, '') ?? ''
const uniqueID = (base: string, values: string[]) => {
  const norm = base.trim() || 'item', used = new Set(values.filter(Boolean))
  if (!used.has(norm)) return norm
  for (let n = 2; ; n += 1) if (!used.has(`${norm}-${n}`)) return `${norm}-${n}`
}
const profileSummary = (identity: string, conn: string, title: string, missing: string) =>
  [!identity ? missing : identity !== title ? identity : '', conn && conn !== title && conn !== identity ? conn : ''].filter(Boolean).join(' · ') || identity || missing
const editorList = <T,>(local: T[], inherited: T[], getID: (i: T) => string, useLocal: boolean, fromDraft: () => T[], mapInherited?: (i: T) => T): T[] => {
  if (useLocal) return fromDraft()
  const ids = new Set(local.map(getID).filter(Boolean)), kept = inherited.filter(i => !ids.has(getID(i)))
  return [...(mapInherited ? kept.map(mapInherited) : kept), ...local]
}

interface LayeredEditorProps { draft: Settings; effective: Settings; inherited: Settings; fieldRequest?: SettingsFieldRequest; setDraft: Dispatch<SetStateAction<Settings>> }
interface CardSpec { title: string; subtitle?: string; route?: string; badge?: string; isDefault?: boolean; defaultOpen: boolean; reveal?: SettingsFieldRequest; enabled?: boolean; onToggle?: (v: boolean) => void; deleteLabel?: string; onDelete: () => void; showSettingsHeading?: boolean; fieldsClassName?: string; fields: ReactNode; modelsActions?: ReactNode; footer?: ReactNode }

const ProfileInput = ({ label, className, value, placeholder, onChange }: { label: string; className: string; value?: string; placeholder?: string; onChange: (v: string) => void }) =>
  <ProfileField label={label} className={className}><Input value={value ?? ''} placeholder={placeholder} onChange={e => onChange(e.target.value)} /></ProfileField>
const ProfileSelect = ({ label, className, value, options, onChange }: { label: string; className: string; value: string; options: readonly SelectOption[]; onChange: (v: string) => void }) =>
  <ProfileField label={label} className={className}><SelectBox value={value} options={options} onValueChange={onChange} /></ProfileField>
const OptionRow = ({ selected, disabled, compact, onClick, children }: { selected: boolean; disabled?: boolean; compact?: boolean; onClick: () => void; children: ReactNode }) => (
  <button type="button" role="option" aria-selected={selected} disabled={disabled} onClick={onClick}
    className={cn('flex w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-xs', compact ? 'h-8' : 'min-h-8 py-1.5',
      selected ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]', disabled && 'opacity-60')}>{children}</button>
)
const CardActions = ({ enabled, onToggle, toggleLabel, deleteDisabled, deleteTitle, deleteLabel, onDelete }: {
  enabled?: boolean; onToggle?: (v: boolean) => void; toggleLabel?: string; deleteDisabled?: boolean; deleteTitle?: string; deleteLabel: string; onDelete: () => void
}) => (
  <div className={onToggle ? 'flex items-center gap-3 pl-2' : undefined}>
    {onToggle && <Switch checked={enabled !== false} onCheckedChange={onToggle} aria-label={toggleLabel} title={toggleLabel} />}
    <Button type="button" variant="ghost" size="icon-sm" disabled={deleteDisabled} title={deleteTitle} aria-label={deleteLabel} onClick={onDelete}><Trash2 /></Button>
  </div>
)

function useProfileCrud<E, P extends { id?: string; model?: string }>(
  prefix: string, fallbackBase: string, endpoints: E[], profiles: P[], selectedDefaultID: string, getProfileID: (p: P) => string,
  onEndpoints: (e: E[]) => void, onProfiles: (p: P[]) => void, onDefault: (id: string) => void, nextDefault: (i: number, id: string) => string,
) {
  const keysRef = useRef<string[]>([])
  const profileKeys = useMemo(() => {
    if (keysRef.current.length > profiles.length) keysRef.current.length = profiles.length
    while (keysRef.current.length < profiles.length) keysRef.current.push(`${prefix}-${Date.now()}-${keysRef.current.length}`)
    return keysRef.current
  }, [profiles.length, prefix])
  const updateEndpoint = (i: number, patch: Partial<E>) => onEndpoints(endpoints.map((x, idx) => idx === i ? { ...x, ...patch } : x))
  const updateProfile = (i: number, patch: Partial<P>) => onProfiles(profiles.map((x, idx) => idx === i ? { ...x, ...patch } : x))
  const uniqueProfileID = (base: string, skip: number, list: P[] = profiles) => uniqueID(base.trim() || fallbackBase, list.flatMap((p, i) => i === skip ? [] : [getProfileID(p)]))
  const syncProfileModel = (i: number, model: string, selectIfEmpty = false) => {
    const p = profiles[i], prevID = getProfileID(p), sync = !prevID || prevID === (p.model?.trim() ?? ''), nextID = sync ? uniqueProfileID(model, i) : p.id
    updateProfile(i, { id: nextID, model } as Partial<P>)
    if (nextID && selectIfEmpty) onDefault(nextID)
    else if (sync && prevID && selectedDefaultID === prevID && nextID !== prevID) onDefault(nextID || '')
  }
  const removeProfile = (i: number) => {
    const removedID = getProfileID(profiles[i])
    if (removedID && selectedDefaultID === removedID) onDefault(nextDefault(i, removedID))
    keysRef.current.splice(i, 1); onProfiles(profiles.filter((_, idx) => idx !== i))
  }
  return { profileKeys, updateEndpoint, updateProfile, uniqueProfileID, syncProfileModel, removeProfile }
}

/** Shared 2-level Connection -> Models disclosure editor reused by Model, Image, and Decision settings. */
function LayeredEndpointList<TEndpoint, TProfile>({
  i18nPrefix = 'settings.model', shell, endpoints, profiles, endpointKey, profileKey, belongsTo, getEndpointCard, getProfileCard, emptyNotice, addEndpointClassName, onAddEndpoint,
}: {
  i18nPrefix?: 'settings.model' | 'settings.imageApi'
  shell?: { heading: string; defaultValue: string; effectiveDefaultLabel: string; options: Array<{ id: string; label: string; disabled?: boolean; disabledLabel?: string }>; onDefaultChange: (id: string) => void }
  endpoints: TEndpoint[]; profiles: TProfile[]; endpointKey: (ep: TEndpoint, i: number) => string; profileKey: (p: TProfile, i: number) => string; belongsTo: (ep: TEndpoint, p: TProfile) => boolean
  getEndpointCard: (ep: TEndpoint, epIndex: number, children: Array<{ profile: TProfile; index: number }>) => CardSpec
  getProfileCard: (ep: TEndpoint, epIndex: number, profile: TProfile, index: number, childIndex: number) => CardSpec
  emptyNotice?: string; addEndpointClassName?: string; onAddEndpoint: () => void
}) {
  const { t } = useTranslation(), pfx = i18nPrefix
  const list = (
    <>
      {emptyNotice && <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-3 text-xs text-[var(--nova-text-faint)]">{emptyNotice}</div>}
      {endpoints.map((ep, epIndex) => {
        const children = profiles.map((profile, index) => ({ profile, index })).filter(({ profile }) => belongsTo(ep, profile))
        const ec = getEndpointCard(ep, epIndex, children), epTitle = ec.title || t(`${pfx}.endpointUntitled`)
        return (
          <SettingsDisclosureCard key={endpointKey(ep, epIndex)} level="connection" badge={t(`${pfx}.endpointName`, { index: epIndex + 1 })}
            title={epTitle} subtitle={t(`${pfx}.endpointSummary`, { route: ec.route, count: children.length })} defaultOpen={ec.defaultOpen} revealRequest={ec.reveal}
            actions={<CardActions enabled={ec.enabled} onToggle={ec.onToggle} toggleLabel={t(`${pfx}.endpointEnabled`, { name: epTitle })} deleteDisabled={children.length > 0} deleteTitle={t(children.length > 0 ? `${pfx}.endpointDeleteBlocked` : `${pfx}.deleteEndpoint`)} deleteLabel={t(`${pfx}.deleteEndpoint`)} onDelete={ec.onDelete} />}>
            {ec.showSettingsHeading && <div className="px-3 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t(`${pfx}.endpointSettings`)}</div>}
            <div className={ec.fieldsClassName ?? 'grid gap-2 p-3 pt-2 md:grid-cols-12'}>{ec.fields}</div>
            <div className="border-t border-[var(--nova-border)] p-2.5">
              <div className="mb-2 flex flex-wrap items-center justify-between gap-2"><span className="text-[11px] font-medium text-[var(--nova-text-muted)]">{t(`${pfx}.endpointModels`, { count: children.length })}</span>{ec.modelsActions}</div>
              <div className={cn('flex flex-col gap-1.5', children.length > 0 && 'ml-1 border-l border-[var(--nova-border)] pl-2.5')}>
                {children.length === 0 && <div className="rounded-md border border-dashed border-[var(--nova-border)] px-2.5 py-3 text-xs text-[var(--nova-text-faint)]">{t(`${pfx}.endpointModelsEmpty`)}</div>}
                {children.map(({ profile, index }, childIndex) => {
                  const pc = getProfileCard(ep, epIndex, profile, index, childIndex)
                  return (
                    <SettingsDisclosureCard key={profileKey(profile, index)} level="model" badge={pc.badge ?? (pc.isDefault ? t(`${pfx}.defaultProfileName`) : t(`${pfx}.profileName`, { index: childIndex + 1 }))}
                      title={pc.title} subtitle={pc.subtitle ?? ''} defaultOpen={pc.defaultOpen} revealRequest={pc.reveal}
                      actions={<CardActions enabled={pc.enabled} onToggle={pc.onToggle} toggleLabel={t(`${pfx}.profileEnabled`, { name: pc.title })} deleteLabel={pc.deleteLabel ?? t(`${pfx}.deleteProfile`)} onDelete={pc.onDelete} />}>
                      {pc.showSettingsHeading && <div className="px-2.5 pt-2.5 text-[11px] font-medium text-[var(--nova-text-muted)]">{t(`${pfx}.profileSettings`)}</div>}
                      <div className={pc.fieldsClassName ?? 'grid gap-2 p-2.5 pt-2 md:grid-cols-12'}>{pc.fields}</div>
                      {pc.footer && <div className="border-t border-[var(--nova-border-soft)] px-2.5 py-2">{pc.footer}</div>}
                    </SettingsDisclosureCard>
                  )
                })}
              </div>
            </div>
          </SettingsDisclosureCard>
        )
      })}
      <Button type="button" variant="outline" size="sm" className={addEndpointClassName} onClick={onAddEndpoint}><Plus data-icon="inline-start" />{t(`${pfx}.addEndpoint`)}</Button>
    </>
  )
  if (!shell) return list
  return (
    <div className="nova-settings-row rounded-md px-2 py-1.5">
      <div className="mb-1.5 text-[var(--nova-text-muted)]">{shell.heading}</div>
      <div className="mb-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t(`${pfx}.endpointRoutingHint`)}</div>
      <div className="flex flex-col gap-2">
        <ProfileSelect label={t(`${pfx}.defaultProfile`)} className="" value={shell.defaultValue || FIELD_INHERIT_VALUE} onChange={v => shell.onDefaultChange(v === FIELD_INHERIT_VALUE ? '' : v)}
          options={[{ value: FIELD_INHERIT_VALUE, label: t('common.defaultValue', { value: shell.effectiveDefaultLabel }) }, ...shell.options.map(o => ({ value: o.id, label: o.disabled && o.disabledLabel ? o.disabledLabel : o.label, disabled: o.disabled }))]} />
        {list}
      </div>
    </div>
  )
}

function ProfilePingButton<E, P, R>({ endpoint, profile, onPing, prefix, formatSuccess }: {
  endpoint: E; profile: P; onPing: (endpoint: E, profile: P, signal: AbortSignal) => Promise<R>; prefix: 'settings.model' | 'settings.imageApi'; formatSuccess: (r: R) => string
}) {
  const { t } = useTranslation(), [state, setState] = useState<{ status: 'idle' | 'loading' } | { status: 'success'; result: R } | { status: 'error'; message: string }>({ status: 'idle' })
  const req = useAbortableRequest(useMemo(() => JSON.stringify({ endpoint, profile }), [endpoint, profile]), () => setState({ status: 'idle' }))
  const ping = async () => {
    const c = req.start(); setState({ status: 'loading' })
    try { const result = await onPing(endpoint, profile, c.signal); if (req.clearIfCurrent(c)) setState({ status: 'success', result }) }
    catch (e) {
      if (!c.signal.aborted && req.clearIfCurrent(c)) {
        const message = e instanceof Error ? e.message : String(e)
        const key = message.match(/bailian\.error\.[A-Za-z]+/)?.[0]
        setState({ status: 'error', message: key ? t(key) : message })
      }
    }
  }
  return (
    <div className="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center">
      <Button type="button" variant="outline" size="sm" disabled={state.status === 'loading'} onClick={() => void ping()}>
        {state.status === 'loading' ? <Loader2 className="animate-spin" data-icon="inline-start" /> : <PlugZap data-icon="inline-start" />}{t(state.status === 'loading' ? `${prefix}.pingTesting` : `${prefix}.pingAction`)}
      </Button>
      <div className="min-w-0 text-[11px] leading-5 text-[var(--nova-text-faint)]" aria-live="polite">
        {state.status === 'idle' && t(`${prefix}.pingHint`)}
        {state.status === 'success' && <span className="inline-flex min-w-0 items-center gap-1 text-emerald-600 dark:text-emerald-400"><CircleCheck className="size-3.5 shrink-0" /><span className="truncate">{formatSuccess(state.result)}</span></span>}
        {state.status === 'error' && <InlineErrorNotice message={t(`${prefix}.pingFailure`, { error: state.message })} />}
      </div>
    </div>
  )
}

function DiscoveryPopover({ endpoint, profile, defaultProtocol, multi, selectedIds, disabledIds, trigger, onSelect, onReset, footer, contentClassName }: {
  endpoint: ModelEndpointSettings; profile: ModelProfileSettings; defaultProtocol?: string; multi?: boolean; selectedIds: Set<string>; disabledIds?: Set<string>
  trigger: (loading: boolean, available: boolean) => ReactNode; onSelect: (model: ModelInfo, close: () => void) => void; onReset?: () => void
  footer?: (models: ModelInfo[], close: () => void) => ReactNode; contentClassName: string
}) {
  const { t } = useTranslation(), [open, setOpen] = useState(false), [query, setQuery] = useState('')
  const [state, setState] = useState<{ status: 'idle' | 'loading' | 'success'; models: ModelInfo[] } | { status: 'error'; models: ModelInfo[]; message: string }>({ status: 'idle', models: [] })
  const protocol = endpoint.protocol?.trim() || defaultProtocol?.trim() || '', available = FALLBACK_MODEL_PROTOCOLS.includes(protocol) && Boolean(endpoint.provider?.trim())
  const fp = useMemo(() => JSON.stringify({ id: endpoint.id, provider: endpoint.provider, protocol, api_key: endpoint.api_key, base_url: endpoint.base_url, headers: endpoint.headers, protocol_options: endpoint.protocol_options }),
    [endpoint.api_key, endpoint.base_url, endpoint.headers, endpoint.id, endpoint.protocol_options, endpoint.provider, protocol])
  const req = useAbortableRequest(fp, () => { setState({ status: 'idle', models: [] }); setOpen(false); setQuery(''); onReset?.() })
  const load = async () => {
    const c = req.start(); setState(cur => ({ status: 'loading', models: cur.models }))
    try { const res = await discoverModels(endpoint, profile, c.signal); if (req.clearIfCurrent(c)) setState({ status: 'success', models: res.models ?? [] }) }
    catch (e) { if (!c.signal.aborted && req.clearIfCurrent(c)) setState(cur => ({ status: 'error', models: cur.models, message: e instanceof Error ? e.message : String(e) })) }
  }
  const q = query.trim().toLocaleLowerCase(), visible = multi && q ? state.models.filter(m => `${m.display_name ?? ''}\n${m.id}\n${m.owned_by ?? ''}`.toLocaleLowerCase().includes(q)) : state.models
  const close = () => setOpen(false), loading = state.status === 'loading'
  const refreshBtn = <Button type="button" variant={multi ? 'outline' : 'ghost'} size={multi ? 'icon-sm' : 'icon-xs'} disabled={loading} aria-label={t('settings.model.discoveryRefresh')} onClick={() => void load()}><RefreshCw className={cn(loading && 'animate-spin')} /></Button>

  return (
    <Popover open={open} onOpenChange={next => { setOpen(next); if (next && state.status === 'idle') void load() }}>
      <PopoverTrigger asChild>{trigger(loading, available)}</PopoverTrigger>
      <PopoverContent align="end" sideOffset={4} collisionPadding={8} className={cn('nova-panel border text-[var(--nova-text)]', contentClassName)}>
        {multi ? <div className="flex items-center gap-2"><Input value={query} onChange={e => setQuery(e.target.value)} placeholder={t('settings.model.discoverySearchPlaceholder')} aria-label={t('settings.model.discoverySearchPlaceholder')} className="min-w-0 flex-1" />{refreshBtn}</div>
          : <div className="flex items-center justify-between gap-2 px-2 py-1 text-[11px] text-[var(--nova-text-faint)]"><span>{t('settings.model.discoveryHint')}</span>{refreshBtn}</div>}
        {state.models.length === 0 && state.status !== 'idle' && (state.status === 'error'
          ? <div className="px-2 py-2 text-xs leading-5 text-red-600 dark:text-red-400" role="alert">{t('settings.model.discoveryFailure', { error: state.message })}</div>
          : <div className="px-2 py-3 text-xs text-[var(--nova-text-faint)]">{t(loading ? 'settings.model.discoveryLoading' : 'settings.model.discoveryEmpty')}</div>)}
        {state.models.length > 0 && (
          <div role="listbox" aria-multiselectable={multi || undefined} aria-label={t('settings.model.discoveryList')} className={cn('overflow-y-auto overscroll-contain [scrollbar-gutter:stable]', multi ? 'max-h-72' : 'max-h-64')}>
            {visible.map(m => {
              const disabled = Boolean(disabledIds?.has(m.id)), checked = selectedIds.has(m.id) || disabled
              return (
                <OptionRow key={m.id} selected={checked} disabled={disabled} onClick={() => onSelect(m, close)}>
                  <span className="min-w-0 flex-1"><span className="block truncate" title={m.display_name || m.id}>{m.display_name || m.id}</span>{m.display_name && <span className="block truncate font-mono text-[10px] text-[var(--nova-text-faint)]">{m.id}</span>}</span>
                  {!m.display_name && m.owned_by && !multi && <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{m.owned_by}</span>}
                  {disabled ? <span className="shrink-0 text-[10px] text-[var(--nova-text-faint)]">{t('settings.model.discoveryAdded')}</span> : checked && <Check className="size-3.5 shrink-0" />}
                </OptionRow>
              )
            })}
          </div>
        )}
        {footer?.(state.models, close)}
      </PopoverContent>
    </Popover>
  )
}

export function ModelDiscoveryPicker({ endpoint, defaultProtocol, existingModels, onAdd }: { endpoint: ModelEndpointSettings; defaultProtocol?: string; existingModels: string[]; onAdd: (models: ModelInfo[]) => void }) {
  const { t } = useTranslation(), [selected, setSelected] = useState<Set<string>>(() => new Set())
  const existing = useMemo(() => new Set(existingModels.map(m => m.trim()).filter(Boolean)), [existingModels])
  return (
    <DiscoveryPopover endpoint={endpoint} profile={{ endpoint_id: endpoint.id }} defaultProtocol={defaultProtocol} multi selectedIds={selected} disabledIds={existing}
      contentClassName="w-[min(32rem,calc(100vw-1rem))] gap-2 p-2" onReset={() => setSelected(new Set())}
      onSelect={m => setSelected(cur => { const next = new Set(cur); if (next.has(m.id)) next.delete(m.id); else next.add(m.id); return next })}
      trigger={(loading, avail) => <Button type="button" variant="outline" size="sm" disabled={!avail}>{loading ? <Loader2 className="animate-spin" data-icon="inline-start" /> : <ChevronDown data-icon="inline-start" />}{t(avail ? 'settings.model.discoveryAddModels' : 'settings.model.discoveryUnsupported')}</Button>}
      footer={(models, close) => { const picked = models.filter(m => selected.has(m.id) && !existing.has(m.id)); return <Button type="button" size="sm" disabled={picked.length === 0} onClick={() => { onAdd(picked); setSelected(new Set()); close() }}><Plus data-icon="inline-start" />{t('settings.model.discoveryAddSelected', { count: picked.length })}</Button> }} />
  )
}

export function ModelProfilesEditor({ draft, effective, inherited, fieldRequest, setDraft }: LayeredEditorProps) {
  const { t } = useTranslation(), [catalog, setCatalog] = useState<ModelCatalog>(EMPTY_CATALOG)
  useEffect(() => { const r = new AbortController(); void fetchModelCatalog(r.signal).then(n => setCatalog({ providers: n.providers ?? [], protocols: n.protocols?.length ? n.protocols : FALLBACK_MODEL_PROTOCOLS }), () => undefined); return () => r.abort() }, [])

  const effEps = modelEndpointsWithDefault(effective), effProfs = modelProfilesWithDefault(effective), localEps = draft.model_endpoints ?? [], localProfs = draft.model_profiles ?? []
  const hasBase = Boolean(draft.agent_models?.default?.profile_id?.trim() || draft.openai_api_key || draft.openai_base_url)
  const endpoints = editorList(localEps, effEps, modelEndpointID, localEps.some(e => modelEndpointID(e) === 'default') || hasBase, () => modelEndpointsWithDefault(draft), e => ({ ...e, api_key: '' }))
  const profiles = editorList(localProfs, effProfs, modelProfileID, localProfs.some(p => modelProfileID(p) === DEFAULT_MODEL_PROFILE_ID) || hasBase || Boolean(draft.openai_model || draft.openai_context_window_tokens), () => [...modelProfilesWithDefault(draft), ...localProfs.filter(p => !modelProfileID(p))])
  const defaultProfileID = draft.agent_models?.default?.profile_id ?? '', effDefaultID = inherited.agent_models?.default?.profile_id || DEFAULT_MODEL_PROFILE_ID
  const onDefault = (profile_id: string) => setDraft(d => ({ ...d, agent_models: { ...d.agent_models, default: { ...d.agent_models?.default, profile_id } } }))
  const onEndpoints = (model_endpoints: ModelEndpointSettings[]) => setDraft(d => ({ ...d, openai_api_key: '', openai_base_url: '', model_endpoints }))
  const onProfiles = (model_profiles: ModelProfileSettings[]) => setDraft(d => ({ ...d, openai_api_key: '', openai_base_url: '', openai_model: '', openai_context_window_tokens: null, model_profiles }))

  const conns = new Map([...effEps, ...endpoints].map(e => [modelEndpointID(e), e]))
  const profileOptions = Array.from(new Map([...effProfs, ...profiles].flatMap(p => {
    const id = modelProfileID(p); if (!id) return []
    const label = modelProfileLabel(p) || id
    return [[id, { id, label, disabled: p.enabled === false || conns.get(p.endpoint_id?.trim() || '')?.enabled === false, disabledLabel: t('settings.model.disabledOption', { name: label }) }]] as const
  })).values()), selectedDefaultID = defaultProfileID || effDefaultID || DEFAULT_MODEL_PROFILE_ID
  const { profileKeys, updateEndpoint, updateProfile, uniqueProfileID, syncProfileModel, removeProfile } = useProfileCrud(
    'model-profile', 'model', endpoints, profiles, selectedDefaultID, modelProfileID, onEndpoints, onProfiles, onDefault, (_, id) => profileOptions.find(o => !o.disabled && o.id !== id)?.id || '')

  const fk = fieldRequest?.fieldKey || '', profileSearch = MODEL_PROFILE_FIELD_KEYS.includes(fk)
  const searchProfile = profileSearch ? profiles.find(p => endpoints.some(e => modelEndpointID(e) === p.endpoint_id?.trim())) : undefined
  const searchEpIdx = endpoints.findIndex(e => profileSearch ? modelEndpointID(e) === searchProfile?.endpoint_id?.trim()
    : MODEL_ENDPOINT_FIELD_KEYS.includes(fk) && (fk !== 'settings.model.sessionKeyMappingLabel' && fk !== 'settings.model.sessionKeyFieldLabel'
      || (e.provider === MODEL_PROVIDER_OPENAI_COMPATIBLE && (fk !== 'settings.model.sessionKeyFieldLabel' || e.session_key_mapping?.location === 'header' || e.session_key_mapping?.location === 'body'))))
  const baseURLAfterRoute = (cur: string | undefined, providerID?: string, protocolID?: string) => {
    const current = cur?.trim() ?? '', known = new Set(catalog.providers.flatMap(p => Object.values(p.endpoints).map(ep => normalizeURL(ep.base_url)).filter(Boolean)))
    if (current && !known.has(normalizeURL(current))) return current
    const prov = catalog.providers.find(c => c.id === providerID?.trim()), proto = protocolID?.trim() || prov?.default_protocol
    return (proto && prov?.endpoints[proto]?.base_url?.trim()) || ''
  }
  const addModels = (ep: ModelEndpointSettings, models: ModelInfo[]) => {
    const next = [...profiles]
    for (const m of models) next.push({ id: uniqueProfileID(m.id, -1, next), name: m.display_name && m.display_name !== m.id ? m.display_name : undefined, endpoint_id: modelEndpointID(ep), model: m.id, context_window_tokens: DEFAULT_CTX })
    onProfiles(next); if (profileOptions.length === 0 && models.length > 0) onDefault(modelProfileID(next[profiles.length]))
  }

  return (
    <LayeredEndpointList i18nPrefix="settings.model"
      shell={{ heading: t('settings.model.modelProfiles'), defaultValue: defaultProfileID, effectiveDefaultLabel: profileOptions.find(p => p.id === effDefaultID)?.label || t('settings.model.noDefaultProfile'), options: profileOptions, onDefaultChange: onDefault }}
      endpoints={endpoints} profiles={profiles} endpointKey={(e, i) => modelEndpointID(e) || `endpoint-${i}`} profileKey={(_, i) => profileKeys[i]} belongsTo={(e, p) => p.endpoint_id?.trim() === modelEndpointID(e)}
      emptyNotice={endpoints.length === 0 ? (effEps.length > 0 ? t('settings.model.endpointInherited', { count: effEps.length }) : t('settings.model.endpointEmpty')) : undefined}
      onAddEndpoint={() => onEndpoints([...endpoints, { id: uniqueID('endpoint', endpoints.map(modelEndpointID)), name: '', provider: '', protocol: MODEL_PROTOCOL_CHAT_COMPLETIONS }])}
      getEndpointCard={(ep, i, children) => {
        const epID = modelEndpointID(ep), defaultProto = catalog.providers.find(p => p.id === ep.provider)?.default_protocol
        return {
          title: modelEndpointLabel(ep), route: ep.base_url?.trim() || ep.provider?.trim() || t('settings.model.endpointRouteMissing'),
          defaultOpen: !(ep.provider?.trim() && ep.base_url?.trim() && children.length > 0), reveal: i === searchEpIdx ? fieldRequest : undefined,
          enabled: ep.enabled, onToggle: enabled => updateEndpoint(i, { enabled }), onDelete: () => onEndpoints(endpoints.filter((_, idx) => idx !== i)), showSettingsHeading: true,
          modelsActions: <div className="flex flex-wrap gap-2"><ModelDiscoveryPicker endpoint={ep} defaultProtocol={defaultProto} existingModels={children.map(({ profile }) => profile.model ?? '')} onAdd={m => addModels(ep, m)} /><Button type="button" variant="outline" size="sm" onClick={() => onProfiles([...profiles, { endpoint_id: epID, context_window_tokens: DEFAULT_CTX }])}><Plus data-icon="inline-start" />{t('settings.model.addProfileManual')}</Button></div>,
          fields: (
            <>
              <ProfileInput label={t('settings.model.endpointAliasLabel')} className="md:col-span-4" value={ep.name} placeholder={t('settings.model.endpointAliasPlaceholder')} onChange={name => updateEndpoint(i, { name })} />
              <ProfileField label={t('settings.model.profileProviderLabel')} className="md:col-span-4"><ProviderPicker label={t('settings.model.profileProviderLabel')} providers={catalog.providers} value={ep.provider ?? ''} placeholder={t('settings.model.profileProviderPlaceholder')} onChange={provider => updateEndpoint(i, { provider, base_url: baseURLAfterRoute(ep.base_url, provider, ep.protocol), session_key_mapping: ep.provider === provider ? ep.session_key_mapping : undefined })} /></ProfileField>
              <ProfileSelect label={t('settings.model.profileProtocolLabel')} className="md:col-span-4" value={ep.protocol || PROVIDER_DEFAULT} options={[{ value: PROVIDER_DEFAULT, label: t('settings.model.profileProtocolProviderDefault') }, ...catalog.protocols.map(p => ({ value: p, label: PROTOCOL_KEYS[p] ? t(PROTOCOL_KEYS[p]) : p }))]} onChange={v => { const protocol = v === PROVIDER_DEFAULT ? '' : v; updateEndpoint(i, { protocol, base_url: baseURLAfterRoute(ep.base_url, ep.provider, protocol) }) }} />
              <ProfileInput label={t('common.baseUrl')} className="md:col-span-6" value={ep.base_url} placeholder={t('common.baseUrl')} onChange={base_url => updateEndpoint(i, { base_url })} />
              <ProfileField label={t('settings.model.profileKeyLabel')} className="md:col-span-6"><ApiKeyInput label={t('settings.model.profileKeyLabel')} value={ep.api_key ?? ''} placeholder={t('settings.model.profileKeyInheritPlaceholder')} onChange={api_key => updateEndpoint(i, { api_key })} /></ProfileField>
              {ep.provider === MODEL_PROVIDER_OPENAI_COMPATIBLE && (
                <>
                  <ProfileSelect label={t('settings.model.sessionKeyMappingLabel')} className="md:col-span-4" value={ep.session_key_mapping?.location ?? PROVIDER_DEFAULT}
                    options={[{ value: PROVIDER_DEFAULT, label: t('settings.model.sessionKeyMappingProviderDefault') }, { value: 'none', label: t('settings.model.sessionKeyMappingDisabled') }, { value: 'header', label: t('settings.model.sessionKeyMappingHeader') }, { value: 'body', label: t('settings.model.sessionKeyMappingBody') }]}
                    onChange={loc => updateEndpoint(i, { session_key_mapping: loc === 'none' ? { location: 'none' } : loc === 'header' ? { location: 'header', name: 'X-Session-Id' } : loc === 'body' ? { location: 'body', name: 'session_id' } : undefined })} />
                  {(ep.session_key_mapping?.location === 'header' || ep.session_key_mapping?.location === 'body') && <ProfileInput label={t('settings.model.sessionKeyFieldLabel')} className="md:col-span-4" value={ep.session_key_mapping.name} placeholder={ep.session_key_mapping.location === 'header' ? 'X-Session-Id' : 'session_id'} onChange={name => updateEndpoint(i, { session_key_mapping: { ...ep.session_key_mapping!, name } })} />}
                  <div className="text-[11px] leading-5 text-[var(--nova-text-faint)] md:col-span-12">{t('settings.model.sessionKeyMappingHint')}</div>
                </>
              )}
            </>
          ),
        }
      }}
      getProfileCard={(ep, _, p, index) => {
        const title = modelProfileLabel(p) || t('settings.model.profileUntitled'), defaultProto = catalog.providers.find(pr => pr.id === ep.provider)?.default_protocol, onModel = (m: string) => syncProfileModel(index, m, profileOptions.length === 0)
        return {
          isDefault: modelProfileID(p) === selectedDefaultID, title, subtitle: profileSummary(p.model?.trim() ?? '', modelEndpointLabel(ep), title, t('settings.model.profileModelMissing')),
          defaultOpen: !p.model?.trim(), reveal: p === searchProfile ? fieldRequest : undefined, enabled: p.enabled, onToggle: enabled => updateProfile(index, { enabled }), onDelete: () => removeProfile(index), showSettingsHeading: true,
          fields: (
            <>
              <ProfileField label={t('settings.model.profileModelLabel')} className="md:col-span-8">
                <div className="flex min-w-0 gap-1">
                  <Input value={p.model ?? ''} placeholder={t('settings.model.profileModelPlaceholder')} onChange={e => onModel(e.target.value)} className="min-w-0 flex-1" />
                  <DiscoveryPopover endpoint={ep} profile={p} defaultProtocol={defaultProto} selectedIds={new Set([(p.model ?? '').trim()])} contentClassName="w-[min(24rem,calc(100vw-1rem))] gap-1 p-1"
                    onSelect={(m, close) => { onModel(m.id); close() }}
                    trigger={(loading, avail) => { const label = t(avail ? 'settings.model.discoveryAction' : 'settings.model.discoveryUnsupported'); return <Button type="button" variant="outline" size="icon-sm" disabled={!avail} aria-label={label} title={label} className="shrink-0">{loading ? <Loader2 className="animate-spin" /> : <ChevronDown />}</Button> }} />
                </div>
              </ProfileField>
              <ProfileInput label={t('settings.model.profileAliasLabel')} className="md:col-span-4" value={p.name} placeholder={t('settings.model.profileAliasPlaceholder')} onChange={name => updateProfile(index, { name })} />
              <ProfileField label={t('settings.model.profileTemperatureLabel')} className="md:col-span-3"><Input type="number" step={0.01} min={0} max={1} value={p.temperature ?? ''} placeholder="0-1" onChange={e => updateProfile(index, { temperature: e.target.value === '' ? null : Number(e.target.value) })} className="max-w-24" /></ProfileField>
              <ProfileField label={t('settings.model.maxTokens')} className="md:col-span-3"><Input type="number" min={1} step={1024} value={p.max_tokens ?? ''} placeholder={t('settings.model.maxTokensPlaceholder')} onChange={e => updateProfile(index, { max_tokens: e.target.value === '' ? null : Math.trunc(Number(e.target.value)) })} /></ProfileField>
              <ProfileField label={t('settings.model.contextWindow')} className="md:col-span-6"><ContextWindowInput value={p.context_window_tokens ?? DEFAULT_CTX} onChange={v => updateProfile(index, { context_window_tokens: v })} /></ProfileField>
            </>
          ),
          footer: <ProfilePingButton endpoint={ep} profile={p} onPing={pingModelProfile} prefix="settings.model" formatSuccess={r => t('settings.model.pingSuccess', { latency: r.latency_ms, provider: r.provider, protocol: r.protocol })} />,
        }
      }} />
  )
}

function ProviderPicker({ label, providers, value, placeholder, onChange }: { label: string; providers: ModelProviderPreset[]; value: string; placeholder: string; onChange: (v: string) => void }) {
  const { t } = useTranslation(), [open, setOpen] = useState(false), norm = value.trim(), customLabel = t('settings.model.providerCustom')
  const selected = providers.find(p => p.id === norm), custom = providers.find(p => p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE)
  const options = [...(custom ? [custom] : []), ...(norm && !selected ? [{ id: norm, name: norm, default_protocol: '', endpoints: {} }] : []), ...providers.filter(p => p.id !== MODEL_PROVIDER_OPENAI_COMPATIBLE)]
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button type="button" variant="outline" size="sm" role="combobox" aria-label={label} aria-expanded={open} className="nova-field w-full min-w-0 justify-between px-2.5 text-xs font-normal text-[var(--nova-text)]">
          <span className="min-w-0 flex-1 truncate text-left">{norm === MODEL_PROVIDER_OPENAI_COMPATIBLE ? customLabel : selected?.name || norm || placeholder}</span><ChevronDown className={cn('size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform', open && 'rotate-180')} />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" sideOffset={4} collisionPadding={8} className="nova-panel w-[var(--radix-popover-trigger-width)] max-w-[calc(100vw-1rem)] gap-0 border p-1 text-[var(--nova-text)]">
        <div role="listbox" aria-label={label} className="max-h-64 overflow-y-auto overscroll-contain [scrollbar-gutter:stable]">
          {options.map(p => (
            <Fragment key={p.id}>
              <OptionRow compact selected={p.id === norm} onClick={() => { setOpen(false); onChange(p.id) }}><span className="min-w-0 flex-1 truncate">{p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE ? customLabel : p.name}</span>{p.id === norm && <Check className="size-3.5 shrink-0" />}</OptionRow>
              {p.id === MODEL_PROVIDER_OPENAI_COMPATIBLE && options.length > 1 && <div role="separator" className="my-1 border-t border-[var(--nova-border)]" />}
            </Fragment>
          ))}
        </div>
      </PopoverContent>
    </Popover>
  )
}

function ContextWindowInput({ value, onChange }: { value: number; onChange: (value: number | null) => void }) {
  const { t } = useTranslation(), [draft, setDraft] = useState<string | null>(null), preset = draft === null && CTX_PRESETS.includes(value) ? String(value) : 'custom'
  return (
    <div className="flex w-full min-w-0 flex-1 flex-col gap-2 sm:flex-row">
      <SelectBox value={preset} triggerClassName="min-w-0 flex-1"
        options={[{ value: '200000', label: t('settings.model.contextWindow200k') }, { value: String(DEFAULT_CTX), label: t('settings.model.contextWindow400k') }, { value: '1000000', label: t('settings.model.contextWindow1m') }, { value: 'custom', label: t('settings.model.contextWindowCustom') }]}
        onValueChange={v => { if (v === 'custom') setDraft(String(value)); else { setDraft(null); onChange(Number(v)) } }} />
      {preset === 'custom' && (
        <Input type="number" min={MIN_CTX} max={MAX_CTX} step={1000} value={draft ?? String(value)} placeholder={t('settings.model.contextWindowPlaceholder')} className="sm:max-w-40"
          onBlur={() => { if (draft === null) return; const s = draft.trim(), n = Number(s), norm = s === '' ? '' : Number.isFinite(n) ? String(Math.min(Math.max(Math.trunc(n), MIN_CTX), MAX_CTX)) : s; setDraft(norm); onChange(norm === '' ? null : Number(norm)) }}
          onChange={e => { setDraft(e.target.value); const n = Number(e.target.value); if (e.target.value.trim() && Number.isFinite(n) && n >= MIN_CTX && n <= MAX_CTX) onChange(Math.trunc(n)) }} />
      )}
    </div>
  )
}

const imageProviderLabel = (p: ImageAPIProvider, t: (k: string) => string) => p === 'volcengine' ? t('settings.imageApi.providerVolcengine') : p === 'custom' ? t('settings.imageApi.providerCustom') : p === 'bailian' ? t('settings.imageApi.providerBailian') : { openai: 'OpenAI', xai: 'xAI / Grok', comfyui: 'ComfyUI', google: 'Google Gemini' }[p]
const imageProtocolLabel = (p: string, t: (k: string) => string) => p === 'ark-images' ? t('settings.imageApi.protocolArk') : p === 'bailian-openai-images' ? t('settings.imageApi.protocolBailianOpenAI') : p === 'bailian-multimodal-images' ? t('settings.imageApi.protocolBailianMultimodal') : ({ 'openai-images': 'OpenAI Images API', 'xai-images': 'xAI Images API', 'gemini-images': 'Gemini generateContent', 'comfyui-workflow': 'ComfyUI Workflow API' } as Record<string, string>)[p] ?? p
const imageProfileFieldKeys = (protocol: string) => {
  const o = IMAGE_PROTOCOL_OPTS[protocol] ?? {}
  return ['settings.imageApi.profileAliasLabel', 'settings.imageApi.promptGuide', ...(protocol !== 'comfyui-workflow' ? ['settings.imageApi.profileModelLabel'] : []), ...(o.size ? ['settings.imageApi.defaultSize'] : []), ...(o.aspect ? ['settings.imageApi.defaultAspectRatio'] : []), ...(o.resolution ? ['settings.imageApi.defaultResolution'] : []), ...(o.quality ? ['settings.imageApi.defaultQuality'] : []), ...(o.format ? ['settings.imageApi.defaultOutputFormat'] : [])]
}

export function ImageAPIProfilesEditor({ draft, effective, inherited, fieldRequest, setDraft }: LayeredEditorProps) {
  const { t } = useTranslation()
  const effEps = imageAPIEndpointsWithDefault(effective), effProfs = imageAPIProfilesWithDefault(effective), localEps = draft.image_api_endpoints ?? [], localProfs = draft.image_api_profiles ?? []
  const hasDef = Boolean(draft.default_image_api_profile_id?.trim()), defaultProfileID = draft.default_image_api_profile_id ?? '', effDefaultID = inherited.default_image_api_profile_id || DEFAULT_IMAGE_API_PROFILE_ID
  const endpoints = editorList(localEps, effEps, imageAPIEndpointID, localEps.some(e => imageAPIEndpointID(e) === 'default') || hasDef, () => imageAPIEndpointsWithDefault(draft), e => ({ ...e, api_key: '' }))
  const profiles = editorList(localProfs, effProfs, imageAPIProfileID, localProfs.some(p => imageAPIProfileID(p) === DEFAULT_IMAGE_API_PROFILE_ID) || hasDef, () => imageAPIProfilesWithDefault(draft))
  const onDefault = (default_image_api_profile_id: string) => setDraft(d => ({ ...d, default_image_api_profile_id }))
  const onEndpoints = (image_api_endpoints: ImageAPIEndpointSettings[]) => setDraft(d => ({ ...d, image_api_endpoints }))
  const onProfiles = (image_api_profiles: ImageAPIProfileSettings[]) => setDraft(d => ({ ...d, image_api_profiles }))
  const profileOptions = Array.from(new Map([...effProfs, ...profiles].flatMap(p => { const id = imageAPIProfileID(p); return id ? [[id, { id, label: imageAPIProfileLabel(p) || id }]] as const : [] })).values())
  const selectedDefaultID = defaultProfileID || effDefaultID || DEFAULT_IMAGE_API_PROFILE_ID
  const { profileKeys, updateEndpoint, updateProfile, uniqueProfileID, syncProfileModel, removeProfile } = useProfileCrud(
    'image-profile', 'image-model', endpoints, profiles, selectedDefaultID, imageAPIProfileID, onEndpoints, onProfiles, onDefault,
    i => profiles.slice(i + 1).map(imageAPIProfileID).find(Boolean) ?? profiles.slice(0, i).reverse().map(imageAPIProfileID).find(Boolean) ?? '')
  const fk = fieldRequest?.fieldKey || '', endpointSearch = IMAGE_ENDPOINT_FIELD_KEYS.includes(fk)
  const searchEpIdx = endpoints.findIndex(e => {
    const provider = imageAPIProvider(e.provider)
    return endpointSearch ? (fk === 'settings.imageApi.protocol' ? provider === 'custom' || provider === 'bailian' : fk !== 'settings.imageApi.profileKeyLabel' || provider !== 'comfyui')
      : imageProfileFieldKeys(e.protocol || imageAPIEndpointDefaults(provider).protocol || 'openai-images').includes(fk) && profiles.some(p => p.endpoint_id?.trim() === imageAPIEndpointID(e))
  })

  return (
    <LayeredEndpointList i18nPrefix="settings.imageApi"
      shell={{ heading: t('settings.imageApi.profiles'), defaultValue: defaultProfileID, effectiveDefaultLabel: profileOptions.find(p => p.id === effDefaultID)?.label || effDefaultID || DEFAULT_IMAGE_API_PROFILE_ID, options: profileOptions, onDefaultChange: onDefault }}
      endpoints={endpoints} profiles={profiles} endpointKey={(e, i) => imageAPIEndpointID(e) || `image-endpoint-${i}`} profileKey={(_, i) => profileKeys[i]} belongsTo={(e, p) => p.endpoint_id?.trim() === imageAPIEndpointID(e)}
      emptyNotice={endpoints.length === 0 ? t('settings.imageApi.endpointEmpty', { count: effEps.length }) : undefined}
      onAddEndpoint={() => onEndpoints([...endpoints, { id: uniqueID('image-endpoint', endpoints.map(imageAPIEndpointID)), name: '', ...newImageAPIEndpoint('openai') }])}
      getEndpointCard={(ep, i, children) => {
        const epID = imageAPIEndpointID(ep), provider = imageAPIProvider(ep.provider), defaults = imageAPIEndpointDefaults(provider), protocol = ep.protocol || defaults.protocol || 'openai-images'
        return {
          title: imageAPIEndpointLabel(ep), route: ep.base_url?.trim() || imageProviderLabel(provider, t), defaultOpen: !ep.base_url?.trim() || children.length === 0,
          reveal: i === searchEpIdx ? fieldRequest : undefined, onDelete: () => onEndpoints(endpoints.filter((_, idx) => idx !== i)), showSettingsHeading: true,
          modelsActions: <Button type="button" variant="outline" size="sm" onClick={() => { const p = newImageAPIProfile(provider, epID, protocol); p.id = uniqueProfileID(p.model || `${provider}-image`, -1); p.model = ''; onProfiles([...profiles, p]) }}><Plus data-icon="inline-start" />{t('settings.imageApi.addProfile')}</Button>,
          fields: (
            <>
              <ProfileInput label={t('settings.imageApi.endpointAliasLabel')} className="md:col-span-3" value={ep.name} placeholder={t('settings.imageApi.endpointAliasPlaceholder')} onChange={name => updateEndpoint(i, { name })} />
              <ProfileSelect label={t('settings.imageApi.provider')} className="md:col-span-3" value={provider} options={IMAGE_PROVIDERS.map(p => ({ value: p, label: imageProviderLabel(p, t) }))} onChange={v => onEndpoints(endpoints.map((x, idx) => idx === i ? { id: x.id, name: x.name, ...newImageAPIEndpoint(v as ImageAPIProvider) } : x))} />
              {(provider === 'custom' || provider === 'bailian') && <ProfileSelect label={t('settings.imageApi.protocol')} className="md:col-span-3" value={protocol} options={(provider === 'bailian' ? BAILIAN_IMAGE_PROTOCOLS : IMAGE_API_PROTOCOLS).map(p => ({ value: p, label: imageProtocolLabel(p, t) }))} onChange={v => updateEndpoint(i, { protocol: v })} />}
              <ProfileInput label={t('common.baseUrl')} className={provider === 'custom' || provider === 'bailian' ? 'md:col-span-3' : 'md:col-span-6'} value={ep.base_url} placeholder={defaults.base_url || t('settings.imageApi.baseUrlPlaceholder')} onChange={base_url => updateEndpoint(i, { base_url })} />
              {provider !== 'comfyui' && <ProfileField label={t('settings.imageApi.profileKeyLabel')} className="md:col-span-6"><ApiKeyInput label={t('settings.imageApi.profileKeyLabel')} value={ep.api_key ?? ''} placeholder={t('settings.imageApi.profileKeyInheritPlaceholder')} onChange={api_key => updateEndpoint(i, { api_key })} /></ProfileField>}
            </>
          ),
        }
      }}
      getProfileCard={(ep, epIndex, p, index, childIndex) => {
        const provider = imageAPIProvider(ep.provider), protocol = ep.protocol || imageAPIEndpointDefaults(provider).protocol || 'openai-images'
        const defaults = imageAPIProfileDefaults(provider, protocol), usesComfyUI = protocol === 'comfyui-workflow', title = imageAPIProfileLabel(p) || t('settings.imageApi.profileUntitled'), opts = IMAGE_PROTOCOL_OPTS[protocol] ?? {}
        const optRows: Array<[keyof ImageAPIProfileSettings, string, string[] | undefined]> = [
          ['default_aspect_ratio', 'settings.imageApi.defaultAspectRatio', opts.aspect], ['default_resolution', 'settings.imageApi.defaultResolution', opts.resolution],
          ['default_quality', 'settings.imageApi.defaultQuality', opts.quality], ['default_output_format', 'settings.imageApi.defaultOutputFormat', opts.format ? ['png', 'jpeg', 'webp'] : undefined],
        ]
        return {
          isDefault: imageAPIProfileID(p) === selectedDefaultID, title, subtitle: profileSummary((usesComfyUI ? p.comfyui?.workflow_name?.trim() : p.model?.trim()) ?? '', imageAPIEndpointLabel(ep), title, t('settings.imageApi.profileModelMissing')),
          defaultOpen: !(usesComfyUI ? p.comfyui?.workflow : p.model?.trim()), reveal: !endpointSearch && epIndex === searchEpIdx && childIndex === 0 ? fieldRequest : undefined,
          onDelete: () => removeProfile(index), showSettingsHeading: true,
          fields: (
            <>
              {!usesComfyUI && <ProfileField label={t('settings.imageApi.profileModelLabel')} className="md:col-span-8"><ProviderModelDiscoveryInput value={p.model ?? ''} placeholder={defaults.model || t('settings.imageApi.profileModelPlaceholder')} onChange={m => syncProfileModel(index, m)} enabled={provider === 'bailian'} baseURL={ep.base_url?.trim() || ''} apiKey={ep.api_key} filter={imageModelDiscoveryFilter} /></ProfileField>}
              <ProfileInput label={t('settings.imageApi.profileAliasLabel')} className={usesComfyUI ? 'md:col-span-12' : 'md:col-span-4'} value={p.name} placeholder={t('settings.imageApi.profileAliasPlaceholder')} onChange={name => updateProfile(index, { name })} />
              {usesComfyUI && <ComfyUIWorkflowBrowser endpoint={ep} profile={p} onChange={comfyui => updateProfile(index, { comfyui })} />}
              {opts.size && <ProfileInput label={t('settings.imageApi.defaultSize')} className="md:col-span-3" value={p.default_size} placeholder={defaults.default_size || t('settings.imageApi.providerDefault')} onChange={default_size => updateProfile(index, { default_size })} />}
              {optRows.map(([k, lk, vals]) => vals && <ProfileSelect key={k} label={t(lk)} className="md:col-span-3" value={(p[k] as string) || PROVIDER_DEFAULT} options={[{ value: PROVIDER_DEFAULT, label: t('settings.imageApi.providerDefault') }, ...vals.map(v => ({ value: v, label: v }))]} onChange={v => updateProfile(index, { [k]: v === PROVIDER_DEFAULT ? '' : v })} />)}
              <ProfileField label={t('settings.imageApi.promptGuide')} className="md:col-span-12">
                <Textarea aria-label={t('settings.imageApi.promptGuide')} value={p.prompt_guide ?? ''} maxLength={64 * 1024} rows={5} placeholder={t('settings.imageApi.promptGuidePlaceholder')} onChange={e => updateProfile(index, { prompt_guide: e.target.value })} />
                <span className="text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('settings.imageApi.promptGuideHint')}</span>
              </ProfileField>
            </>
          ),
          footer: <ProfilePingButton endpoint={ep} profile={p} onPing={pingImageProfile} prefix="settings.imageApi" formatSuccess={r => t('settings.imageApi.pingSuccess', { latency: r.latency_ms, provider: r.provider })} />,
        }
      }} />
  )
}

export const EMPTY_DECISION_SETTINGS: DecisionSettings = { enabled: false, endpoints: [], profiles: [], default_profile_id: '', game_presentation: true, lore_classification: true, semantic_triggers: true }
const validDecisionURL = (v: string) => { try { const u = new URL(v); return ['http:', 'https:'].includes(u.protocol) && !u.username && !u.password } catch { return false } }
const LabeledInput = ({ id, label, value, placeholder, invalid, className, onChange, children }: { id: string; label: string; value: string; placeholder: string; invalid?: boolean; className?: string; onChange: (v: string) => void; children?: ReactNode }) =>
  <Field className={className} data-invalid={invalid}><FieldLabel htmlFor={id}>{label}</FieldLabel><Input id={id} aria-invalid={invalid} value={value} placeholder={placeholder} onChange={e => onChange(e.target.value)} />{children}</Field>

export function DecisionSettingsEditor({ value, onChange, fieldRequest }: { value: DecisionSettings; onChange: (value: DecisionSettings) => void; fieldRequest?: SettingsFieldRequest }) {
  const { t } = useTranslation(), id = useId(), endpoints = value.endpoints ?? [], profiles = value.profiles ?? []
  const selectedProfile = profiles.find(p => p.id === value.default_profile_id), selectedEndpoint = endpoints.find(e => e.id === selectedProfile?.endpoint_id)
  const change = <K extends keyof DecisionSettings>(k: K, next: DecisionSettings[K]) => onChange({ ...value, [k]: next })
  const updateEndpoint = (eid: string, patch: Partial<DecisionEndpointSettings>) => change('endpoints', endpoints.map(e => e.id === eid ? { ...e, ...patch } : e))
  const updateProfile = (pid: string, patch: Partial<DecisionProfileSettings>) => change('profiles', profiles.map(p => p.id === pid ? { ...p, ...patch } : p))
  const setEndpointService = (endpoint: DecisionEndpointSettings, service: string) => {
    if (service === 'bailian') {
      const endpointProfiles = profiles.filter(profile => profile.endpoint_id === endpoint.id)
      let nextProfiles = profiles
      let nextDefault = value.default_profile_id
      if (endpointProfiles.length === 0) {
        const profile: DecisionProfileSettings = { id: randomUUID(), name: '', endpoint_id: endpoint.id, model: DEFAULT_DECISION_MODEL }
        nextProfiles = [...profiles, profile]
        nextDefault = nextDefault || profile.id
      }
      onChange({
        ...value,
        endpoints: endpoints.map(candidate => candidate.id === endpoint.id ? {
          ...candidate,
          name: candidate.name.trim() || t('settings.decision.templateBailian'),
          endpoint: bailianSystemOneURL(),
        } : candidate),
        profiles: nextProfiles,
        default_profile_id: nextDefault,
      })
      return
    }
    if (isBailianTokenPlanURL(endpoint.endpoint)) {
      change('endpoints', endpoints.map(candidate => candidate.id === endpoint.id ? { ...candidate, endpoint: '' } : candidate))
    }
  }
  const epLabel = (e: DecisionEndpointSettings) => e.name.trim() || t('settings.model.endpointUntitled'), profLabel = (p: DecisionProfileSettings) => p.name.trim() || p.model.trim() || t('settings.decision.profileUntitled')
  const configured = selectedProfile?.enabled !== false && Boolean(selectedProfile?.model.trim()) && selectedEndpoint?.enabled !== false && validDecisionURL(selectedEndpoint?.endpoint ?? '')
  const searchProfile = selectedProfile ?? profiles[0], searchEndpointID = endpoints.find(e => e.id === searchProfile?.endpoint_id)?.id ?? endpoints[0]?.id
  const revealProfile = Boolean(fieldRequest?.fieldKey && DECISION_PROFILE_FIELD_KEYS.includes(fieldRequest.fieldKey)), revealEndpoint = revealProfile || Boolean(fieldRequest?.fieldKey && DECISION_ENDPOINT_FIELD_KEYS.includes(fieldRequest.fieldKey))

  return (
    <FieldGroup className="gap-4">
      <FieldDescription>{t('settings.decision.description')}</FieldDescription>
      <Field orientation="horizontal"><FieldLabel htmlFor={`${id}-enabled`}>{t('settings.decision.enabled')}</FieldLabel><Switch id={`${id}-enabled`} checked={value.enabled} onCheckedChange={v => change('enabled', v)} /></Field>
      <Field>
        <FieldLabel htmlFor={`${id}-default`}>{t('settings.decision.defaultProfile')}</FieldLabel>
        <SelectBox id={`${id}-default`} size="default" value={selectedProfile?.id ?? NO_PROFILE}
          options={[{ value: NO_PROFILE, label: t('settings.decision.noDefaultProfile') }, ...profiles.map(p => {
            const ep = endpoints.find(c => c.id === p.endpoint_id), disabled = p.enabled === false || !p.model.trim() || !ep || ep.enabled === false || !validDecisionURL(ep.endpoint)
            const label = `${profLabel(p)} · ${ep ? epLabel(ep) : t('settings.model.endpointRouteMissing')}`
            return { value: p.id, disabled, label: disabled ? t('settings.model.disabledOption', { name: label }) : label }
          })]} onValueChange={next => change('default_profile_id', next === NO_PROFILE ? '' : next)} />
        {value.enabled && !configured && <FieldDescription>{t('settings.decision.incomplete')}</FieldDescription>}
      </Field>
      <div className="flex flex-col gap-2.5">
        <LayeredEndpointList endpoints={endpoints} profiles={profiles} endpointKey={e => e.id} profileKey={p => p.id} belongsTo={(e, p) => p.endpoint_id === e.id}
          emptyNotice={endpoints.length === 0 ? t('settings.decision.endpointEmpty') : undefined} addEndpointClassName="self-start"
          onAddEndpoint={() => change('endpoints', [...endpoints, { id: randomUUID(), name: '', endpoint: '', api_key: '' }])}
          getEndpointCard={(ep, _, children) => {
            const epID = `${id}-${ep.id}`, valid = !ep.endpoint || validDecisionURL(ep.endpoint)
            return {
              title: ep.name.trim(), route: ep.endpoint || t('settings.model.endpointRouteMissing'), defaultOpen: !validDecisionURL(ep.endpoint) || children.length === 0,
              reveal: revealEndpoint && ep.id === searchEndpointID ? fieldRequest : undefined, enabled: ep.enabled, onToggle: enabled => updateEndpoint(ep.id, { enabled }),
              onDelete: () => change('endpoints', endpoints.filter(c => c.id !== ep.id)), fieldsClassName: 'grid gap-3 p-3 md:grid-cols-2',
              modelsActions: <Button type="button" variant="outline" size="sm" onClick={() => { const p: DecisionProfileSettings = { id: randomUUID(), name: '', endpoint_id: ep.id, model: '' }; onChange({ ...value, profiles: [...profiles, p], default_profile_id: profiles.length === 0 ? p.id : value.default_profile_id }) }}><Plus data-icon="inline-start" />{t('settings.decision.addProfile')}</Button>,
              fields: (
                <>
                  <Field className="md:col-span-2">
                    <FieldLabel htmlFor={`${epID}-service`}>{t('settings.decision.serviceType')}</FieldLabel>
                    <SelectBox id={`${epID}-service`} value={isBailianTokenPlanURL(ep.endpoint) ? 'bailian' : 'custom'} onValueChange={service => setEndpointService(ep, service)} options={[{ value: 'custom', label: t('settings.decision.serviceCustom') }, { value: 'bailian', label: t('settings.decision.templateBailian') }]} />
                  </Field>
                  <LabeledInput id={`${epID}-name`} label={t('settings.model.endpointAliasLabel')} value={ep.name} placeholder={t('settings.model.endpointAliasPlaceholder')} onChange={name => updateEndpoint(ep.id, { name })} />
                  <Field><FieldLabel>{t('settings.decision.apiKey')}</FieldLabel><ApiKeyInput label={t('settings.decision.apiKey')} value={ep.api_key} placeholder="" onChange={api_key => updateEndpoint(ep.id, { api_key })} /></Field>
                  <LabeledInput id={`${epID}-url`} label={t('settings.decision.endpoint')} value={ep.endpoint} placeholder="https://api.typesafe.ai/v1/systemone" invalid={!valid} className="md:col-span-2" onChange={endpoint => updateEndpoint(ep.id, { endpoint })}>
                    <FieldDescription>{t('settings.decision.endpointHelp')}</FieldDescription>
                    {!valid && <p role="alert" className="text-sm text-destructive">{t('settings.decision.invalidEndpoint')}</p>}
                  </LabeledInput>
                </>
              ),
            }
          }}
          getProfileCard={(dep, __, p, ___, idx) => {
            const pid = `${id}-${p.id}`, discoveryEnabled = isBailianTokenPlanURL(dep.endpoint)
            return {
              isDefault: p.id === value.default_profile_id, badge: p.id === value.default_profile_id ? t('settings.model.defaultProfileName') : t('settings.decision.profileName', { index: idx + 1 }),
              title: profLabel(p), subtitle: p.model || t('settings.model.profileModelMissing'), defaultOpen: !p.model.trim(), reveal: revealProfile && p.id === searchProfile?.id ? fieldRequest : undefined,
              enabled: p.enabled, onToggle: enabled => updateProfile(p.id, { enabled }), deleteLabel: t('settings.decision.deleteProfile'),
              onDelete: () => onChange({ ...value, profiles: profiles.filter(c => c.id !== p.id), default_profile_id: value.default_profile_id === p.id ? '' : value.default_profile_id }),
              fieldsClassName: 'grid gap-3 p-2.5 md:grid-cols-2',
              fields: (
                <>
                  <Field>
                    <FieldLabel htmlFor={`${pid}-model`}>{t('settings.decision.model')}</FieldLabel>
                    <ProviderModelDiscoveryInput
                      id={`${pid}-model`}
                      value={p.model}
                      placeholder={t('settings.decision.defaultModel')}
                      onChange={model => updateProfile(p.id, { model })}
                      enabled={discoveryEnabled}
                      baseURL={dep.endpoint}
                      apiKey={dep.api_key}
                      filter={decisionModelDiscoveryFilter}
                    />
                  </Field>
                  <LabeledInput id={`${pid}-name`} label={t('settings.model.profileAliasLabel')} value={p.name} placeholder={t('settings.model.profileAliasPlaceholder')} onChange={name => updateProfile(p.id, { name })} />
                </>
              ),
              footer: <DecisionProfilePingButton endpoint={dep} profile={p} />,
            }
          }} />
      </div>
      <FieldSet><FieldLegend>{t('settings.decision.scenes')}</FieldLegend><FieldGroup className="gap-3">
        {(['game_presentation', 'lore_classification', 'semantic_triggers'] as const).map(s => <Field key={s} orientation="horizontal"><FieldLabel htmlFor={`${id}-${s}`}>{t(`settings.decision.${s}`)}</FieldLabel><Switch id={`${id}-${s}`} checked={value[s]} onCheckedChange={v => change(s, v)} /></Field>)}
      </FieldGroup></FieldSet>
      <FieldDescription>{t('settings.decision.fallback')}</FieldDescription>
    </FieldGroup>
  )
}

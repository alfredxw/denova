import { useEffect, useMemo, useRef, useState, type MutableRefObject, type ReactNode } from 'react'
import { CircleCheck, Loader2, PlugZap, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import { DEFAULT_IMAGE_API_PROFILE_ID, imageAPIEndpointID, imageAPIEndpointsWithDefault, imageAPIProfileID, imageAPIProfilesWithDefault } from './image-profiles'
import { DEFAULT_MODEL_PROFILE_ID, modelEndpointID, modelEndpointsWithDefault, modelProfileID, modelProfilesWithDefault } from './model-profiles'
import type { ImageAPIEndpointSettings, ImageAPIProfileSettings, ModelEndpointSettings, ModelProfileSettings, Settings } from './types'

export const PROFILE_INHERIT_VALUE = '__inherit__'

export function ProfileField({ label, className, children }: { label: string; className?: string; children: ReactNode }) {
  return (
    <label className={`flex min-w-0 flex-col gap-1 ${className ?? ''}`}>
      <span className="text-[11px] leading-none text-[var(--nova-text-faint)]">{label}</span>
      {children}
    </label>
  )
}

export function useStableKeys(length: number, prefix: string): { keys: string[]; ref: MutableRefObject<string[]> } {
  const ref = useRef<string[]>([])
  const keys = useMemo(() => {
    if (ref.current.length > length) ref.current.length = length
    while (ref.current.length < length) ref.current.push(`${prefix}-${Date.now()}-${ref.current.length}`)
    return ref.current
  }, [length, prefix])
  return { keys, ref }
}

export function uniqueID(base: string, values: string[]): string {
  const normalized = base.trim() || 'item'
  const used = new Set(values.filter(Boolean))
  if (!used.has(normalized)) return normalized
  for (let suffix = 2; ; suffix += 1) {
    const candidate = `${normalized}-${suffix}`
    if (!used.has(candidate)) return candidate
  }
}

export function nextProfileIDAfterRemoval<T>(profiles: T[], removedIndex: number, getID: (p: T) => string): string {
  for (let i = removedIndex + 1; i < profiles.length; i += 1) { const id = getID(profiles[i]); if (id) return id }
  for (let i = removedIndex - 1; i >= 0; i -= 1) { const id = getID(profiles[i]); if (id) return id }
  return ''
}

export function profileSummary(identity: string, connection: string, title: string, missingModel: string): string {
  const details: string[] = []
  if (!identity) details.push(missingModel)
  else if (identity !== title) details.push(identity)
  if (connection && connection !== title && connection !== identity) details.push(connection)
  return details.join(' · ') || identity || missingModel
}

export function EndpointProfilesShell({
  heading, routingHint, defaultLabel, defaultValue, effectiveDefaultLabel, options, onDefaultChange,
  emptyNotice, addEndpointLabel, onAddEndpoint, children,
}: {
  heading: string; routingHint: string; defaultLabel: string; defaultValue: string; effectiveDefaultLabel: string
  options: Array<{ id: string; label: string; disabled?: boolean; disabledLabel?: string }>
  onDefaultChange: (id: string) => void; emptyNotice?: string; addEndpointLabel: string; onAddEndpoint: () => void
  children: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className="nova-settings-row rounded-md px-2 py-1.5">
      <div className="mb-1.5 text-[var(--nova-text-muted)]">{heading}</div>
      <div className="mb-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">
        {routingHint}
      </div>
      <div className="flex flex-col gap-2">
        <ProfileField label={defaultLabel}>
          <Select value={defaultValue || PROFILE_INHERIT_VALUE} onValueChange={(v) => onDefaultChange(v === PROFILE_INHERIT_VALUE ? '' : v)}>
            <SelectTrigger size="sm" className="w-full"><SelectValue /></SelectTrigger>
            <SelectContent className="nova-panel border text-[var(--nova-text)]">
              <SelectGroup>
                <SelectItem value={PROFILE_INHERIT_VALUE}>{t('common.defaultValue', { value: effectiveDefaultLabel })}</SelectItem>
                {options.map((o) => <SelectItem key={o.id} value={o.id} disabled={o.disabled}>{o.disabled && o.disabledLabel ? o.disabledLabel : o.label}</SelectItem>)}
              </SelectGroup>
            </SelectContent>
          </Select>
        </ProfileField>
        {emptyNotice && (
          <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-3 text-[var(--nova-text-faint)]">
            {emptyNotice}
          </div>
        )}
        {children}
        <Button type="button" variant="outline" size="sm" onClick={onAddEndpoint}>
          <Plus data-icon="inline-start" />{addEndpointLabel}
        </Button>
      </div>
    </div>
  )
}

export function EndpointModelsSection({ heading, actions, emptyText, hasItems, children }: {
  heading: string; actions: ReactNode; emptyText: string; hasItems: boolean; children: ReactNode
}) {
  return (
    <div className="border-t border-[var(--nova-border)] p-2.5">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <span className="text-[11px] font-medium text-[var(--nova-text-muted)]">{heading}</span>
        {actions}
      </div>
      <div className={cn('flex flex-col gap-1.5', hasItems && 'ml-1 border-l border-[var(--nova-border)] pl-2.5')}>
        {!hasItems && <div className="rounded-md border border-dashed border-[var(--nova-border)] px-2.5 py-3 text-xs text-[var(--nova-text-faint)]">{emptyText}</div>}
        {children}
      </div>
    </div>
  )
}

type PingState<R> = { status: 'idle' } | { status: 'loading' } | { status: 'success'; result: R } | { status: 'error'; message: string }

/** Shared cancellable ping check for model and image profiles. */
export function ProfilePingButton<TEndpoint, TProfile, TResult>({
  endpoint, profile, onPing, actionLabel, testingLabel, hintLabel, formatSuccess, formatError,
}: {
  endpoint: TEndpoint; profile: TProfile
  onPing: (endpoint: TEndpoint, profile: TProfile, signal: AbortSignal) => Promise<TResult>
  actionLabel: string; testingLabel: string; hintLabel: string
  formatSuccess: (result: TResult) => string; formatError: (message: string) => string
}) {
  const [state, setState] = useState<PingState<TResult>>({ status: 'idle' })
  const requestRef = useRef<AbortController | null>(null)
  const fingerprint = useMemo(() => JSON.stringify({ endpoint, profile }), [endpoint, profile])

  useEffect(() => { requestRef.current?.abort(); requestRef.current = null; setState({ status: 'idle' }) }, [fingerprint])
  useEffect(() => () => requestRef.current?.abort(), [])

  const ping = async () => {
    requestRef.current?.abort()
    const request = new AbortController()
    requestRef.current = request
    setState({ status: 'loading' })
    try {
      const result = await onPing(endpoint, profile, request.signal)
      if (requestRef.current === request) { requestRef.current = null; setState({ status: 'success', result }) }
    } catch (error) {
      if (request.signal.aborted) return
      requestRef.current = null
      setState({ status: 'error', message: error instanceof Error ? error.message : String(error) })
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center">
      <Button type="button" variant="outline" size="sm" disabled={state.status === 'loading'} onClick={() => void ping()}>
        {state.status === 'loading' ? <Loader2 className="animate-spin" data-icon="inline-start" /> : <PlugZap data-icon="inline-start" />}
        {state.status === 'loading' ? testingLabel : actionLabel}
      </Button>
      <div className="min-w-0 text-[11px] leading-5 text-[var(--nova-text-faint)]" aria-live="polite">
        {state.status === 'idle' && hintLabel}
        {state.status === 'success' && (
          <span className="inline-flex min-w-0 items-center gap-1 text-emerald-600 dark:text-emerald-400">
            <CircleCheck className="size-3.5 shrink-0" />
            <span className="truncate">{formatSuccess(state.result)}</span>
          </span>
        )}
        {state.status === 'error' && <InlineErrorNotice message={formatError(state.message)} />}
      </div>
    </div>
  )
}

function mergeInheritedItems<T>(local: T[], inherited: T[], getID: (item: T) => string, mapInherited?: (item: T) => T): T[] {
  const localIDs = new Set(local.map(getID).filter(Boolean))
  const kept = inherited.filter((item) => !localIDs.has(getID(item)))
  return [...(mapInherited ? kept.map(mapInherited) : kept), ...local]
}

export function modelProfilesForEditor(draft: Settings, effective: Settings): ModelProfileSettings[] {
  const local = draft.model_profiles ?? []
  if (local.some((p) => modelProfileID(p) === DEFAULT_MODEL_PROFILE_ID) || draft.agent_models?.default?.profile_id?.trim()
    || draft.openai_api_key || draft.openai_base_url || draft.openai_model || draft.openai_context_window_tokens) {
    const resolved = modelProfilesWithDefault(draft)
    const draftOnly = local.filter((p) => !modelProfileID(p))
    return draftOnly.length ? [...resolved, ...draftOnly] : resolved
  }
  return mergeInheritedItems(local, modelProfilesWithDefault(effective), modelProfileID)
}

export function modelEndpointsForEditor(draft: Settings, effective: Settings): ModelEndpointSettings[] {
  const local = draft.model_endpoints ?? []
  if (local.some((e) => modelEndpointID(e) === 'default') || draft.agent_models?.default?.profile_id?.trim()
    || draft.openai_api_key || draft.openai_base_url) return modelEndpointsWithDefault(draft)
  return mergeInheritedItems(local, modelEndpointsWithDefault(effective), modelEndpointID, (e) => ({ ...e, api_key: '' }))
}

export function imageAPIProfilesForEditor(draft: Settings, effective: Settings): ImageAPIProfileSettings[] {
  const local = draft.image_api_profiles ?? []
  if (local.some((p) => imageAPIProfileID(p) === DEFAULT_IMAGE_API_PROFILE_ID) || draft.default_image_api_profile_id?.trim()) {
    return imageAPIProfilesWithDefault(draft)
  }
  return mergeInheritedItems(local, imageAPIProfilesWithDefault(effective), imageAPIProfileID)
}

export function imageAPIEndpointsForEditor(draft: Settings, effective: Settings): ImageAPIEndpointSettings[] {
  const local = draft.image_api_endpoints ?? []
  if (local.some((e) => imageAPIEndpointID(e) === 'default') || draft.default_image_api_profile_id?.trim()) {
    return imageAPIEndpointsWithDefault(draft)
  }
  return mergeInheritedItems(local, imageAPIEndpointsWithDefault(effective), imageAPIEndpointID, (e) => ({ ...e, api_key: '' }))
}

import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, Loader2, Plus, RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'
import { discoverModels } from './api'
import { FALLBACK_MODEL_PROTOCOLS } from './model-profiles'
import type { ModelEndpointSettings, ModelInfo, ModelProfileSettings } from './types'

type DiscoveryState =
  | { status: 'idle' | 'loading' | 'success'; models: ModelInfo[] }
  | { status: 'error'; models: ModelInfo[]; message: string }

function useModelDiscovery(endpoint: ModelEndpointSettings, profile: ModelProfileSettings, defaultProtocol?: string, onReset?: () => void) {
  const [open, setOpen] = useState(false)
  const [state, setState] = useState<DiscoveryState>({ status: 'idle', models: [] })
  const requestRef = useRef<AbortController | null>(null)
  const onResetRef = useRef(onReset)
  onResetRef.current = onReset
  const protocol = endpoint.protocol?.trim() || defaultProtocol?.trim() || ''
  const available = FALLBACK_MODEL_PROTOCOLS.includes(protocol) && Boolean(endpoint.provider?.trim())
  const fingerprint = useMemo(() => JSON.stringify({
    id: endpoint.id, provider: endpoint.provider, protocol, api_key: endpoint.api_key,
    base_url: endpoint.base_url, headers: endpoint.headers, protocol_options: endpoint.protocol_options,
  }), [endpoint.api_key, endpoint.base_url, endpoint.headers, endpoint.id, endpoint.protocol_options, endpoint.provider, protocol])

  useEffect(() => {
    requestRef.current?.abort(); requestRef.current = null
    setState({ status: 'idle', models: [] }); setOpen(false)
    onResetRef.current?.()
  }, [fingerprint])
  useEffect(() => () => requestRef.current?.abort(), [])

  const load = async () => {
    requestRef.current?.abort()
    const request = new AbortController()
    requestRef.current = request
    setState((cur) => ({ status: 'loading', models: cur.models }))
    try {
      const result = await discoverModels(endpoint, profile, request.signal)
      if (requestRef.current === request) { requestRef.current = null; setState({ status: 'success', models: result.models ?? [] }) }
    } catch (error) {
      if (request.signal.aborted) return
      requestRef.current = null
      setState((cur) => ({ status: 'error', models: cur.models, message: error instanceof Error ? error.message : String(error) }))
    }
  }

  const onOpenChange = (next: boolean) => { setOpen(next); if (next && state.status === 'idle') void load() }
  return { open, setOpen, onOpenChange, state, load, available }
}

function DiscoveryFeedback({ state, padClass }: { state: DiscoveryState; padClass: string }) {
  const { t } = useTranslation()
  if (state.models.length > 0) return null
  if (state.status === 'loading') return <div className={`${padClass} py-3 text-xs text-[var(--nova-text-faint)]`}>{t('settings.model.discoveryLoading')}</div>
  if (state.status === 'error') return <div className={`${padClass} py-2 text-xs leading-5 text-red-600 dark:text-red-400`} role="alert">{t('settings.model.discoveryFailure', { error: state.message })}</div>
  if (state.status === 'success') return <div className={`${padClass} py-3 text-xs text-[var(--nova-text-faint)]`}>{t('settings.model.discoveryEmpty')}</div>
  return null
}

export function ModelDiscoveryInput({ endpoint, profile, defaultProtocol, value, placeholder, onChange }: {
  endpoint: ModelEndpointSettings; profile: ModelProfileSettings; defaultProtocol?: string
  value: string; placeholder: string; onChange: (model: string) => void
}) {
  const { t } = useTranslation()
  const { open, setOpen, onOpenChange, state, load, available } = useModelDiscovery(endpoint, profile, defaultProtocol)
  const actionLabel = t(available ? 'settings.model.discoveryAction' : 'settings.model.discoveryUnsupported')
  return (
    <div className="flex min-w-0 gap-1">
      <Input value={value} placeholder={placeholder} onChange={(e) => onChange(e.target.value)} className="min-w-0 flex-1" />
      <Popover open={open} onOpenChange={onOpenChange}>
        <PopoverTrigger asChild>
          <Button type="button" variant="outline" size="icon-sm" disabled={!available} aria-label={actionLabel} title={actionLabel} className="shrink-0">
            {state.status === 'loading' ? <Loader2 className="animate-spin" /> : <ChevronDown />}
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" sideOffset={4} collisionPadding={8} className="nova-panel w-[min(24rem,calc(100vw-1rem))] gap-1 border p-1 text-[var(--nova-text)]">
          <div className="flex items-center justify-between gap-2 px-2 py-1 text-[11px] text-[var(--nova-text-faint)]">
            <span>{t('settings.model.discoveryHint')}</span>
            <Button type="button" variant="ghost" size="icon-xs" disabled={state.status === 'loading'} aria-label={t('settings.model.discoveryRefresh')} onClick={() => void load()}>
              <RefreshCw className={cn(state.status === 'loading' && 'animate-spin')} />
            </Button>
          </div>
          <DiscoveryFeedback state={state} padClass="px-2" />
          {state.models.length > 0 && (
            <div role="listbox" aria-label={t('settings.model.discoveryList')} className="max-h-64 overflow-y-auto overscroll-contain [scrollbar-gutter:stable]">
              {state.models.map((m) => (
                <button
                  key={m.id} type="button" role="option" aria-selected={m.id === value.trim()}
                  className={cn('flex h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-xs', m.id === value.trim() ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')}
                  onClick={() => { onChange(m.id); setOpen(false) }}
                >
                  <span className="min-w-0 flex-1 truncate" title={m.display_name || m.id}>{m.display_name || m.id}</span>
                  {m.display_name && <span className="max-w-[55%] shrink truncate font-mono text-[11px] text-[var(--nova-text-faint)]" title={m.id}>{m.id}</span>}
                  {!m.display_name && m.owned_by && <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{m.owned_by}</span>}
                  {m.id === value.trim() && <Check className="size-3.5 shrink-0" />}
                </button>
              ))}
            </div>
          )}
        </PopoverContent>
      </Popover>
    </div>
  )
}

export function ModelDiscoveryPicker({ endpoint, defaultProtocol, existingModels, onAdd }: {
  endpoint: ModelEndpointSettings; defaultProtocol?: string; existingModels: string[]; onAdd: (models: ModelInfo[]) => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState<Set<string>>(() => new Set())
  const { open, setOpen, onOpenChange, state, load, available } = useModelDiscovery(
    endpoint, { endpoint_id: endpoint.id }, defaultProtocol, () => { setSelected(new Set()); setQuery('') },
  )
  const existing = useMemo(() => new Set(existingModels.map((m) => m.trim()).filter(Boolean)), [existingModels])
  const visibleModels = useMemo(() => {
    const q = query.trim().toLocaleLowerCase()
    return q ? state.models.filter((m) => `${m.display_name ?? ''}\n${m.id}\n${m.owned_by ?? ''}`.toLocaleLowerCase().includes(q)) : state.models
  }, [query, state.models])
  const selectedModels = state.models.filter((m) => selected.has(m.id) && !existing.has(m.id))

  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverTrigger asChild>
        <Button type="button" variant="outline" size="sm" disabled={!available}>
          {state.status === 'loading' ? <Loader2 className="animate-spin" data-icon="inline-start" /> : <ChevronDown data-icon="inline-start" />}
          {t(available ? 'settings.model.discoveryAddModels' : 'settings.model.discoveryUnsupported')}
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" sideOffset={4} collisionPadding={8} className="nova-panel w-[min(32rem,calc(100vw-1rem))] gap-2 border p-2 text-[var(--nova-text)]">
        <div className="flex items-center gap-2">
          <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('settings.model.discoverySearchPlaceholder')} aria-label={t('settings.model.discoverySearchPlaceholder')} className="min-w-0 flex-1" />
          <Button type="button" variant="outline" size="icon-sm" disabled={state.status === 'loading'} aria-label={t('settings.model.discoveryRefresh')} onClick={() => void load()}>
            <RefreshCw className={cn(state.status === 'loading' && 'animate-spin')} />
          </Button>
        </div>
        <DiscoveryFeedback state={state} padClass="px-1" />
        {state.models.length > 0 && (
          <div role="listbox" aria-multiselectable="true" aria-label={t('settings.model.discoveryList')} className="max-h-72 overflow-y-auto overscroll-contain [scrollbar-gutter:stable]">
            {visibleModels.map((m) => {
              const alreadyAdded = existing.has(m.id)
              const checked = selected.has(m.id) || alreadyAdded
              return (
                <button
                  key={m.id} type="button" role="option" aria-selected={checked} disabled={alreadyAdded}
                  className={cn('flex min-h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs', checked ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]', alreadyAdded && 'opacity-60')}
                  onClick={() => setSelected((cur) => { const next = new Set(cur); if (next.has(m.id)) next.delete(m.id); else next.add(m.id); return next })}
                >
                  <span className="min-w-0 flex-1">
                    <span className="block truncate" title={m.display_name || m.id}>{m.display_name || m.id}</span>
                    {m.display_name && <span className="block truncate font-mono text-[10px] text-[var(--nova-text-faint)]">{m.id}</span>}
                  </span>
                  {alreadyAdded ? <span className="shrink-0 text-[10px] text-[var(--nova-text-faint)]">{t('settings.model.discoveryAdded')}</span> : checked && <Check />}
                </button>
              )
            })}
          </div>
        )}
        <Button type="button" size="sm" disabled={selectedModels.length === 0} onClick={() => { onAdd(selectedModels); setSelected(new Set()); setOpen(false) }}>
          <Plus data-icon="inline-start" />{t('settings.model.discoveryAddSelected', { count: selectedModels.length })}
        </Button>
      </PopoverContent>
    </Popover>
  )
}

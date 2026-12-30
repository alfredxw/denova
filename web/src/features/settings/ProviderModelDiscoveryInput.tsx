import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, Loader2, RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'
import { discoverModels } from './api'
import { bailianCompatibleBaseURL, bailianDiscoveryEndpoint } from './bailian-model-discovery'
import type { ModelInfo } from './types'

type DiscoveryState =
  | { status: 'idle'; models: ModelInfo[] }
  | { status: 'loading'; models: ModelInfo[] }
  | { status: 'success'; models: ModelInfo[] }
  | { status: 'error'; models: ModelInfo[]; message: string }

type ProviderModelDiscoveryInputProps = {
  id?: string
  value: string
  placeholder: string
  onChange: (model: string) => void
  /** Enables Token Plan discovery for Bailian endpoints; other providers remain plain manual inputs. */
  enabled: boolean
  /** Bailian root, compatible base, or full System One URL. */
  baseURL?: string
  apiKey?: string
  filter?: (model: ModelInfo) => boolean
}

const ALL_MODELS = () => true

/** Manual model text plus optional auto-loaded Bailian Token Plan suggestions. */
export function ProviderModelDiscoveryInput({
  id,
  value,
  placeholder,
  onChange,
  enabled,
  baseURL,
  apiKey,
  filter = ALL_MODELS,
}: ProviderModelDiscoveryInputProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [state, setState] = useState<DiscoveryState>({ status: 'idle', models: [] })
  const requestRef = useRef<AbortController | null>(null)
  const compatibleBaseURL = useMemo(() => bailianCompatibleBaseURL(baseURL ?? ''), [baseURL])
  const trimmedKey = (apiKey ?? '').trim()
  const available = enabled && Boolean(compatibleBaseURL) && Boolean(trimmedKey)
  const endpoint = useMemo(
    () => (enabled && compatibleBaseURL ? bailianDiscoveryEndpoint(compatibleBaseURL, trimmedKey) : null),
    [compatibleBaseURL, enabled, trimmedKey],
  )

  useEffect(() => {
    requestRef.current?.abort()
    requestRef.current = null
    setOpen(false)
    setState({ status: 'idle', models: [] })
  }, [endpoint, enabled])

  useEffect(() => () => requestRef.current?.abort(), [])

  const load = async () => {
    if (!endpoint || !available) return
    requestRef.current?.abort()
    const request = new AbortController()
    requestRef.current = request
    setState((current) => ({ status: 'loading', models: current.models }))
    try {
      const result = await discoverModels(endpoint, { endpoint_id: endpoint.id }, request.signal)
      if (requestRef.current === request) {
        requestRef.current = null
        setState({ status: 'success', models: result.models ?? [] })
      }
    } catch (error) {
      if (request.signal.aborted) return
      requestRef.current = null
      setState((current) => ({
        status: 'error',
        models: current.models,
        message: error instanceof Error ? error.message : String(error),
      }))
    }
  }

  // Auto-load once both credentials are present. Editing either field cancels
  // stale work and reloads against the new route without affecting manual text.
  useEffect(() => {
    if (!available || !endpoint) return
    void load()
    return () => requestRef.current?.abort()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [available, endpoint])

  const models = useMemo(() => state.models.filter(filter), [filter, state.models])

  if (!enabled) {
    return (
      <Input
        id={id}
        value={value}
        placeholder={placeholder}
        onChange={(event) => onChange(event.target.value)}
      />
    )
  }

  const actionLabel = available
    ? t('settings.model.discoveryAction')
    : t('settings.model.discoveryRequiresKey')

  return (
    <div className="flex min-w-0 flex-col gap-1">
      <div className="flex min-w-0 gap-1">
        <Input
          id={id}
          value={value}
          placeholder={placeholder}
          onChange={(event) => onChange(event.target.value)}
          className="min-w-0 flex-1"
        />
        <Popover
          open={open}
          onOpenChange={(nextOpen) => {
            setOpen(nextOpen)
            if (nextOpen && state.status === 'idle' && available) void load()
          }}
        >
          <PopoverTrigger asChild>
            <Button
              type="button"
              variant="outline"
              size="icon-sm"
              disabled={!available}
              aria-label={actionLabel}
              title={actionLabel}
              className="shrink-0"
            >
              {state.status === 'loading' ? <Loader2 className="animate-spin" /> : <ChevronDown />}
            </Button>
          </PopoverTrigger>
          <PopoverContent
            align="end"
            sideOffset={4}
            collisionPadding={8}
            className="nova-panel w-[min(24rem,calc(100vw-1rem))] gap-1 border p-1 text-[var(--nova-text)]"
          >
            <div className="flex items-center justify-between gap-2 px-2 py-1 text-[11px] text-[var(--nova-text-faint)]">
              <span>{t('settings.model.discoveryHint')}</span>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                disabled={state.status === 'loading' || !available}
                aria-label={t('settings.model.discoveryRefresh')}
                onClick={() => void load()}
              >
                <RefreshCw className={cn(state.status === 'loading' && 'animate-spin')} />
              </Button>
            </div>
            {state.status === 'loading' && state.models.length === 0 && (
              <div className="px-2 py-3 text-xs text-[var(--nova-text-faint)]">{t('settings.model.discoveryLoading')}</div>
            )}
            {state.status === 'error' && state.models.length === 0 && (
              <div className="px-2 py-2 text-xs leading-5 text-red-600 dark:text-red-400" role="alert">
                {t('settings.model.discoveryFailure', { error: state.message })}
              </div>
            )}
            {state.status === 'success' && models.length === 0 && (
              <div className="px-2 py-3 text-xs text-[var(--nova-text-faint)]">
                {t(state.models.length === 0 ? 'settings.model.discoveryEmpty' : 'settings.model.discoveryNoMatch')}
              </div>
            )}
            {models.length > 0 && (
              <div role="listbox" aria-label={t('settings.model.discoveryList')} className="max-h-64 overflow-y-auto overscroll-contain [scrollbar-gutter:stable]">
                {models.map((model) => (
                  <button
                    key={model.id}
                    type="button"
                    role="option"
                    aria-selected={model.id === value.trim()}
                    className={cn(
                      'flex h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-xs',
                      model.id === value.trim()
                        ? 'bg-[var(--nova-active)] text-[var(--nova-text)]'
                        : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
                    )}
                    onClick={() => {
                      onChange(model.id)
                      setOpen(false)
                    }}
                  >
                    <span className="min-w-0 flex-1 truncate" title={model.display_name || model.id}>
                      {model.display_name || model.id}
                    </span>
                    {model.display_name && (
                      <span className="max-w-[55%] shrink truncate font-mono text-[11px] text-[var(--nova-text-faint)]" title={model.id}>
                        {model.id}
                      </span>
                    )}
                    {!model.display_name && model.owned_by && (
                      <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{model.owned_by}</span>
                    )}
                    {model.id === value.trim() && <Check className="size-3.5 shrink-0" />}
                  </button>
                ))}
              </div>
            )}
          </PopoverContent>
        </Popover>
      </div>
      <div className="min-w-0 text-[11px] leading-4 text-[var(--nova-text-faint)]" aria-live="polite">
        {!available && t('settings.model.discoveryRequiresKey')}
        {available && state.status === 'loading' && (
          <span className="inline-flex items-center gap-1">
            <Loader2 className="size-3 animate-spin" />{t('settings.model.discoveryLoading')}
          </span>
        )}
        {available && state.status === 'error' && (
          <span role="alert" className="text-red-600 dark:text-red-400">
            {t('settings.model.discoveryFailure', { error: state.message })}
          </span>
        )}
        {available && state.status === 'success' && models.length === 0 && (
          t(state.models.length === 0 ? 'settings.model.discoveryEmpty' : 'settings.model.discoveryNoMatch')
        )}
        {available && state.status === 'success' && models.length > 0 && (
          t('settings.model.discoveryLoaded', { count: models.length })
        )}
      </div>
    </div>
  )
}

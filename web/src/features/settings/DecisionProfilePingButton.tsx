import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { useEffect, useMemo, useRef, useState } from 'react'
import { CircleCheck, Loader2, PlugZap } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { pingDecisionProfile } from './api'
import type { DecisionEndpointSettings, DecisionPingResult, DecisionProfileSettings } from './types'

type PingState =
  | { status: 'idle' }
  | { status: 'loading' }
  | { status: 'success'; result: DecisionPingResult }
  | { status: 'error'; message: string }

/** Owns one cancellable connection check for one editable decision profile. */
export function DecisionProfilePingButton({ endpoint, profile }: { endpoint: DecisionEndpointSettings; profile: DecisionProfileSettings }) {
  const { t } = useTranslation()
  const [state, setState] = useState<PingState>({ status: 'idle' })
  const requestRef = useRef<AbortController | null>(null)
  const fingerprint = useMemo(() => JSON.stringify({ endpoint, profile }), [endpoint, profile])

  useEffect(() => {
    requestRef.current?.abort()
    requestRef.current = null
    setState({ status: 'idle' })
  }, [fingerprint])

  useEffect(() => () => requestRef.current?.abort(), [])

  const ping = async () => {
    requestRef.current?.abort()
    const request = new AbortController()
    requestRef.current = request
    setState({ status: 'loading' })
    try {
      const result = await pingDecisionProfile(endpoint, profile, request.signal)
      if (requestRef.current === request) {
        requestRef.current = null
        setState({ status: 'success', result })
      }
    } catch (error) {
      if (request.signal.aborted) return
      requestRef.current = null
      setState({ status: 'error', message: error instanceof Error ? error.message : String(error) })
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center">
      <Button type="button" variant="outline" size="sm" disabled={state.status === 'loading'} onClick={() => void ping()}>
        {state.status === 'loading'
          ? <Loader2 className="animate-spin" data-icon="inline-start" />
          : <PlugZap data-icon="inline-start" />}
        {state.status === 'loading' ? t('settings.decision.pingTesting') : t('settings.decision.pingAction')}
      </Button>
      <div className="min-w-0 text-[11px] leading-5 text-[var(--nova-text-faint)]" aria-live="polite">
        {state.status === 'idle' && t('settings.decision.pingHint')}
        {state.status === 'success' && (
          <span className="inline-flex min-w-0 items-center gap-1 text-emerald-600 dark:text-emerald-400">
            <CircleCheck className="size-3.5 shrink-0" />
            <span className="truncate">
              {t('settings.decision.pingSuccess', {
                latency: state.result.latency_ms,
                model: state.result.model,
              })}
            </span>
          </span>
        )}
        {state.status === 'error' && (
          <InlineErrorNotice message={t('settings.decision.pingFailure', { error: state.message })} />
        )}
      </div>
    </div>
  )
}

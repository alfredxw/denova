import i18next from '@/i18n'
import { toast } from '@/lib/toast'
import { queryClient } from '@/lib/query-client'
import { errorMessage } from '@/lib/error-diagnostics'
import { createSSEConnectionScope, isSSEStreamStaleError, parseSSEStream, SSE_HEADER_TIMEOUT_MS, SSE_RECONNECT_HEADER_TIMEOUT_MS, SSE_STALE_TIMEOUT_MS, SSEStreamStaleError, type SSEStreamParseOptions } from './sse'
import type { TimelineStreamEvent } from '@/lib/agent-ui'

export { createSSEConnectionScope, isSSEStreamStaleError, parseSSEStream, SSE_HEADER_TIMEOUT_MS, SSE_RECONNECT_HEADER_TIMEOUT_MS, SSE_STALE_TIMEOUT_MS, SSEStreamStaleError }
export type { SSEStreamParseOptions }

export const jsonHeaders = { 'Content-Type': 'application/json' }
export const DEFAULT_REQUEST_TIMEOUT_MS = 15_000
const REQUEST_ID_HEADER = 'X-Request-ID'
const BACKEND_UNAVAILABLE_TOAST_ID = 'nova-backend-unavailable'
const BACKEND_UNAVAILABLE_STATUS = new Set([502, 503, 504])
const NETWORK_ERR_FRAGMENTS = ['failed to fetch', 'networkerror', 'load failed', 'network request failed']
const TIMELINE_EVENT_TYPES = new Set<TimelineStreamEvent['event']>(['item.upsert', 'item.delta', 'item.complete', 'item.patch', 'item.retract', 'turn.event', 'checkpoint.start', 'checkpoint.commit', 'turn.done'])

let backendCheck: AbortController | undefined, backendCheckTimer: ReturnType<typeof setTimeout> | undefined, backendUnavailableShown = false
if (typeof document !== 'undefined') document.addEventListener('visibilitychange', handleVisibilityChange)
if (typeof window !== 'undefined') window.addEventListener('online', handleOnline)

type APIRequestInit = RequestInit & { suppressBackendUnavailableToast?: boolean; timeoutMs?: number }
const requestURL = (input: RequestInfo | URL) => (typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url)
const isAbortError = (error: unknown) => error instanceof DOMException && error.name === 'AbortError'
const isTimeoutError = (error: unknown) => error instanceof DOMException && error.name === 'TimeoutError'
const requestOperation = (input: RequestInfo | URL, method?: string) => `${method || 'GET'} ${requestURL(input)?.split('?')[0] || ''}`
const timeoutAPIError = (input: RequestInfo | URL, method?: string) =>
  new APIError(i18next.t('inlineError.timeout'), { status: 408, code: 'client.timeout', details: { operation: requestOperation(input, method) } })

/** HTTP/API domain failure with transport and machine-readable backend context intact. */
export class APIError extends Error {
  readonly summary: string; readonly status: number; readonly code?: string
  readonly details?: Record<string, unknown>; readonly requestID?: string; readonly payload: Record<string, unknown>
  constructor(message: string, options: { status: number; code?: string; details?: Record<string, unknown>; requestID?: string; payload?: Record<string, unknown> }) {
    super(errorMessage({ ...options, message, summary: message }))
    this.name = 'APIError'; this.summary = message; this.status = options.status; this.code = options.code
    this.details = options.details; this.requestID = options.requestID; this.payload = options.payload ?? {}
  }
}

export async function fetchAPI(input: RequestInfo | URL, init?: APIRequestInit): Promise<Response> {
  const { suppressBackendUnavailableToast = false, ...requestInit } = init ?? {}
  try {
    const res = await fetch(input, requestInit), local = isLocalAPIRequest(input)
    if (res.status < 500 && local) clearBackendUnavailable()
    if (!suppressBackendUnavailableToast && BACKEND_UNAVAILABLE_STATUS.has(res.status) && local) notifyBackendUnavailable()
    if (res.status === 401 && local && res.headers.get('X-Denova-Auth') === 'required') handleRemoteAccessChallenge()
    return res
  } catch (error) {
    if (isTimeoutError(error)) {
      if (!suppressBackendUnavailableToast && isLocalAPIRequest(input)) notifyBackendUnavailable()
      throw timeoutAPIError(input, requestInit.method)
    }
    if (!suppressBackendUnavailableToast && isLocalAPIRequest(input) && !isAbortError(error) && (!(error instanceof Error) || NETWORK_ERR_FRAGMENTS.some((f) => error.message.toLowerCase().includes(f)))) notifyBackendUnavailable()
    if (isAbortError(error)) throw error
    throw new APIError(i18next.t('inlineError.network'), { status: 0, code: 'client.network_error', details: { operation: requestOperation(input, requestInit.method), detail: error instanceof Error ? error.message : '' } })
  }
}

export async function requestJSON<T>(url: string, init?: APIRequestInit): Promise<T> {
  const { timeoutMs: explicitTimeout, ...requestInit } = init ?? {}
  const timeoutMs = explicitTimeout === undefined ? DEFAULT_REQUEST_TIMEOUT_MS : explicitTimeout
  const controller = new AbortController()
  let timedOut = false
  const timer = timeoutMs > 0 ? setTimeout(() => { timedOut = true; controller.abort(new DOMException('Request timed out', 'TimeoutError')) }, timeoutMs) : undefined
  const signal = timeoutMs > 0
    ? (requestInit.signal ? AbortSignal.any([controller.signal, requestInit.signal]) : controller.signal)
    : requestInit.signal
  try {
    const res = await fetchAPI(url, { ...requestInit, signal })
    const data = await parseResponseBody(res, requestInit.method, url)
    if (!res.ok) throw apiErrorFromPayload(res.status, data, res.headers.get(REQUEST_ID_HEADER))
    return data as T
  } catch (error) {
    if (timedOut && !requestInit.signal?.aborted && !(error instanceof APIError && error.code === 'client.timeout')) {
      if (!requestInit.suppressBackendUnavailableToast && isLocalAPIRequest(url)) notifyBackendUnavailable()
      throw timeoutAPIError(url, requestInit.method)
    }
    throw error
  } finally { if (timer !== undefined) clearTimeout(timer) }
}

export const sendJSON = <T,>(url: string, method: 'POST' | 'PUT' | 'PATCH' | 'DELETE', body?: unknown, init?: APIRequestInit) =>
  requestJSON<T>(url, { ...init, method, headers: body !== undefined ? { ...jsonHeaders, ...init?.headers } : init?.headers, body: body !== undefined ? JSON.stringify(body) : undefined })

async function parseErrorPayload(res: Response): Promise<Record<string, unknown>> {
  const text = await res.text()
  if (!text) return {}
  try { return JSON.parse(text) as Record<string, unknown> } catch { return { error: text } }
}

async function parseResponseBody(res: Response, method: string | undefined, url: string): Promise<Record<string, unknown>> {
  const text = await res.text()
  if (!text.trim()) return {}
  try { return JSON.parse(text) as Record<string, unknown> } catch {
    if (!res.ok) return { error: text }
    const contentType = res.headers.get('Content-Type')?.trim()
    throw new APIError(i18next.t('inlineError.invalidResponse'), {
      status: res.status,
      code: 'client.invalid_json_response',
      requestID: res.headers.get(REQUEST_ID_HEADER)?.trim() || undefined,
      details: { operation: requestOperation(url, method), ...(contentType ? { detail: contentType } : {}) },
    })
  }
}

export const responseAPIError = async (res: Response) => apiErrorFromPayload(res.status, await parseErrorPayload(res), res.headers.get(REQUEST_ID_HEADER))

function apiErrorFromPayload(status: number, payload: Record<string, unknown>, responseRequestID?: string | null): APIError {
  return new APIError(typeof payload.error === 'string' && payload.error ? payload.error : `HTTP ${status}`, {
    status, code: typeof payload.code === 'string' && payload.code ? payload.code : undefined,
    details: payload.details && typeof payload.details === 'object' && !Array.isArray(payload.details) ? payload.details as Record<string, unknown> : undefined,
    requestID: responseRequestID?.trim() || (typeof payload.request_id === 'string' ? payload.request_id.trim() : '') || undefined, payload,
  })
}

/** Keeps localized UI copy while retaining the server correlation ID for support. */
export function withErrorLogID(message: string, source: unknown): string {
  const requestID = requestIDFromError(source)
  if (source && typeof source === 'object') {
    const value = source as Record<string, unknown>
    if (value.code || value.details) return errorMessage({ ...value, summary: message, requestID })
  }
  return requestID && !message.includes(requestID) ? `${message} · ${i18next.t('common.logId')}: ${requestID}` : message
}

function requestIDFromError(source: unknown, seen = new Set<object>()): string | undefined {
  if (typeof source === 'string') return source.match(/(?:日志\s*ID(?:\s*\/\s*Log\s*ID)?|Log\s*ID|request_id)\s*[:=]\s*([A-Za-z0-9][A-Za-z0-9._:-]*)/i)?.[1]
  if (!source || typeof source !== 'object' || seen.has(source)) return undefined
  seen.add(source)
  const record = source as Record<string, unknown>
  for (const key of ['requestID', 'requestId', 'request_id', 'logID', 'logId', 'log_id']) if (typeof record[key] === 'string' && (record[key] as string).trim()) return (record[key] as string).trim()
  for (const key of ['message', 'payload', 'details', 'cause']) { const id = requestIDFromError(record[key], seen); if (id) return id }
  return undefined
}

export async function readErrorMessage(res: Response): Promise<string> {
  if (BACKEND_UNAVAILABLE_STATUS.has(res.status) && isLocalAPIRequest(res.url || '/api')) notifyBackendUnavailable()
  return (await responseAPIError(res)).message
}

/** Parses the typed Timeline SSE wire protocol with monotonic `id:` sequence numbers. */
export function parseTimelineEventStream(body: ReadableStream<Uint8Array>, options: SSEStreamParseOptions = {}): ReadableStream<TimelineStreamEvent> {
  return parseSSEStream(body, options).pipeThrough(new TransformStream({
    transform(frame, controller) {
      if (!TIMELINE_EVENT_TYPES.has(frame.event as TimelineStreamEvent['event'])) throw new Error(`Unknown timeline stream event: ${frame.event}`)
      const rawSeq = frame.id !== undefined ? Number(frame.id) : undefined
      const seq = rawSeq !== undefined && Number.isSafeInteger(rawSeq) && rawSeq > 0 ? rawSeq : undefined
      controller.enqueue({ event: frame.event as TimelineStreamEvent['event'], ...(seq !== undefined ? { seq } : {}), data: frame.data ? JSON.parse(frame.data) : {} } as TimelineStreamEvent)
    },
  }))
}

export const handleRemoteAccessChallenge = () => { void queryClient.invalidateQueries({ queryKey: ['remote-access'] }) }

function notifyBackendUnavailable(delayMs = 1500) {
  if (backendCheck || document.visibilityState === 'hidden') return
  const controller = new AbortController()
  backendCheck = controller
  if (delayMs <= 0) {
    void checkBackendAvailability(controller)
    return
  }
  backendCheckTimer = setTimeout(() => { void checkBackendAvailability(controller) }, delayMs)
}

function handleVisibilityChange() {
  if (document.visibilityState === 'hidden') {
    cancelPendingBackendCheck()
    return
  }
  if (backendUnavailableShown) notifyBackendUnavailable(0)
}

function handleOnline() {
  if (backendUnavailableShown && document.visibilityState !== 'hidden') notifyBackendUnavailable(0)
}

async function checkBackendAvailability(controller: AbortController) {
  if (backendCheck !== controller) return
  if (document.visibilityState === 'hidden') { cancelPendingBackendCheck(); return }
  const timeout = setTimeout(() => controller.abort(), 5000)
  let failure: unknown
  try {
    const res = await fetch('/api/auth/status', { cache: 'no-store', signal: controller.signal })
    if (backendCheck !== controller) return
    if (res.status < 500) { clearBackendUnavailable(); void queryClient.invalidateQueries({ queryKey: ['remote-access'], predicate: (q) => q.state.status === 'error' }); return }
    failure = `HTTP ${res.status}`
  } catch (error) { failure = error } finally { clearTimeout(timeout) }
  if (backendCheck !== controller) return
  backendCheck = undefined
  if (document.hidden) return
  if (!backendUnavailableShown) console.warn('[api] Backend connection verification failed', failure)
  backendUnavailableShown = true
  toast.error(i18next.t('common.backendUnavailable.title'), { id: BACKEND_UNAVAILABLE_TOAST_ID, description: i18next.t('common.backendUnavailable.description') })
}

function cancelPendingBackendCheck() {
  clearTimeout(backendCheckTimer); backendCheckTimer = undefined
  backendCheck?.abort(); backendCheck = undefined
}

function clearBackendUnavailable() {
  cancelPendingBackendCheck()
  if (backendUnavailableShown) { toast.dismiss(BACKEND_UNAVAILABLE_TOAST_ID); backendUnavailableShown = false }
}

function isLocalAPIRequest(input: RequestInfo | URL): boolean {
  const url = requestURL(input)
  if (!url) return false
  if (url.startsWith('/api')) return true
  if (typeof window === 'undefined') return false
  try { const p = new URL(url, window.location.origin); return p.origin === window.location.origin && p.pathname.startsWith('/api') } catch { return false }
}

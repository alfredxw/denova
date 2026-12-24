import type { SSEEvent } from './types'

export const SSE_HEADER_TIMEOUT_MS = 20_000
export const SSE_RECONNECT_HEADER_TIMEOUT_MS = 15_000
export const SSE_HEARTBEAT_INTERVAL_MS = 15_000
export const SSE_STALE_TIMEOUT_MS = 45_000
const SSE_WAKE_GRACE_MS = 3_000
const SSE_WAKE_HEARTBEAT_DEADLINE_MS = SSE_HEARTBEAT_INTERVAL_MS + SSE_WAKE_GRACE_MS

/** Signals that an SSE connection stopped delivering events or server heartbeats. */
export class SSEStreamStaleError extends Error {
  constructor(message = 'SSE stream stalled without heartbeat') { super(message); this.name = 'SSEStreamStaleError' }
}
export const isSSEStreamStaleError = (error: unknown): boolean =>
  error instanceof SSEStreamStaleError || (error instanceof Error && error.name === 'SSEStreamStaleError')

export interface SSEStreamParseOptions {
  onActivity?: () => void; staleTimeoutMs?: number; onStale?: (error: SSEStreamStaleError) => void
  onWakeReady?: (triggerWake: (graceMs?: number) => void) => void; onClose?: () => void
}
export interface SSEConnectionScope {
  signal: AbortSignal; markHeadersReceived: () => void; abortStale: (error: SSEStreamStaleError) => void; cleanup: () => void
}

/** Bounds SSE response-header establishment while sharing one transport abort controller. */
export function createSSEConnectionScope(options: { headerTimeoutMs?: number; signal?: AbortSignal } = {}): SSEConnectionScope {
  const controller = new AbortController()
  let headerTimer: ReturnType<typeof globalThis.setTimeout> | undefined, cleanedUp = false
  const clearHeaderTimer = () => { if (headerTimer !== undefined) { globalThis.clearTimeout(headerTimer); headerTimer = undefined } }
  const onCallerAbort = () => { clearHeaderTimer(); if (!controller.signal.aborted) controller.abort(options.signal?.reason ?? new DOMException('Aborted', 'AbortError')) }
  if (options.signal) {
    if (options.signal.aborted) onCallerAbort()
    else options.signal.addEventListener('abort', onCallerAbort, { once: true })
  }
  if (options.headerTimeoutMs && options.headerTimeoutMs > 0 && !controller.signal.aborted) {
    headerTimer = globalThis.setTimeout(() => { headerTimer = undefined; if (!controller.signal.aborted) controller.abort(new DOMException('Stream attachment timed out', 'TimeoutError')) }, options.headerTimeoutMs)
  }
  const cleanup = () => { if (cleanedUp) return; cleanedUp = true; clearHeaderTimer(); options.signal?.removeEventListener('abort', onCallerAbort) }
  return { signal: controller.signal, markHeadersReceived: clearHeaderTimer, abortStale: (error) => { cleanup(); if (!controller.signal.aborted) controller.abort(error) }, cleanup }
}

/** Parses an SSE byte stream without depending on Window-only APIs. */
export function parseSSEStream<T extends SSEEvent = SSEEvent>(body: ReadableStream<Uint8Array>, options: SSEStreamParseOptions = {}): ReadableStream<T> {
  const reader = body.getReader(), decoder = new TextDecoder(), staleTimeoutMs = options.staleTimeoutMs ?? 0
  let buffer = '', scanOffset = 0, closed = false, cleanedUp = false, watchdogStarted = false
  let lastActivityAt = Date.now(), wakeDeadline: number | null = null
  let watchdogTimer: ReturnType<typeof globalThis.setTimeout> | undefined
  let streamController: ReadableStreamDefaultController<T> | null = null

  const clearWatchdog = () => { if (watchdogTimer !== undefined) { globalThis.clearTimeout(watchdogTimer); watchdogTimer = undefined } }
  const failStale = () => {
    if (closed) return
    closed = true; const err = new SSEStreamStaleError()
    cleanup(); options.onStale?.(err); streamController?.error(err); void reader.cancel(err).catch(() => {})
  }
  const scheduleWatchdog = () => {
    clearWatchdog()
    if (closed || staleTimeoutMs <= 0) return
    const remaining = (wakeDeadline !== null ? Math.min(lastActivityAt + staleTimeoutMs, wakeDeadline) : lastActivityAt + staleTimeoutMs) - Date.now()
    if (remaining <= 0) { failStale(); return }
    watchdogTimer = globalThis.setTimeout(() => { watchdogTimer = undefined; scheduleWatchdog() }, remaining)
  }
  const tightenForWake = (graceMs: number) => {
    if (closed || staleTimeoutMs <= 0) return
    const candidate = Date.now() + Math.max(0, graceMs)
    wakeDeadline = wakeDeadline === null ? candidate : Math.min(wakeDeadline, candidate)
    scheduleWatchdog()
  }
  const handleVisibility = () => { if (typeof document !== 'undefined' && document.visibilityState === 'visible') tightenForWake(Math.max(SSE_WAKE_GRACE_MS, SSE_WAKE_HEARTBEAT_DEADLINE_MS - (Date.now() - lastActivityAt))) }
  const handleOnline = () => tightenForWake(SSE_WAKE_GRACE_MS)
  const cleanup = () => {
    if (cleanedUp) return
    cleanedUp = true; clearWatchdog()
    if (watchdogStarted) {
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', handleVisibility)
      if (typeof window !== 'undefined') window.removeEventListener('online', handleOnline)
    }
    options.onClose?.()
  }
  options.onWakeReady?.((graceMs = SSE_WAKE_GRACE_MS) => tightenForWake(graceMs))

  const enqueueBlocks = (controller: ReadableStreamDefaultController<T>, flushRemainder: boolean) => {
    let enqueued = 0
    for (let b = findSSEBoundary(buffer, scanOffset); b; b = findSSEBoundary(buffer, scanOffset)) {
      const block = buffer.slice(0, b.index); buffer = buffer.slice(b.index + b.length); scanOffset = 0
      if (enqueueSSEBlock(controller, block)) enqueued += 1
    }
    if (flushRemainder) { if (enqueueSSEBlock(controller, buffer)) enqueued += 1; buffer = ''; scanOffset = 0 }
    else scanOffset = Math.max(0, buffer.length - 3)
    return enqueued
  }

  return new ReadableStream<T>({
    async pull(controller) {
      streamController = controller
      if (!watchdogStarted && staleTimeoutMs > 0) {
        watchdogStarted = true; lastActivityAt = Date.now()
        if (typeof document !== 'undefined') document.addEventListener('visibilitychange', handleVisibility)
        if (typeof window !== 'undefined') window.addEventListener('online', handleOnline)
        scheduleWatchdog()
      }
      while (true) {
        let result: ReadableStreamReadResult<Uint8Array>
        try { result = await reader.read() } catch (error) { cleanup(); if (closed) return; closed = true; throw error }
        if (closed) return
        if (result.done) { closed = true; cleanup(); buffer += decoder.decode(); enqueueBlocks(controller, true); controller.close(); reader.releaseLock(); return }
        if (result.value?.byteLength) { lastActivityAt = Date.now(); wakeDeadline = null; options.onActivity?.() }
        buffer += decoder.decode(result.value, { stream: true })
        if (enqueueBlocks(controller, false) > 0) return
      }
    },
    async cancel(reason) {
      closed = true; cleanup()
      try { await reader.cancel(reason) } finally { try { reader.releaseLock() } catch { /* already released */ } }
    },
  })
}

function findSSEBoundary(value: string, fromIndex: number): { index: number; length: number } | null {
  let best: { index: number; length: number } | null = null
  for (const sep of ['\n\n', '\r\r', '\r\n\r\n']) {
    const index = value.indexOf(sep, fromIndex)
    if (index >= 0 && (!best || index < best.index)) best = { index, length: sep.length }
  }
  return best
}

function enqueueSSEBlock<T extends SSEEvent>(controller: ReadableStreamDefaultController<T>, block: string) {
  if (!block.trim()) return false
  let id: string | undefined, event = ''
  const data: string[] = []
  for (const line of block.split(/\r\n|\r|\n/)) {
    if (!line || line.startsWith(':')) continue
    const sep = line.indexOf(':'), field = sep >= 0 ? line.slice(0, sep) : line, raw = sep >= 0 ? line.slice(sep + 1) : '', val = raw.startsWith(' ') ? raw.slice(1) : raw
    if (field === 'id') id = val
    else if (field === 'event') event = val
    else if (field === 'data') data.push(val)
  }
  if (!event) return false
  controller.enqueue({ ...(id === undefined ? {} : { id }), event, data: data.join('\n') } as T)
  return true
}

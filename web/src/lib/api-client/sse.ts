import type { SSEEvent } from './types'

export const SSE_HEADER_TIMEOUT_MS = 20_000
export const SSE_RECONNECT_HEADER_TIMEOUT_MS = 15_000
export const SSE_HEARTBEAT_INTERVAL_MS = 15_000
export const SSE_STALE_TIMEOUT_MS = 45_000
const SSE_WAKE_GRACE_MS = 3_000
const SSE_WAKE_HEARTBEAT_DEADLINE_MS = SSE_HEARTBEAT_INTERVAL_MS + SSE_WAKE_GRACE_MS

/** Signals that an SSE connection stopped delivering events or server heartbeats. */
export class SSEStreamStaleError extends Error {
  constructor(message = 'SSE stream stalled without heartbeat') {
    super(message)
    this.name = 'SSEStreamStaleError'
  }
}

export function isSSEStreamStaleError(error: unknown): boolean {
  return error instanceof SSEStreamStaleError || (error instanceof Error && error.name === 'SSEStreamStaleError')
}

export interface SSEStreamParseOptions {
  /** Invoked whenever any wire bytes arrive, including SSE comment heartbeats. */
  onActivity?: () => void
  /** Enables a read-inactivity watchdog and foreground/online wakeup probe when > 0. */
  staleTimeoutMs?: number
  /** Invoked when the stream stalls so the caller can abort the underlying HTTP request. */
  onStale?: (error: SSEStreamStaleError) => void
  /** Exposes an external wakeup trigger for environments without window/document (e.g. SharedWorker). */
  onWakeReady?: (triggerWake: (graceMs?: number) => void) => void
  /** Invoked once when the stream closes, cancels, or errors. */
  onClose?: () => void
}

export interface SSEConnectionScope {
  /** Signal passed to fetch(); aborted on caller cancel, header timeout, or stale stream. */
  signal: AbortSignal
  /** Clears the response-header timeout once HTTP headers arrive. */
  markHeadersReceived: () => void
  /** Aborts the underlying transport after the liveness watchdog detects a stalled stream. */
  abortStale: (error: SSEStreamStaleError) => void
  /** Releases header timers and caller signal listeners. */
  cleanup: () => void
}

/** Bounds SSE response-header establishment while letting caller cancellation and
 * post-header liveness detection share a single transport abort controller. */
export function createSSEConnectionScope(options: {
  headerTimeoutMs?: number
  signal?: AbortSignal
} = {}): SSEConnectionScope {
  const controller = new AbortController()
  let headerTimer: ReturnType<typeof globalThis.setTimeout> | undefined
  let cleanedUp = false

  const clearHeaderTimer = () => {
    if (headerTimer !== undefined) {
      globalThis.clearTimeout(headerTimer)
      headerTimer = undefined
    }
  }

  const onCallerAbort = () => {
    clearHeaderTimer()
    if (!controller.signal.aborted) {
      controller.abort(options.signal?.reason ?? new DOMException('Aborted', 'AbortError'))
    }
  }

  if (options.signal) {
    if (options.signal.aborted) {
      onCallerAbort()
    } else {
      options.signal.addEventListener('abort', onCallerAbort, { once: true })
    }
  }

  if (options.headerTimeoutMs && options.headerTimeoutMs > 0 && !controller.signal.aborted) {
    headerTimer = globalThis.setTimeout(() => {
      headerTimer = undefined
      if (!controller.signal.aborted) {
        controller.abort(new DOMException('Stream attachment timed out', 'TimeoutError'))
      }
    }, options.headerTimeoutMs)
  }

  const cleanup = () => {
    if (cleanedUp) return
    cleanedUp = true
    clearHeaderTimer()
    options.signal?.removeEventListener('abort', onCallerAbort)
  }

  return {
    signal: controller.signal,
    markHeadersReceived: clearHeaderTimer,
    abortStale: (error) => {
      cleanup()
      if (!controller.signal.aborted) controller.abort(error)
    },
    cleanup,
  }
}

/** Parses an SSE byte stream without depending on Window-only APIs. */
export function parseSSEStream<T extends SSEEvent = SSEEvent>(
  body: ReadableStream<Uint8Array>,
  options: SSEStreamParseOptions = {},
): ReadableStream<T> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  const staleTimeoutMs = options.staleTimeoutMs ?? 0
  let buffer = ''
  let scanOffset = 0
  let closed = false
  let cleanedUp = false
  let watchdogStarted = false
  let lastActivityAt = Date.now()
  let wakeDeadline: number | null = null
  let watchdogTimer: ReturnType<typeof globalThis.setTimeout> | undefined
  let streamController: ReadableStreamDefaultController<T> | null = null

  const clearWatchdogTimer = () => {
    if (watchdogTimer !== undefined) {
      globalThis.clearTimeout(watchdogTimer)
      watchdogTimer = undefined
    }
  }

  const cleanup = () => {
    if (cleanedUp) return
    cleanedUp = true
    clearWatchdogTimer()
    if (watchdogStarted) {
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibilityChange)
      }
      if (typeof window !== 'undefined') {
        window.removeEventListener('online', handleOnline)
      }
    }
    options.onClose?.()
  }

  const failStale = () => {
    if (closed) return
    closed = true
    const staleError = new SSEStreamStaleError()
    cleanup()
    options.onStale?.(staleError)
    streamController?.error(staleError)
    void reader.cancel(staleError).catch(() => {})
  }

  const scheduleWatchdog = () => {
    clearWatchdogTimer()
    if (closed || staleTimeoutMs <= 0) return
    const normalDeadline = lastActivityAt + staleTimeoutMs
    const targetDeadline = wakeDeadline !== null ? Math.min(normalDeadline, wakeDeadline) : normalDeadline
    const remaining = targetDeadline - Date.now()
    if (remaining <= 0) {
      failStale()
      return
    }
    watchdogTimer = globalThis.setTimeout(() => {
      watchdogTimer = undefined
      scheduleWatchdog()
    }, remaining)
  }

  const tightenForWake = (graceMs: number) => {
    if (closed || staleTimeoutMs <= 0) return
    const candidate = Date.now() + Math.max(0, graceMs)
    wakeDeadline = wakeDeadline === null ? candidate : Math.min(wakeDeadline, candidate)
    scheduleWatchdog()
  }

  const handleVisibilityChange = () => {
    if (typeof document === 'undefined' || document.visibilityState !== 'visible') return
    const elapsed = Date.now() - lastActivityAt
    tightenForWake(Math.max(SSE_WAKE_GRACE_MS, SSE_WAKE_HEARTBEAT_DEADLINE_MS - elapsed))
  }

  const handleOnline = () => {
    tightenForWake(SSE_WAKE_GRACE_MS)
  }

  options.onWakeReady?.((graceMs = SSE_WAKE_GRACE_MS) => {
    tightenForWake(graceMs)
  })

  const startWatchdog = (controller: ReadableStreamDefaultController<T>) => {
    streamController = controller
    if (watchdogStarted || staleTimeoutMs <= 0) return
    watchdogStarted = true
    lastActivityAt = Date.now()
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('online', handleOnline)
    }
    scheduleWatchdog()
  }

  const markActivity = () => {
    lastActivityAt = Date.now()
    wakeDeadline = null
    options.onActivity?.()
  }

  return new ReadableStream<T>({
    async pull(controller) {
      startWatchdog(controller)
      while (true) {
        let result: ReadableStreamReadResult<Uint8Array>
        try {
          result = await reader.read()
        } catch (error) {
          cleanup()
          if (closed) return
          closed = true
          throw error
        }
        if (closed) return
        const { done, value } = result
        if (done) {
          closed = true
          cleanup()
          buffer += decoder.decode()
          enqueueSSEBlocks(controller, true)
          controller.close()
          reader.releaseLock()
          return
        }
        if (value && value.byteLength > 0) {
          markActivity()
        }
        buffer += decoder.decode(value, { stream: true })
        if (enqueueSSEBlocks(controller, false) > 0) return
      }
    },
    async cancel(reason) {
      closed = true
      cleanup()
      try {
        await reader.cancel(reason)
      } finally {
        try {
          reader.releaseLock()
        } catch {
          // Reader lock may already be released on error or teardown.
        }
      }
    },
  })

  function enqueueSSEBlocks(controller: ReadableStreamDefaultController<T>, flushRemainder: boolean) {
    let enqueued = 0
    while (true) {
      const boundary = findSSEBoundary(buffer, scanOffset)
      if (!boundary) break
      const block = buffer.slice(0, boundary.index)
      buffer = buffer.slice(boundary.index + boundary.length)
      scanOffset = 0
      if (enqueueSSEBlock(controller, block)) enqueued += 1
    }
    if (flushRemainder) {
      if (enqueueSSEBlock(controller, buffer)) enqueued += 1
      buffer = ''
      scanOffset = 0
    } else {
      // Only rescan the suffix that can contain a separator split across chunks.
      scanOffset = Math.max(0, buffer.length - 3)
    }
    return enqueued
  }
}

function findSSEBoundary(value: string, fromIndex: number): { index: number; length: number } | null {
  const lineFeed = value.indexOf('\n\n', fromIndex)
  const carriageReturn = value.indexOf('\r\r', fromIndex)
  const crlf = value.indexOf('\r\n\r\n', fromIndex)
  const candidates = [
    lineFeed >= 0 ? { index: lineFeed, length: 2 } : null,
    carriageReturn >= 0 ? { index: carriageReturn, length: 2 } : null,
    crlf >= 0 ? { index: crlf, length: 4 } : null,
  ].filter((candidate): candidate is { index: number; length: number } => candidate !== null)
  if (candidates.length === 0) return null
  return candidates.reduce((earliest, candidate) => candidate.index < earliest.index ? candidate : earliest)
}

function enqueueSSEBlock<T extends SSEEvent>(controller: ReadableStreamDefaultController<T>, block: string) {
  if (!block.trim()) return false
  let id: string | undefined
  let event = ''
  const data: string[] = []
  for (const line of block.split(/\r\n|\r|\n/)) {
    if (!line || line.startsWith(':')) continue
    const separator = line.indexOf(':')
    const field = separator >= 0 ? line.slice(0, separator) : line
    const rawValue = separator >= 0 ? line.slice(separator + 1) : ''
    const value = rawValue.startsWith(' ') ? rawValue.slice(1) : rawValue
    if (field === 'id') id = value
    else if (field === 'event') event = value
    else if (field === 'data') data.push(value)
  }
  if (!event) return false
  controller.enqueue({ ...(id === undefined ? {} : { id }), event, data: data.join('\n') } as T)
  return true
}

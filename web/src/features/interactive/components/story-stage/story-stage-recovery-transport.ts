import type { ActiveInteractiveChat } from '../../api'

const INITIAL_RECONNECT_DELAY_MS = 1_000
const MAX_RECONNECT_DELAY_MS = 15_000

/** Capped jittered exponential backoff shared by game stream reconnect loops. */
export function storyReconnectDelayMs(attempt: number) {
  const step = Math.max(0, Math.min(4, attempt))
  return Math.min(MAX_RECONNECT_DELAY_MS, Math.round(INITIAL_RECONNECT_DELAY_MS * 2 ** step * (0.75 + Math.random() * 0.5)))
}

/** Waits for a capped backoff timer or an earlier user/network/custom wakeup signal. */
export function waitForStoryStageReconnect(
  signal: AbortSignal,
  isDisposed: () => boolean,
  attempt = 0,
  wakeupEvent?: { name: string; match: (event: Event) => boolean },
) {
  if (signal.aborted || isDisposed()) return Promise.reject(signal.reason || new DOMException('Aborted', 'AbortError'))
  return new Promise<void>((resolve, reject) => {
    const cleanup = () => {
      clearTimeout(timer)
      window.removeEventListener('online', resume)
      window.removeEventListener('focus', resume)
      document.removeEventListener('visibilitychange', resumeWhenVisible)
      if (wakeupEvent) window.removeEventListener(wakeupEvent.name, resumeOnWakeup)
      signal.removeEventListener('abort', abort)
    }
    const resume = () => {
      cleanup()
      if (signal.aborted || isDisposed()) reject(signal.reason || new DOMException('Aborted', 'AbortError'))
      else resolve()
    }
    const resumeWhenVisible = () => { if (document.visibilityState === 'visible') resume() }
    const resumeOnWakeup = (event: Event) => { if (wakeupEvent?.match(event)) resume() }
    const abort = () => { cleanup(); reject(signal.reason || new DOMException('Aborted', 'AbortError')) }
    const timer = setTimeout(resume, storyReconnectDelayMs(attempt))
    window.addEventListener('online', resume, { once: true })
    window.addEventListener('focus', resume, { once: true })
    document.addEventListener('visibilitychange', resumeWhenVisible)
    if (wakeupEvent) window.addEventListener(wakeupEvent.name, resumeOnWakeup)
    signal.addEventListener('abort', abort, { once: true })
  })
}

export function isRetryableStoryStageObservationError(error: unknown) {
  if (!error || typeof error !== 'object') return true
  const status = Number((error as { status?: unknown }).status)
  return !Number.isFinite(status) || status < 400 || status >= 500 || isStoryStageProjectionRefreshError(error)
}

export function isStoryStageProjectionRefreshError(error: unknown) {
  if (!error || typeof error !== 'object') return false
  const code = (error as { code?: unknown }).code
  return code === 'agent_runtime.rehydrate_required'
    || code === 'agent_runtime.recovery_changed'
    || code === 'agent_runtime.stream_attached'
}

export function storyStageProjectionFingerprint(active: ActiveInteractiveChat) {
  return JSON.stringify([
    active.task_id || '',
    active.active_operation_id || '',
    active.recovery_paused === true,
    active.pending_interruption_id || '',
    active.recovery_actions || [],
  ])
}

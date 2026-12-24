import { toast } from '@/lib/toast'
import { errorMessage } from '@/lib/error-diagnostics'
import { reportClientError } from '@/features/analytics/api'

const RUNTIME_LOG_KEY = 'nova.runtime.logs'
const MAX_LOGS = 80
const RESIZE_OBSERVER_NOISE = new Set([
  'ResizeObserver loop completed with undelivered notifications.',
  'ResizeObserver loop limit exceeded',
])

type RuntimeLogType = 'react_error' | 'window_error' | 'unhandled_rejection' | 'white_screen' | 'startup'

export interface RuntimeLogEntry {
  type: RuntimeLogType; message: string; reason: string; stack?: string; componentStack?: string
  url: string; userAgent: string; timestamp: string
}

/** Records frontend runtime anomalies to console and localStorage for crash/white-screen diagnostics. */
export function recordRuntimeLog(entry: Omit<RuntimeLogEntry, 'url' | 'userAgent' | 'timestamp'>) {
  void reportClientError(entry.type).catch(() => {})
  const fullEntry: RuntimeLogEntry = { ...entry, url: window.location.href, userAgent: window.navigator.userAgent, timestamp: new Date().toISOString() }
  console.error('[nova-runtime]', fullEntry)
  if (entry.type === 'window_error' || entry.type === 'unhandled_rejection' || entry.type === 'white_screen') {
    toast.error(errorMessage({
      message: entry.message, code: `client.${entry.type}`,
      details: { operation: `ui.${entry.type}`, detail: entry.stack?.split('\n').slice(1, 3).join('\n') },
    }), { id: `runtime-${entry.type}` })
  }
  try {
    const raw = window.localStorage.getItem(RUNTIME_LOG_KEY)
    const prev = raw ? (JSON.parse(raw) as unknown) : []
    window.localStorage.setItem(RUNTIME_LOG_KEY, JSON.stringify([...(Array.isArray(prev) ? prev : []), fullEntry].slice(-MAX_LOGS)))
  } catch (error) {
    console.error('[nova-runtime] Failed to write the local log', error)
  }
}

export function normalizeRuntimeError(error: unknown) {
  if (error instanceof Error) return { message: error.message || error.name, stack: error.stack }
  if (typeof error === 'string') return { message: error }
  try { return { message: JSON.stringify(error) } } catch { return { message: String(error) } }
}

export function installGlobalRuntimeLoggers() {
  window.addEventListener('error', (event) => {
    if (RESIZE_OBSERVER_NOISE.has(event.message)) return
    const normalized = normalizeRuntimeError(event.error || event.message)
    recordRuntimeLog({ type: 'window_error', message: normalized.message, reason: `${event.filename || 'unknown'}:${event.lineno || 0}:${event.colno || 0}`, stack: normalized.stack })
  })
  window.addEventListener('unhandledrejection', (event) => {
    const normalized = normalizeRuntimeError(event.reason)
    recordRuntimeLog({ type: 'unhandled_rejection', message: normalized.message, reason: 'Unhandled Promise rejection', stack: normalized.stack })
  })
}

export function scheduleWhiteScreenCheck(root: HTMLElement | null) {
  window.setTimeout(() => {
    const reason = !root ? 'root element missing'
      : !root.innerHTML.trim() ? 'root element empty'
      : (() => {
        const rect = root.getBoundingClientRect()
        if (rect.width === 0 || rect.height === 0) return `root size invalid width=${rect.width} height=${rect.height}`
        const style = window.getComputedStyle(root)
        if (style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') {
          return `root hidden display=${style.display} visibility=${style.visibility} opacity=${style.opacity}`
        }
        return root.querySelector('[data-nova-app-shell="true"]') ? '' : 'App shell not mounted'
      })()
    if (reason) recordRuntimeLog({ type: 'white_screen', message: 'Frontend white screen detected', reason })
  }, 3000)
}

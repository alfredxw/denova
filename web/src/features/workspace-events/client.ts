import type { WorkspaceChangeEvent, WorkspaceFileChange, WorkspaceFileChangeType } from '@/features/changes/types'
import { isProjectChangeForProject } from '@/features/changes/types'
import { handleRemoteAccessChallenge } from '@/lib/api-client/client'
import { createSSEConnectionScope, parseSSEStream, SSE_RECONNECT_HEADER_TIMEOUT_MS, SSE_STALE_TIMEOUT_MS } from '@/lib/api-client/sse'
import type { SSEEvent } from '@/lib/api-client/types'

const INITIAL_DELAY_MS = 250
const MAX_DELAY_MS = 5_000
const CHANGE_TYPES = new Set<WorkspaceFileChangeType>(['added', 'updated', 'deleted'])

type StreamHTTPError = Error & { status: number; authRequired: boolean }
const makeHTTPError = (status: number, authRequired: boolean): StreamHTTPError =>
  Object.assign(new Error(`Project event stream returned HTTP ${status}`), { status, authRequired })
const isHTTPError = (err: unknown): err is StreamHTTPError => err instanceof Error && 'status' in err && 'authRequired' in err

/** Subscribes a mounted page to the project file-change SSE stream with backoff reconnect and clean teardown. */
export function subscribeProjectFileEvents(projectId: string, onChange: (event: WorkspaceChangeEvent) => void | Promise<void>): () => void {
  let disposed = false, suspended = false, consuming = false
  let queued: WorkspaceChangeEvent | null = null
  let controller: AbortController | null = null
  let activeReader: ReadableStreamDefaultReader<SSEEvent> | null = null
  const active = () => !disposed && !suspended
  const resync = (): WorkspaceChangeEvent => ({ project_id: projectId, source: 'direct-sse', resync: true, changes: [] })

  const enqueue = (event: WorkspaceChangeEvent) => {
    if (disposed) return
    if (consuming) { queued = resync(); return }
    consuming = true
    void (async () => {
      for (let next: WorkspaceChangeEvent | null = event; next && !disposed; next = queued, queued = null) {
        try { await onChange(next) } catch (error) { console.warn('[workspace-events/client.ts] Project event consumer failed', { projectId, error }) }
      }
      consuming = false
    })()
  }

  const stop = () => {
    controller?.abort(); controller = null
    const reader = activeReader; activeReader = null
    if (reader) void reader.cancel().catch(() => {})
  }

  const observe = async (signal: AbortSignal) => {
    let delay = INITIAL_DELAY_MS
    let hasConnectedOnce = false
    while (active() && !signal.aborted) {
      let reader: ReadableStreamDefaultReader<SSEEvent> | null = null
      try {
        const stream = await openStream(projectId, signal)
        if (!active() || signal.aborted) { await stream.cancel(); return }
        if (hasConnectedOnce) enqueue(resync())
        hasConnectedOnce = true
        delay = INITIAL_DELAY_MS
        reader = activeReader = stream.getReader()
        for (let chunk = await reader.read(); !chunk.done && active() && !signal.aborted; chunk = await reader.read()) {
          const event = parseWorkspaceChangeSSE(chunk.value)
          if (event && isProjectChangeForProject(event, projectId)) enqueue(event)
        }
      } catch (error) {
        if (!active() || signal.aborted) return
        if (isHTTPError(error) && error.status === 404) { console.warn('[workspace-events/client.ts] Project no longer exists; stopping event stream', { projectId }); return }
        if (isHTTPError(error) && error.status === 401 && error.authRequired) { handleRemoteAccessChallenge(); return }
        console.warn('[workspace-events/client.ts] Project event stream disconnected; retrying', { projectId, error })
      } finally {
        if (reader) {
          if (activeReader === reader) activeReader = null
          try { reader.releaseLock() } catch { /* already released during teardown */ }
        }
      }
      if (!active() || signal.aborted) return
      await new Promise<void>(resolve => {
        const done = () => { globalThis.clearTimeout(timer); signal.removeEventListener('abort', done); resolve() }
        const timer = globalThis.setTimeout(done, delay)
        signal.addEventListener('abort', done, { once: true })
      })
      delay = Math.min(delay * 2, MAX_DELAY_MS)
    }
  }

  const start = () => { if (active()) { stop(); controller = new AbortController(); void observe(controller.signal) } }
  const onPageHide = (e: PageTransitionEvent) => { if (!disposed) { if (e.persisted) { suspended = true; stop() } else dispose() } }
  const onPageShow = (e: PageTransitionEvent) => { if (!disposed && suspended && e.persisted) { suspended = false; start(); enqueue(resync()) } }
  const dispose = () => {
    if (disposed) return
    disposed = true; suspended = false
    window.removeEventListener('pagehide', onPageHide)
    window.removeEventListener('pageshow', onPageShow)
    stop()
  }

  start()
  window.addEventListener('pagehide', onPageHide)
  window.addEventListener('pageshow', onPageShow)
  return dispose
}

async function openStream(projectId: string, signal: AbortSignal): Promise<ReadableStream<SSEEvent>> {
  const conn = createSSEConnectionScope({ headerTimeoutMs: SSE_RECONNECT_HEADER_TIMEOUT_MS, signal })
  try {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/events`, {
      headers: { Accept: 'text/event-stream' }, credentials: 'same-origin', signal: conn.signal,
    })
    conn.markHeadersReceived()
    if (!res.ok) throw makeHTTPError(res.status, res.headers.get('X-Denova-Auth') === 'required')
    if (!res.body) throw new Error('Project event stream has no response body')
    return parseSSEStream(res.body, { staleTimeoutMs: SSE_STALE_TIMEOUT_MS, onStale: conn.abortStale, onClose: conn.cleanup })
  } catch (error) { conn.cleanup(); throw error }
}

function parseWorkspaceChangeSSE(event: SSEEvent): WorkspaceChangeEvent | null {
  if (event.event !== 'workspace-change') return null
  let value: unknown
  try { value = JSON.parse(event.data) } catch (error) {
    console.warn('[workspace-events/client.ts] ignored malformed workspace event JSON', { error }); return null
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const raw = value as Record<string, unknown>
  if (typeof raw.project_id !== 'string' || !raw.project_id || typeof raw.workspace !== 'string') return null
  const changes: WorkspaceFileChange[] = Array.isArray(raw.changes)
    ? raw.changes.flatMap(item => {
      if (!item || typeof item !== 'object' || Array.isArray(item)) return []
      const { path, type } = item as Record<string, unknown>
      return typeof path === 'string' && path && CHANGE_TYPES.has(type as WorkspaceFileChangeType) ? [{ path, type: type as WorkspaceFileChangeType }] : []
    }) : []
  const rawPaths = Array.isArray(raw.paths) ? raw.paths.filter((p): p is string => typeof p === 'string' && p.length > 0) : []
  const paths = [...new Set([...rawPaths, ...changes.map(c => c.path)])]
  return {
    project_id: raw.project_id, workspace: raw.workspace,
    source: typeof raw.source === 'string' ? raw.source : undefined,
    resync: raw.resync === true, changes, ...(paths.length ? { paths } : {}),
  }
}

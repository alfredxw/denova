import type { WorkspaceChangeEvent, WorkspaceFileChange, WorkspaceFileChangeType } from '@/features/changes/types'
import { isProjectChangeForProject } from '@/features/changes/types'
import { handleRemoteAccessChallenge } from '@/lib/api-client/client'
import {
  createSSEConnectionScope,
  parseSSEStream,
  SSE_RECONNECT_HEADER_TIMEOUT_MS,
  SSE_STALE_TIMEOUT_MS,
} from '@/lib/api-client/sse'
import type { SSEEvent } from '@/lib/api-client/types'

const INITIAL_RECONNECT_DELAY_MS = 250
const MAX_RECONNECT_DELAY_MS = 5_000
const WORKSPACE_CHANGE_TYPES = new Set<WorkspaceFileChangeType>(['added', 'updated', 'deleted'])

class StreamHTTPError extends Error {
  readonly status: number
  readonly authRequired: boolean
  constructor(status: number, authRequired: boolean) {
    super(`Project event stream returned HTTP ${status}`)
    this.status = status
    this.authRequired = authRequired
  }
}

/** Subscribes a mounted page to the project file-change SSE stream with backoff reconnect and clean teardown. */
export function subscribeProjectFileEvents(
  projectId: string,
  onChange: (event: WorkspaceChangeEvent) => void | Promise<void>,
): () => void {
  let disposed = false
  let suspended = false
  let consuming = false
  let queuedEvent: WorkspaceChangeEvent | null = null
  let streamController: AbortController | null = null
  let activeReader: ReadableStreamDefaultReader<SSEEvent> | null = null

  const resyncEvent = (): WorkspaceChangeEvent => ({
    project_id: projectId,
    source: 'direct-sse',
    resync: true,
    changes: [],
  })

  const consume = async (first: WorkspaceChangeEvent) => {
    consuming = true
    let next: WorkspaceChangeEvent | null = first
    while (next && !disposed) {
      try {
        await onChange(next)
      } catch (error) {
        console.warn('[workspace-events/client.ts] Project event consumer failed', { projectId, error })
      }
      next = queuedEvent
      queuedEvent = null
    }
    consuming = false
  }

  const enqueue = (event: WorkspaceChangeEvent) => {
    if (disposed) return
    if (!consuming) {
      void consume(event)
      return
    }
    // File events are invalidation hints; one canonical resync safely replaces bursts while refreshing.
    queuedEvent = resyncEvent()
  }

  const stopStream = () => {
    streamController?.abort()
    streamController = null
    const reader = activeReader
    activeReader = null
    if (reader) void reader.cancel().catch(() => {})
  }

  const startStream = () => {
    if (disposed || suspended) return
    stopStream()
    const controller = new AbortController()
    streamController = controller
    void observe(controller.signal)
  }

  const observe = async (signal: AbortSignal) => {
    let delay = INITIAL_RECONNECT_DELAY_MS
    while (!disposed && !suspended && !signal.aborted) {
      let reader: ReadableStreamDefaultReader<SSEEvent> | null = null
      try {
        const stream = await openProjectEventStream(projectId, signal)
        if (signal.aborted || disposed || suspended) {
          await stream.cancel()
          return
        }
        delay = INITIAL_RECONNECT_DELAY_MS
        reader = stream.getReader()
        activeReader = reader
        while (!disposed && !suspended && !signal.aborted) {
          const { done, value } = await reader.read()
          if (done) break
          const event = parseWorkspaceChangeSSE(value)
          if (event && isProjectChangeForProject(event, projectId)) enqueue(event)
        }
      } catch (error) {
        if (disposed || suspended || signal.aborted) return
        if (error instanceof StreamHTTPError && error.status === 404) {
          console.warn('[workspace-events/client.ts] Project no longer exists; stopping event stream', { projectId })
          return
        }
        if (error instanceof StreamHTTPError && error.status === 401 && error.authRequired) {
          handleRemoteAccessChallenge()
          return
        }
        console.warn('[workspace-events/client.ts] Project event stream disconnected; retrying', { projectId, error })
      } finally {
        if (reader) {
          if (activeReader === reader) activeReader = null
          try { reader.releaseLock() } catch { /* already released during teardown */ }
        }
      }
      if (disposed || suspended || signal.aborted) return
      await waitForReconnect(delay, signal)
      delay = Math.min(delay * 2, MAX_RECONNECT_DELAY_MS)
    }
  }

  const handlePageHide = (event: PageTransitionEvent) => {
    if (disposed) return
    if (event.persisted) {
      suspended = true
      stopStream()
      return
    }
    dispose()
  }

  const handlePageShow = (event: PageTransitionEvent) => {
    if (disposed || !suspended || !event.persisted) return
    suspended = false
    startStream()
    enqueue(resyncEvent())
  }

  const dispose = () => {
    if (disposed) return
    disposed = true
    suspended = false
    window.removeEventListener('pagehide', handlePageHide)
    window.removeEventListener('pageshow', handlePageShow)
    stopStream()
  }

  startStream()
  window.addEventListener('pagehide', handlePageHide)
  window.addEventListener('pageshow', handlePageShow)
  return dispose
}

async function openProjectEventStream(projectId: string, signal: AbortSignal): Promise<ReadableStream<SSEEvent>> {
  const connection = createSSEConnectionScope({ headerTimeoutMs: SSE_RECONNECT_HEADER_TIMEOUT_MS, signal })
  try {
    const response = await fetch(`/api/projects/${encodeURIComponent(projectId)}/events`, {
      headers: { Accept: 'text/event-stream' },
      credentials: 'same-origin',
      signal: connection.signal,
    })
    connection.markHeadersReceived()
    if (!response.ok) {
      connection.cleanup()
      throw new StreamHTTPError(response.status, response.headers.get('X-Denova-Auth') === 'required')
    }
    if (!response.body) {
      connection.cleanup()
      throw new Error('Project event stream has no response body')
    }
    return parseSSEStream(response.body, {
      staleTimeoutMs: SSE_STALE_TIMEOUT_MS,
      onStale: connection.abortStale,
      onClose: connection.cleanup,
    })
  } catch (error) {
    connection.cleanup()
    throw error
  }
}

function parseWorkspaceChangeSSE(event: SSEEvent): WorkspaceChangeEvent | null {
  if (event.event !== 'workspace-change') return null
  let value: unknown
  try {
    value = JSON.parse(event.data)
  } catch (error) {
    console.warn('[workspace-events/client.ts] ignored malformed workspace event JSON', { error })
    return null
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const raw = value as Record<string, unknown>
  if (typeof raw.project_id !== 'string' || !raw.project_id || typeof raw.workspace !== 'string') return null

  const changes = Array.isArray(raw.changes)
    ? raw.changes.filter((item): item is WorkspaceFileChange => (
      Boolean(item && typeof item === 'object' && !Array.isArray(item))
      && typeof (item as Record<string, unknown>).path === 'string'
      && Boolean((item as Record<string, unknown>).path)
      && WORKSPACE_CHANGE_TYPES.has((item as Record<string, unknown>).type as WorkspaceFileChangeType)
    )).map(item => ({ path: item.path, type: item.type }))
    : []
  const rawPaths = Array.isArray(raw.paths)
    ? raw.paths.filter((item): item is string => typeof item === 'string' && item.length > 0)
    : []
  const paths = Array.from(new Set([...rawPaths, ...changes.map(c => c.path)]))

  const normalized: WorkspaceChangeEvent = {
    project_id: raw.project_id,
    workspace: raw.workspace,
    source: typeof raw.source === 'string' ? raw.source : undefined,
    resync: raw.resync === true,
    changes,
  }
  if (paths.length > 0) normalized.paths = paths
  return normalized
}

function waitForReconnect(delay: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve()
  return new Promise(resolve => {
    const finish = () => {
      globalThis.clearTimeout(timer)
      signal.removeEventListener('abort', finish)
      resolve()
    }
    const timer = globalThis.setTimeout(finish, delay)
    signal.addEventListener('abort', finish, { once: true })
  })
}

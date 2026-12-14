import {
  createSSEConnectionScope,
  parseSSEStream,
  SSE_RECONNECT_HEADER_TIMEOUT_MS,
  SSE_STALE_TIMEOUT_MS,
} from '@/lib/api-client/sse'

import { ProjectEventStreamHTTPError, type ProjectEventStreamOptions } from './shared-worker-hub'

/** Opens one authenticated project file-change SSE stream with header and liveness bounds. */
export async function openProjectEventStream(options: ProjectEventStreamOptions) {
  const headers = new Headers({ Accept: 'text/event-stream' })
  const connection = createSSEConnectionScope({
    headerTimeoutMs: SSE_RECONNECT_HEADER_TIMEOUT_MS,
    signal: options.signal,
  })
  try {
    const response = await fetch(`/api/projects/${encodeURIComponent(options.projectId)}/events`, {
      headers,
      credentials: 'same-origin',
      signal: connection.signal,
    })
    connection.markHeadersReceived()
    if (!response.ok) {
      connection.cleanup()
      throw new ProjectEventStreamHTTPError(response.status, response.headers.get('X-Denova-Auth') === 'required')
    }
    if (!response.body) {
      connection.cleanup()
      throw new Error('Project event stream has no response body')
    }
    return parseSSEStream(response.body, {
      staleTimeoutMs: SSE_STALE_TIMEOUT_MS,
      onStale: connection.abortStale,
      onWakeReady: options.onWakeReady,
      onClose: connection.cleanup,
    })
  } catch (error) {
    connection.cleanup()
    throw error
  }
}

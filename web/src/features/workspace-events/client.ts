import type { WorkspaceChangeEvent } from '@/features/changes/types'
import { isProjectChangeForProject } from '@/features/changes/types'
import {
  handleRemoteAccessChallenge,
} from '@/lib/api-client/client'

import {
  isWorkspaceEventWorkerMessage,
  type WorkspaceEventClientMessage,
  type WorkspaceEventPort,
  type WorkspaceEventWorkerMessage,
} from './protocol'
import { SharedProjectEventHub } from './shared-worker-hub'
import { openProjectEventStream } from './stream'

const SHARED_WORKER_NAME = 'denova-project-events-v3'
const FALLBACK_CHANNEL_PREFIX = 'denova-project-events-v1:'

interface ActiveTransport {
  source: string
  wake: () => void
  disconnect: () => void
}

/** Subscribes one page to the origin-wide project file event stream, falling
 * back to leader-elected or direct SSE when SharedWorker is unavailable. */
export function subscribeProjectFileEvents(
  projectId: string,
  onChange: (event: WorkspaceChangeEvent) => void | Promise<void>,
): () => void {
  let disposed = false
  let suspended = false
  let consuming = false
  let queuedEvent: WorkspaceChangeEvent | null = null
  let activeTransport: ActiveTransport | null = null

  const consume = async (firstEvent: WorkspaceChangeEvent) => {
    consuming = true
    let nextEvent: WorkspaceChangeEvent | null = firstEvent
    while (nextEvent && !disposed) {
      try {
        await onChange(nextEvent)
      } catch (error) {
        console.warn('[workspace-events/client.ts] Project event consumer failed', { projectId, error })
      }
      nextEvent = queuedEvent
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
    // File events are invalidation hints. One canonical resync safely replaces
    // any number of events received while this page is still refreshing.
    queuedEvent = {
      project_id: projectId,
      source: activeTransport?.source || 'shared-worker',
      resync: true,
      changes: [],
    }
  }

  const handleWorkerMessage = (raw: unknown) => {
    if (disposed) return
    if (!isWorkspaceEventWorkerMessage(raw)) {
      console.warn('[workspace-events/client.ts] ignored malformed workspace event message', { projectId })
      return
    }
    if (raw.type === 'remote-access-required') {
      handleRemoteAccessChallenge()
      return
    }
    if (!isProjectChangeForProject(raw.event, projectId)) return
    enqueue(raw.event)
  }

  const connect = () => {
    if (disposed) return
    activeTransport?.disconnect()
    activeTransport = connectSharedWorker(projectId, handleWorkerMessage)
      ?? connectFallbackStream(projectId, handleWorkerMessage)
  }

  const handleWake = () => {
    if (disposed || suspended) return
    if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
    activeTransport?.wake()
  }

  const handlePageHide = (event: PageTransitionEvent) => {
    if (disposed) return
    if (event.persisted) {
      // BFCache freeze: release the active port/lock cleanly so the page can
      // re-attach and resync on pageshow instead of dying permanently.
      suspended = true
      activeTransport?.disconnect()
      activeTransport = null
      return
    }
    dispose()
  }

  const handlePageShow = (event: PageTransitionEvent) => {
    if (disposed || !suspended || !event.persisted) return
    suspended = false
    connect()
    enqueue({
      project_id: projectId,
      source: activeTransport?.source || 'shared-worker',
      resync: true,
      changes: [],
    })
  }

  const dispose = () => {
    if (disposed) return
    disposed = true
    suspended = false
    window.removeEventListener('pagehide', handlePageHide)
    window.removeEventListener('pageshow', handlePageShow)
    window.removeEventListener('online', handleWake)
    document.removeEventListener('visibilitychange', handleWake)
    activeTransport?.disconnect()
    activeTransport = null
  }

  connect()
  window.addEventListener('pagehide', handlePageHide)
  window.addEventListener('pageshow', handlePageShow)
  window.addEventListener('online', handleWake)
  document.addEventListener('visibilitychange', handleWake)
  return dispose
}

function connectSharedWorker(
  projectId: string,
  onMessage: (message: unknown) => void,
): ActiveTransport | null {
  if (typeof SharedWorker === 'undefined') {
    console.info('[workspace-events/client.ts] SharedWorker is unavailable; using direct/leader SSE fallback', {
      projectId,
    })
    return null
  }

  let worker: SharedWorker
  try {
    worker = new SharedWorker(new URL('./shared-worker.ts', import.meta.url), {
      name: SHARED_WORKER_NAME,
      type: 'module',
      credentials: 'same-origin',
    })
  } catch (error) {
    console.warn('[workspace-events/client.ts] failed to start SharedWorker; using direct/leader SSE fallback', {
      projectId,
      error,
    })
    return null
  }

  const port = worker.port
  let disconnected = false
  const post = (message: WorkspaceEventClientMessage) => port.postMessage(message)

  port.onmessage = (messageEvent: MessageEvent<WorkspaceEventWorkerMessage>) => {
    onMessage(messageEvent.data)
  }
  port.onmessageerror = () => {
    console.warn('[workspace-events/client.ts] SharedWorker message could not be decoded', { projectId })
  }
  port.start()
  post({ type: 'subscribe', projectId })

  return {
    source: 'shared-worker',
    wake: () => {
      if (disconnected) return
      try {
        post({ type: 'wake' })
      } catch (error) {
        console.warn('[workspace-events/client.ts] failed to wake SharedWorker stream', { projectId, error })
      }
    },
    disconnect: () => {
      if (disconnected) return
      disconnected = true
      // The worker closes both ends after processing this message. Closing the
      // page-side port immediately can discard the queued unsubscribe.
      try {
        post({ type: 'unsubscribe' })
      } catch (error) {
        console.warn('[workspace-events/client.ts] failed to unsubscribe SharedWorker port', { projectId, error })
        port.close()
      }
      port.onmessage = null
      port.onmessageerror = null
    },
  }
}

function connectFallbackStream(
  projectId: string,
  onMessage: (message: unknown) => void,
): ActiveTransport {
  const canElectLeader = typeof BroadcastChannel !== 'undefined'
    && typeof navigator !== 'undefined'
    && typeof navigator.locks?.request === 'function'

  if (!canElectLeader) {
    return connectLocalHub(projectId, onMessage)
  }

  let disconnected = false
  let localLeader: ActiveTransport | null = null
  const leaderAbort = new AbortController()
  const channelName = `${FALLBACK_CHANNEL_PREFIX}${projectId}`
  let channel: BroadcastChannel | null = null

  try {
    channel = new BroadcastChannel(channelName)
    channel.onmessage = (event: MessageEvent<unknown>) => {
      if (!disconnected) onMessage(event.data)
    }
  } catch (error) {
    console.warn('[workspace-events/client.ts] BroadcastChannel unavailable; falling back to direct SSE', {
      projectId,
      error,
    })
    return connectLocalHub(projectId, onMessage)
  }

  void navigator.locks.request(channelName, { signal: leaderAbort.signal }, () => new Promise<void>((resolve) => {
    if (disconnected || leaderAbort.signal.aborted) {
      resolve()
      return
    }
    localLeader = connectLocalHub(projectId, (message) => {
      if (disconnected) return
      onMessage(message)
      try {
        channel?.postMessage(message)
      } catch {
        // Channel may close concurrently during page teardown.
      }
    })
    leaderAbort.signal.addEventListener('abort', () => {
      localLeader?.disconnect()
      localLeader = null
      resolve()
    }, { once: true })
  })).catch((error) => {
    if (disconnected || leaderAbort.signal.aborted) return
    console.warn('[workspace-events/client.ts] leader lock failed; falling back to direct SSE', { projectId, error })
    localLeader = connectLocalHub(projectId, onMessage)
  })

  return {
    source: 'leader-sse',
    wake: () => {
      localLeader?.wake()
    },
    disconnect: () => {
      if (disconnected) return
      disconnected = true
      leaderAbort.abort()
      localLeader?.disconnect()
      localLeader = null
      if (channel) {
        channel.onmessage = null
        channel.close()
        channel = null
      }
    },
  }
}

function connectLocalHub(
  projectId: string,
  onMessage: (message: WorkspaceEventWorkerMessage) => void,
): ActiveTransport {
  const hub = new SharedProjectEventHub({ openStream: openProjectEventStream })
  let closed = false
  const port: WorkspaceEventPort = {
    onmessage: null,
    onmessageerror: null,
    postMessage(message) {
      if (!closed) onMessage(message)
    },
    start() {},
    close() {
      closed = true
    },
  }
  const sendToHub = (message: WorkspaceEventClientMessage) => {
    if (closed) return
    port.onmessage?.({ data: message } as MessageEvent<WorkspaceEventClientMessage>)
  }

  hub.connect(port)
  sendToHub({ type: 'subscribe', projectId })

  return {
    source: 'direct-sse',
    wake: () => sendToHub({ type: 'wake' }),
    disconnect: () => {
      if (closed) return
      sendToHub({ type: 'unsubscribe' })
      closed = true
    },
  }
}

import { afterEach, describe, expect, it, vi } from 'vitest'

import type { WorkspaceChangeEvent } from '@/features/changes/types'

import { subscribeProjectFileEvents } from './client'
import type { WorkspaceEventClientMessage, WorkspaceEventWorkerMessage } from './protocol'

describe('subscribeProjectFileEvents', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    window.sessionStorage.clear()
  })

  it('uses one named SharedWorker port and sends an explicit unsubscribe', () => {
    const port = new FakePagePort()
    const constructorCalls: Array<{ url: string; options?: WorkerOptions }> = []
    installSharedWorker(port, constructorCalls)

    const dispose = subscribeProjectFileEvents('project-demo', vi.fn())

    expect(constructorCalls).toEqual([{
      url: expect.stringContaining('/workspace-events/shared-worker.ts'),
      options: expect.objectContaining({ name: 'denova-project-events-v3', type: 'module' }),
    }])
    expect(port.sent).toEqual([{
      type: 'subscribe',
      projectId: 'project-demo',
    }])

    dispose()
    expect(port.sent.at(-1)).toEqual({ type: 'unsubscribe' })
  })

  it('bounds events received during a slow refresh by replacing them with one resync', async () => {
    const port = new FakePagePort()
    installSharedWorker(port, [])
    const firstRefresh = deferred<void>()
    const onChange = vi.fn()
      .mockReturnValueOnce(firstRefresh.promise)
      .mockResolvedValue(undefined)
    const dispose = subscribeProjectFileEvents('project-demo', onChange)

    port.emit(workspaceChange('chapters/ch01.md'))
    await eventually(() => expect(onChange).toHaveBeenCalledTimes(1))
    port.emit(workspaceChange('chapters/ch02.md'))
    port.emit(workspaceChange('chapters/ch03.md'))
    expect(onChange).toHaveBeenCalledTimes(1)

    firstRefresh.resolve()
    await eventually(() => expect(onChange).toHaveBeenCalledTimes(2))
    expect(onChange.mock.calls[1]?.[0]).toEqual({
      project_id: 'project-demo',
      source: 'shared-worker',
      resync: true,
      changes: [],
    })

    dispose()
  })

  it('forwards online and foreground wake signals and survives BFCache pagehide/pageshow', async () => {
    const firstPort = new FakePagePort()
    const secondPort = new FakePagePort()
    const ports = [firstPort, secondPort]
    class MultiPortSharedWorker {
      readonly port = ports.shift()!
    }
    vi.stubGlobal('SharedWorker', MultiPortSharedWorker)

    const onChange = vi.fn()
    const dispose = subscribeProjectFileEvents('project-demo', onChange)

    window.dispatchEvent(new Event('online'))
    expect(firstPort.sent).toContainEqual({ type: 'wake' })

    const hideEvent = new Event('pagehide') as PageTransitionEvent
    Object.defineProperty(hideEvent, 'persisted', { value: true })
    window.dispatchEvent(hideEvent)
    expect(firstPort.sent.at(-1)).toEqual({ type: 'unsubscribe' })

    const showEvent = new Event('pageshow') as PageTransitionEvent
    Object.defineProperty(showEvent, 'persisted', { value: true })
    window.dispatchEvent(showEvent)

    expect(secondPort.sent).toEqual([{ type: 'subscribe', projectId: 'project-demo' }])
    await eventually(() => expect(onChange).toHaveBeenCalledWith({
      project_id: 'project-demo',
      source: 'shared-worker',
      resync: true,
      changes: [],
    }))

    dispose()
    expect(secondPort.sent.at(-1)).toEqual({ type: 'unsubscribe' })
  })

  it('falls back to direct SSE when SharedWorker is unavailable', async () => {
    vi.stubGlobal('SharedWorker', undefined)
    vi.stubGlobal('BroadcastChannel', undefined)
    const encoder = new TextEncoder()
    const ssePayload = `event: workspace-change\ndata: ${JSON.stringify({
      project_id: 'project-demo',
      workspace: '/books/demo',
      source: 'watcher',
      changes: [{ path: 'chapters/ch01.md', type: 'updated' }],
      paths: ['chapters/ch01.md'],
    })}\n\n`
    const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(encoder.encode(ssePayload))
          init?.signal?.addEventListener('abort', () => {
            try { controller.close() } catch { /* already closed */ }
          }, { once: true })
        },
      })
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    })
    vi.stubGlobal('fetch', fetchMock)

    const onChange = vi.fn()
    const dispose = subscribeProjectFileEvents('project-demo', onChange)

    await eventually(() => expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      project_id: 'project-demo',
      changes: [{ path: 'chapters/ch01.md', type: 'updated' }],
    })))
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/projects/project-demo/events',
      expect.objectContaining({ credentials: 'same-origin' }),
    )

    dispose()
  })
})

class FakePagePort {
  onmessage: ((event: MessageEvent<WorkspaceEventWorkerMessage>) => void) | null = null
  onmessageerror: (() => void) | null = null
  sent: WorkspaceEventClientMessage[] = []

  postMessage(message: WorkspaceEventClientMessage) {
    this.sent.push(message)
  }

  start() {}

  close() {}

  emit(message: WorkspaceEventWorkerMessage) {
    this.onmessage?.(new MessageEvent('message', { data: message }))
  }
}

function installSharedWorker(
  port: FakePagePort,
  calls: Array<{ url: string; options?: WorkerOptions }>,
) {
  class SharedWorkerMock {
    readonly port = port

    constructor(url: URL, options?: WorkerOptions) {
      calls.push({ url: url.toString(), options })
    }
  }
  vi.stubGlobal('SharedWorker', SharedWorkerMock)
}

function workspaceChange(path: string): WorkspaceEventWorkerMessage {
  const event: WorkspaceChangeEvent = {
    project_id: 'project-demo',
    workspace: '/books/demo',
    source: 'watcher',
    changes: [{ path, type: 'updated' }],
    paths: [path],
  }
  return { type: 'workspace-change', event }
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  const promise = new Promise<T>(nextResolve => {
    resolve = nextResolve
  })
  return { promise, resolve }
}

async function eventually(assertion: () => void) {
  for (let attempt = 0; attempt < 20; attempt += 1) {
    try {
      assertion()
      return
    } catch (error) {
      if (attempt === 19) throw error
      await Promise.resolve()
    }
  }
}

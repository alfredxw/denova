import { afterEach, describe, expect, it, vi } from 'vitest'

import { queryClient } from '@/lib/query-client'

import { subscribeProjectFileEvents } from './client'

const encoder = new TextEncoder()

describe('subscribeProjectFileEvents', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('streams workspace change events directly and aborts cleanly on dispose', async () => {
    let aborted = false
    const stream = controlledSSEStream()
    const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
      init?.signal?.addEventListener('abort', () => { aborted = true }, { once: true })
      return new Response(stream.body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    })
    vi.stubGlobal('fetch', fetchMock)

    const onChange = vi.fn()
    const dispose = subscribeProjectFileEvents('project-demo', onChange)
    stream.push(workspaceChangeFrame('project-demo', 'chapters/ch01.md'))

    await eventually(() => expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      project_id: 'project-demo',
      changes: [{ path: 'chapters/ch01.md', type: 'updated' }],
      paths: ['chapters/ch01.md'],
    })))
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/projects/project-demo/events',
      expect.objectContaining({ credentials: 'same-origin' }),
    )

    dispose()
    expect(aborted).toBe(true)
  })

  it('coalesces burst events received during a slow consumer into one resync', async () => {
    const stream = controlledSSEStream()
    vi.stubGlobal('fetch', vi.fn(async () => new Response(stream.body, { status: 200 })))

    const firstRefresh = deferred<void>()
    const onChange = vi.fn().mockReturnValueOnce(firstRefresh.promise).mockResolvedValue(undefined)
    const dispose = subscribeProjectFileEvents('project-demo', onChange)

    stream.push(workspaceChangeFrame('project-demo', 'chapters/ch01.md'))
    await eventually(() => expect(onChange).toHaveBeenCalledTimes(1))
    stream.push(workspaceChangeFrame('project-demo', 'chapters/ch02.md'))
    stream.push(workspaceChangeFrame('project-demo', 'chapters/ch03.md'))
    await flushMicrotasks()
    expect(onChange).toHaveBeenCalledTimes(1)

    firstRefresh.resolve()
    await eventually(() => expect(onChange).toHaveBeenCalledTimes(2))
    expect(onChange.mock.calls[1]?.[0]).toEqual({
      project_id: 'project-demo',
      source: 'direct-sse',
      resync: true,
      changes: [],
    })
    dispose()
  })

  it('stops retrying on HTTP 404 and triggers remote access challenge on HTTP 401', async () => {
    vi.useFakeTimers()
    const warning = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries').mockResolvedValue()

    const fetch404 = vi.fn(async () => new Response(null, { status: 404 }))
    vi.stubGlobal('fetch', fetch404)
    const dispose404 = subscribeProjectFileEvents('project-missing', vi.fn())
    await vi.advanceTimersByTimeAsync(10_000)
    expect(fetch404).toHaveBeenCalledTimes(1)
    dispose404()

    const fetch401 = vi.fn(async () => new Response(null, { status: 401, headers: { 'X-Denova-Auth': 'required' } }))
    vi.stubGlobal('fetch', fetch401)
    const dispose401 = subscribeProjectFileEvents('project-locked', vi.fn())
    await vi.advanceTimersByTimeAsync(10_000)
    expect(fetch401).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['remote-access'] })
    dispose401()

    invalidateSpy.mockRestore()
    warning.mockRestore()
  })

  it('reconnects with backoff after disconnect and survives BFCache pagehide/pageshow', async () => {
    vi.useFakeTimers()
    const warning = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const secondStream = controlledSSEStream()
    const thirdStream = controlledSSEStream()
    const fetchMock = vi.fn()
      .mockRejectedValueOnce(new Error('network reset'))
      .mockResolvedValueOnce(new Response(secondStream.body, { status: 200 }))
      .mockResolvedValueOnce(new Response(thirdStream.body, { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    const onChange = vi.fn()
    const dispose = subscribeProjectFileEvents('project-demo', onChange)
    await vi.advanceTimersByTimeAsync(300)
    expect(fetchMock).toHaveBeenCalledTimes(2)

    const hideEvent = new Event('pagehide') as PageTransitionEvent
    Object.defineProperty(hideEvent, 'persisted', { value: true })
    window.dispatchEvent(hideEvent)

    const showEvent = new Event('pageshow') as PageTransitionEvent
    Object.defineProperty(showEvent, 'persisted', { value: true })
    window.dispatchEvent(showEvent)

    expect(fetchMock).toHaveBeenCalledTimes(3)
    await flushMicrotasks()
    expect(onChange).toHaveBeenCalledWith({
      project_id: 'project-demo',
      source: 'direct-sse',
      resync: true,
      changes: [],
    })

    dispose()
    warning.mockRestore()
  })
})

function controlledSSEStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>
  const body = new ReadableStream<Uint8Array>({
    start(next) { controller = next },
  })
  return {
    body,
    push(frame: string) { controller.enqueue(encoder.encode(frame)) },
  }
}

function workspaceChangeFrame(projectId: string, path: string): string {
  return `event: workspace-change\ndata: ${JSON.stringify({
    project_id: projectId,
    workspace: '/books/demo',
    source: 'watcher',
    changes: [{ path, type: 'updated' }],
    paths: [path],
  })}\n\n`
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  const promise = new Promise<T>(nextResolve => { resolve = nextResolve })
  return { promise, resolve }
}

async function flushMicrotasks() {
  for (let i = 0; i < 4; i += 1) await Promise.resolve()
}

async function eventually(assertion: () => void) {
  for (let attempt = 0; attempt < 25; attempt += 1) {
    try {
      assertion()
      return
    } catch (error) {
      if (attempt === 24) throw error
      await flushMicrotasks()
    }
  }
}

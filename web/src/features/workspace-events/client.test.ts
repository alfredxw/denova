import { afterEach, describe, expect, it, vi } from 'vitest'
import { queryClient } from '@/lib/query-client'
import { subscribeProjectFileEvents } from './client'

const encoder = new TextEncoder()
const controlledSSE = () => {
  let controller!: ReadableStreamDefaultController<Uint8Array>
  const body = new ReadableStream<Uint8Array>({ start(next) { controller = next } })
  return { body, push: (frame: string) => controller.enqueue(encoder.encode(frame)) }
}
const frame = (project_id: string, path: string) =>
  `event: workspace-change\ndata: ${JSON.stringify({ project_id, workspace: '/books/demo', source: 'watcher', changes: [{ path, type: 'updated' }], paths: [path] })}\n\n`
const pageEvent = (type: 'pagehide' | 'pageshow', persisted: boolean) =>
  window.dispatchEvent(Object.defineProperty(new Event(type), 'persisted', { value: persisted }))
const flush = async () => { for (let i = 0; i < 4; i++) await Promise.resolve() }

describe('subscribeProjectFileEvents', () => {
  afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks() })

  it('streams workspace change events directly and aborts cleanly on dispose', async () => {
    let aborted = false
    const stream = controlledSSE()
    const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
      init?.signal?.addEventListener('abort', () => { aborted = true }, { once: true })
      return new Response(stream.body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const onChange = vi.fn(), dispose = subscribeProjectFileEvents('project-demo', onChange)
    stream.push(frame('project-demo', 'chapters/ch01.md'))
    await vi.waitFor(() => expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      project_id: 'project-demo', changes: [{ path: 'chapters/ch01.md', type: 'updated' }], paths: ['chapters/ch01.md'],
    })))
    expect(fetchMock).toHaveBeenCalledWith('/api/projects/project-demo/events', expect.objectContaining({ credentials: 'same-origin' }))
    dispose(); expect(aborted).toBe(true)
  })

  it('coalesces burst events received during a slow consumer into one resync', async () => {
    const stream = controlledSSE()
    vi.stubGlobal('fetch', vi.fn(async () => new Response(stream.body, { status: 200 })))
    let resolveFirst!: () => void
    const onChange = vi.fn().mockReturnValueOnce(new Promise<void>(r => { resolveFirst = r })).mockResolvedValue(undefined)
    const dispose = subscribeProjectFileEvents('project-demo', onChange)
    stream.push(frame('project-demo', 'chapters/ch01.md'))
    await vi.waitFor(() => expect(onChange).toHaveBeenCalledTimes(1))
    stream.push(frame('project-demo', 'chapters/ch02.md')); stream.push(frame('project-demo', 'chapters/ch03.md'))
    await flush(); expect(onChange).toHaveBeenCalledTimes(1)
    resolveFirst()
    await vi.waitFor(() => expect(onChange).toHaveBeenCalledTimes(2))
    expect(onChange.mock.calls[1]?.[0]).toEqual({ project_id: 'project-demo', source: 'direct-sse', resync: true, changes: [] })
    dispose()
  })

  it('stops retrying on HTTP 404 and triggers remote access challenge on HTTP 401', async () => {
    vi.useFakeTimers(); vi.spyOn(console, 'warn').mockImplementation(() => {})
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries').mockResolvedValue()
    const fetch404 = vi.fn(async () => new Response(null, { status: 404 }))
    vi.stubGlobal('fetch', fetch404)
    const d1 = subscribeProjectFileEvents('project-missing', vi.fn())
    await vi.advanceTimersByTimeAsync(10_000); expect(fetch404).toHaveBeenCalledTimes(1); d1()

    const fetch401 = vi.fn(async () => new Response(null, { status: 401, headers: { 'X-Denova-Auth': 'required' } }))
    vi.stubGlobal('fetch', fetch401)
    const d2 = subscribeProjectFileEvents('project-locked', vi.fn())
    await vi.advanceTimersByTimeAsync(10_000)
    expect(fetch401).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['remote-access'] }); d2()
  })

  it('reconnects with backoff after disconnect, emits resync on reconnect, and survives BFCache pagehide/pageshow', async () => {
    vi.useFakeTimers(); vi.spyOn(console, 'warn').mockImplementation(() => {})
    const closedFirst = new ReadableStream<Uint8Array>({ start(c) { c.close() } })
    const fetchMock = vi.fn().mockRejectedValueOnce(new Error('network reset'))
      .mockResolvedValueOnce(new Response(closedFirst, { status: 200 }))
      .mockResolvedValueOnce(new Response(controlledSSE().body, { status: 200 }))
      .mockResolvedValueOnce(new Response(controlledSSE().body, { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const onChange = vi.fn(), dispose = subscribeProjectFileEvents('project-demo', onChange)
    await vi.advanceTimersByTimeAsync(700); expect(fetchMock).toHaveBeenCalledTimes(3)
    await flush()
    expect(onChange).toHaveBeenCalledWith({ project_id: 'project-demo', source: 'direct-sse', resync: true, changes: [] })
    const callsBeforeBFCache = onChange.mock.calls.length
    pageEvent('pagehide', true); pageEvent('pageshow', true)
    expect(fetchMock).toHaveBeenCalledTimes(4)
    await flush()
    expect(onChange.mock.calls.length).toBeGreaterThan(callsBeforeBFCache)
    dispose()
  })
})

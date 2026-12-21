import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { toast } from 'sonner'
import { queryClient } from '@/lib/query-client'
import { setConfiguredLocale } from '@/i18n'
import { APIError, createSSEConnectionScope, DEFAULT_REQUEST_TIMEOUT_MS, fetchAPI, parseSSEStream, requestJSON, responseAPIError, SSEStreamStaleError, withErrorLogID } from './client'

vi.mock('sonner', () => ({ toast: { error: vi.fn(), dismiss: vi.fn() } }))

describe('api client transport, errors, and backend availability toast', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    setConfiguredLocale('zh-CN')
    vi.mocked(toast.error).mockClear()
    window.sessionStorage.clear()
  })

  afterEach(async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}')))
    await fetchAPI('/api/auth/status')
    vi.clearAllTimers(); vi.useRealTimers(); vi.restoreAllMocks(); vi.unstubAllGlobals()
  })

  it('shows a deduped backend-unavailable toast for local 5xx gateway and network failures', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('bad gateway', { status: 502 })))
    await expect(requestJSON('/api/workspace/current')).rejects.toThrow('bad gateway')
    expect(toast.error).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1500)
    expect(toast.error).toHaveBeenCalledWith('无法连接 Denova', expect.objectContaining({ id: 'nova-backend-unavailable', duration: Infinity, closeButton: true }))

    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}')))
    await fetchAPI('/api/auth/status')
    vi.mocked(toast.error).mockClear()

    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch') }))
    await expect(fetchAPI('/api/books')).rejects.toThrow('Failed to fetch')
    expect(toast.error).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1500)
    expect(toast.error).toHaveBeenCalledWith('无法连接 Denova', expect.objectContaining({ id: 'nova-backend-unavailable' }))
  })

  it('coalesces concurrent failures, cancels on recovery, and ignores late probe rejections', async () => {
    const fetchMock = vi.fn(async () => new Response('', { status: 503 }))
    vi.stubGlobal('fetch', fetchMock)
    await Promise.all([fetchAPI('/api/books'), fetchAPI('/api/settings')])
    await vi.advanceTimersByTimeAsync(1500)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    expect(toast.error).toHaveBeenCalledTimes(1)

    fetchMock.mockImplementation(async () => new Response('{}'))
    await fetchAPI('/api/settings')
    expect(toast.dismiss).toHaveBeenCalledWith('nova-backend-unavailable')

    // Recovers before verification fires -> no second toast
    fetchMock.mockImplementationOnce(async () => new Response('', { status: 502 }))
    await fetchAPI('/api/books'); await fetchAPI('/api/settings')
    await vi.advanceTimersByTimeAsync(1500)
    expect(toast.error).toHaveBeenCalledTimes(1)

    // Late verification rejection after a newer success is ignored
    let rejectProbe!: (error: Error) => void
    fetchMock.mockReset()
      .mockRejectedValueOnce(new TypeError('Load failed'))
      .mockImplementationOnce(() => new Promise<Response>((_, reject) => { rejectProbe = reject }))
      .mockResolvedValue(new Response('{}'))
    await expect(fetchAPI('/api/books')).rejects.toThrow('Load failed')
    await vi.advanceTimersByTimeAsync(1500)
    await fetchAPI('/api/settings')
    rejectProbe(new TypeError('Load failed'))
    await vi.advanceTimersByTimeAsync(5000)
    expect(toast.error).toHaveBeenCalledTimes(1)
  })

  it('treats reachable auth status/401 as healthy, times out hung probes, and respects visibility/suppression', async () => {
    // Reachable after wakeup or 401 auth challenge -> never replays mutations or toasts
    for (const status of [200, 401]) {
      const fetchMock = vi.fn().mockRejectedValueOnce(new TypeError('Load failed')).mockResolvedValue(new Response('{}', { status }))
      vi.stubGlobal('fetch', fetchMock)
      await expect(fetchAPI('/api/chat', { method: 'POST', body: 'message' })).rejects.toThrow('Load failed')
      await vi.advanceTimersByTimeAsync(1500)
      expect(fetchMock).toHaveBeenLastCalledWith('/api/auth/status', expect.objectContaining({ cache: 'no-store' }))
      expect(toast.error).not.toHaveBeenCalled()
    }

    // Hidden tab skips queueing and cancels pending notification on backgrounding
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const failFetch = vi.fn(async () => { throw new TypeError('Load failed') })
    vi.stubGlobal('fetch', failFetch)
    await expect(fetchAPI('/api/books')).rejects.toThrow('Load failed')
    visibility.mockReturnValue('visible')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(failFetch).toHaveBeenCalledTimes(1)
    expect(toast.error).not.toHaveBeenCalled()

    await expect(fetchAPI('/api/books')).rejects.toThrow('Load failed')
    visibility.mockReturnValue('hidden'); document.dispatchEvent(new Event('visibilitychange'))
    visibility.mockReturnValue('visible'); document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(6500)
    expect(toast.error).not.toHaveBeenCalled()

    // Cancelled, non-API, and suppressed requests never toast
    vi.stubGlobal('fetch', vi.fn(async () => { throw new DOMException('aborted', 'AbortError') }))
    await expect(fetchAPI('/api/chat/stream')).rejects.toThrow('aborted')
    vi.stubGlobal('fetch', vi.fn(async () => new Response('missing', { status: 502 })))
    await expect(fetchAPI('/assets/app.js')).resolves.toHaveProperty('status', 502)
    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch') }))
    await expect(fetchAPI('/api/status', { suppressBackendUnavailableToast: true })).rejects.toThrow('Failed to fetch')
    expect(toast.error).not.toHaveBeenCalled()

    // Hung probe times out after 1500ms delay + 5000ms timeout
    vi.stubGlobal('fetch', vi.fn()
      .mockRejectedValueOnce(new TypeError('Load failed'))
      .mockImplementationOnce((_url, init) => new Promise<Response>((_, reject) => {
        init.signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')), { once: true })
      })))
    await expect(fetchAPI('/api/books')).rejects.toThrow('Load failed')
    await vi.advanceTimersByTimeAsync(6499)
    expect(toast.error).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(toast.error).toHaveBeenCalledTimes(1)
  })

  it('handles cookie auth challenges, structured APIError metadata, and withErrorLogID', async () => {
    window.sessionStorage.setItem('nova.remoteAccess.credentials', JSON.stringify({ username: 'old', password: 'secret' }))
    const fetchMock = vi.fn(async () => new Response('{}', { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    await fetchAPI('/api/settings')
    expect(new Headers((fetchMock.mock.calls as unknown as Array<[unknown, RequestInit]>)[0][1].headers).has('Authorization')).toBe(false)

    const invalidate = vi.spyOn(queryClient, 'invalidateQueries').mockResolvedValue()
    vi.stubGlobal('fetch', vi.fn(async () => new Response('auth required', { status: 401, headers: { 'X-Denova-Auth': 'required' } })))
    await expect(requestJSON('/api/settings')).rejects.toThrow('auth required')
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['remote-access'] })
    invalidate.mockRestore()

    const rid = '0198f2cb-e980-7a21-81ba-e4999869808c'
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({
      error: 'workspace revision changed', code: 'revision_conflict', request_id: rid, details: { path: 'chapters/ch01.md' },
    }), { status: 409, headers: { 'Content-Type': 'application/json' } })))
    const err = await requestJSON('/api/projects/p/changes').catch((r) => r)
    expect(err).toBeInstanceOf(APIError)
    expect(err).toMatchObject({ requestID: rid, status: 409, code: 'revision_conflict', details: { path: 'chapters/ch01.md' } })
    expect((err as APIError).message).toContain(rid)

    const streamErr = await responseAPIError(new Response(JSON.stringify({ error: 'command rejected', code: 'agent_runtime.invalid_command' }), { status: 400 }))
    expect(streamErr).toMatchObject({ status: 400, code: 'agent_runtime.invalid_command', summary: 'command rejected' })
    const headerErr = await responseAPIError(new Response('gateway failed', { status: 502, headers: { 'X-Request-ID': rid } }))
    expect(headerErr.requestID).toBe(rid)

    expect(withErrorLogID('保存失败', { request_id: rid })).toBe(`保存失败 · 日志 ID: ${rid}`)
    expect(withErrorLogID('保存失败', new Error(`upstream failed · Log ID: ${rid}`))).toBe(`保存失败 · 日志 ID: ${rid}`)
    expect(withErrorLogID(`保存失败 · 日志 ID: ${rid}`, { request_id: rid })).toBe(`保存失败 · 日志 ID: ${rid}`)
  })

  it('enforces default requestJSON timeout, allows timeoutMs: 0 opt-out, rejects 200 HTML captive portals, and re-probes on online', async () => {
    // Hung request aborts at DEFAULT_REQUEST_TIMEOUT_MS with structured 408 client.timeout
    vi.stubGlobal('fetch', vi.fn((_url, init) => new Promise<Response>((_, reject) => {
      init?.signal?.addEventListener('abort', () => reject(init.signal?.reason ?? new DOMException('aborted', 'AbortError')), { once: true })
    })))
    const timedOut = requestJSON('/api/books', { suppressBackendUnavailableToast: true }).catch((e) => e)
    await vi.advanceTimersByTimeAsync(DEFAULT_REQUEST_TIMEOUT_MS)
    const err = await timedOut
    expect(err).toBeInstanceOf(APIError)
    expect(err).toMatchObject({ status: 408, code: 'client.timeout' })

    // Explicit timeoutMs: 0 opts out for long-running LLM / upload / dialog requests
    let resolveSlow!: (res: Response) => void
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((resolve) => { resolveSlow = resolve })))
    const slowPromise = requestJSON<{ ok: boolean }>('/api/host/dialogs/directory', { method: 'POST', timeoutMs: 0 })
    await vi.advanceTimersByTimeAsync(DEFAULT_REQUEST_TIMEOUT_MS * 3)
    resolveSlow(new Response(JSON.stringify({ ok: true }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    await expect(slowPromise).resolves.toEqual({ ok: true })

    // Captive portal 200 OK HTML must fail loudly instead of resolving { error: html }
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<!doctype html><html><body>Wi-Fi Login</body></html>', {
      status: 200, headers: { 'Content-Type': 'text/html; charset=utf-8' },
    })))
    const portalErr = await requestJSON('/api/auth/status').catch((e) => e)
    expect(portalErr).toBeInstanceOf(APIError)
    expect(portalErr).toMatchObject({ status: 200, code: 'client.invalid_json_response' })

    // Empty 204 body still resolves cleanly
    vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 204 })))
    await expect(requestJSON('/api/auth/logout', { method: 'POST' })).resolves.toEqual({})

    // When backend-unavailable toast is visible, returning online re-probes and dismisses it automatically
    vi.mocked(toast.error).mockClear()
    vi.mocked(toast.dismiss).mockClear()
    const fetchMock = vi.fn().mockRejectedValueOnce(new TypeError('Failed to fetch')).mockRejectedValueOnce(new TypeError('Failed to fetch')).mockResolvedValueOnce(new Response('{}', { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(fetchAPI('/api/books')).rejects.toThrow()
    await vi.advanceTimersByTimeAsync(1500)
    expect(toast.error).toHaveBeenCalledTimes(1)
    window.dispatchEvent(new Event('online'))
    await vi.advanceTimersByTimeAsync(0)
    expect(toast.dismiss).toHaveBeenCalledWith('nova-backend-unavailable')
  })
})

describe('parseSSEStream and createSSEConnectionScope', () => {
  it('parses split boundaries, multiline data, CRLF, and final unterminated events', async () => {
    const enc = new TextEncoder()
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        for (const chunk of ['id: 41\nevent: tool\ndata: first', '\ndata: second\n\n', 'event: chunk\r\ndata: third\r\n\r', '\nevent: done\ndata: {}']) c.enqueue(enc.encode(chunk))
        c.close()
      },
    })
    const reader = parseSSEStream(body).getReader()
    const events = []
    while (true) { const r = await reader.read(); if (r.done) break; events.push(r.value) }
    expect(events).toEqual([
      { id: '41', event: 'tool', data: 'first\nsecond' },
      { event: 'chunk', data: 'third' },
      { event: 'done', data: '{}' },
    ])
  })

  it('tracks heartbeat liveness, visibility wakeup grace, and header timeouts', async () => {
    vi.useFakeTimers()
    try {
      let ctrl!: ReadableStreamDefaultController<Uint8Array>
      const onStale = vi.fn(), onActivity = vi.fn()
      const reader = parseSSEStream(new ReadableStream({ start(c) { ctrl = c } }), { staleTimeoutMs: 45_000, onActivity, onStale }).getReader()
      const pending = expect(reader.read()).rejects.toBeInstanceOf(SSEStreamStaleError)
      await vi.advanceTimersByTimeAsync(15_000)
      ctrl.enqueue(new TextEncoder().encode(': heartbeat\n\n'))
      await vi.advanceTimersByTimeAsync(35_000)
      expect(onActivity).toHaveBeenCalledTimes(1); expect(onStale).not.toHaveBeenCalled()
      await vi.advanceTimersByTimeAsync(10_000)
      await pending; expect(onStale).toHaveBeenCalledTimes(1)

      const origVis = Object.getOwnPropertyDescriptor(document, 'visibilityState')
      let vis: DocumentVisibilityState = 'hidden'
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => vis })
      try {
        const wakeStale = vi.fn()
        const wakeReader = parseSSEStream(new ReadableStream({ start() {} }), { staleTimeoutMs: 45_000, onStale: wakeStale }).getReader()
        const wakePending = expect(wakeReader.read()).rejects.toBeInstanceOf(SSEStreamStaleError)
        await vi.advanceTimersByTimeAsync(20_000)
        expect(wakeStale).not.toHaveBeenCalled()
        vis = 'visible'; document.dispatchEvent(new Event('visibilitychange'))
        await vi.advanceTimersByTimeAsync(3_000)
        await wakePending; expect(wakeStale).toHaveBeenCalledTimes(1)
      } finally {
        if (origVis) Object.defineProperty(document, 'visibilityState', origVis)
        else delete (document as { visibilityState?: DocumentVisibilityState }).visibilityState
      }

      const timedOut = createSSEConnectionScope({ headerTimeoutMs: 20_000 })
      await vi.advanceTimersByTimeAsync(20_000)
      expect(timedOut.signal.aborted).toBe(true)
      expect((timedOut.signal.reason as DOMException)?.name).toBe('TimeoutError')
      timedOut.cleanup()

      const established = createSSEConnectionScope({ headerTimeoutMs: 20_000 })
      established.markHeadersReceived()
      await vi.advanceTimersByTimeAsync(30_000)
      expect(established.signal.aborted).toBe(false)
      established.cleanup()
    } finally {
      vi.useRealTimers()
    }
  })
})

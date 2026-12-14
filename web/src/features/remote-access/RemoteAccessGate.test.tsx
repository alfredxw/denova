import { StrictMode } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { setConfiguredLocale } from '@/i18n'
import { handleRemoteAccessChallenge } from '@/lib/api-client/client'
import { queryClient } from '@/lib/query-client'
import { RemoteAccessGate } from './RemoteAccessGate'
import { remoteAccessQuery } from './api'

const mount = () => render(<StrictMode><QueryClientProvider client={queryClient}><RemoteAccessGate><div>Private workbench</div></RemoteAccessGate></QueryClientProvider></StrictMode>)
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const ok = (authenticated: boolean, local = false) => json({ authenticated, local })
const stubFetch = (fn?: (url: RequestInfo | URL, init?: RequestInit) => Promise<Response>) => { const m = vi.fn(fn); vi.stubGlobal('fetch', m); return m }
const callsEnding = (m: ReturnType<typeof vi.fn>, s: string) => m.mock.calls.filter(([u]) => String(u).endsWith(s))

beforeEach(() => { queryClient.clear(); setConfiguredLocale('en-US'); window.history.replaceState(null, '', '/'); window.sessionStorage.clear() })
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); queryClient.clear() })

describe('RemoteAccessGate', () => {
  it('waits for authentication, clears legacy passwords, and mounts after login', async () => {
    window.sessionStorage.setItem('nova.remoteAccess.credentials', 'legacy password')
    const fetchMock = stubFetch(async u => ok(String(u).endsWith('/login')))
    mount()
    expect(screen.queryByText('Private workbench')).not.toBeInTheDocument()
    await screen.findByRole('heading', { name: 'Sign in to Denova' })
    expect(window.sessionStorage.getItem('nova.remoteAccess.credentials')).toBeNull()
    fireEvent.change(screen.getByLabelText('Username'), { target: { value: 'reader' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: /^Sign in$/ }))
    await screen.findByText('Private workbench')
    expect(callsEnding(fetchMock, '/login')).toHaveLength(1)
  })

  it('consumes a fragment link once and keeps an existing login on old links', async () => {
    window.history.replaceState(null, '', '/?view=game#pair=one-use-secret')
    const fetchMock = stubFetch(async (u, init) => {
      expect(window.location.hash).toBe(''); expect(window.location.search).toBe('?view=game')
      if (String(u).endsWith('/status')) return ok(false)
      expect(JSON.parse(String(init?.body))).toEqual({ token: 'one-use-secret' })
      return ok(true)
    })
    const view = mount()
    await screen.findByText('Private workbench')
    expect(callsEnding(fetchMock, '/pair')).toHaveLength(1)
    view.unmount(); queryClient.clear(); window.history.replaceState(null, '', '/#pair=already-used')
    const authFetch = stubFetch(async () => ok(true))
    mount(); await screen.findByText('Private workbench')
    expect(window.location.hash).toBe(''); expect(authFetch).toHaveBeenCalledTimes(1)
    expect(authFetch.mock.calls[0]?.[0]).toBe('/api/auth/status')
  })

  it('offers password login for an expired link and retries/recovers on connection failure', async () => {
    window.history.replaceState(null, '', '/#pair=expired')
    const fetchMock = stubFetch(async u => String(u).endsWith('/status') ? ok(false) : json({ error: 'Connection link expired' }, 401))
    const view = mount()
    await screen.findByText(/Connection link expired/); expect(screen.getByLabelText('Password')).toBeInTheDocument()
    view.unmount(); queryClient.clear()
    fetchMock.mockImplementation(async () => { throw new Error('Network unavailable') })
    const v2 = mount()
    await screen.findByText(/Network unavailable/, {}, { timeout: 2500 })
    expect(screen.queryByText('Private workbench')).not.toBeInTheDocument()
    fetchMock.mockImplementation(async () => ok(true, true))
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText('Private workbench')
    v2.unmount(); queryClient.clear()
    fetchMock.mockImplementation(async () => { throw new Error('Network unavailable') })
    mount(); await screen.findByText(/Network unavailable/, {}, { timeout: 2500 })
    fetchMock.mockImplementation(async () => ok(true))
    act(() => { fireEvent(document, new Event('visibilitychange')) })
    await screen.findByText('Private workbench')
  })

  it('continues startup when connectivity recovers after the initial query retry', async () => {
    const fetchMock = stubFetch().mockRejectedValueOnce(new TypeError('Load failed')).mockRejectedValueOnce(new TypeError('Load failed')).mockImplementation(async () => ok(true))
    mount()
    await screen.findByText('Private workbench', {}, { timeout: 2500 })
    expect(fetchMock).toHaveBeenCalledTimes(4)
  })

  it('handles scanned links opened in an existing login tab and rechecks late challenges', async () => {
    const fetchMock = stubFetch(async (u, init) => String(u).endsWith('/status') ? ok(false) : JSON.parse(String(init?.body)).token === 'valid' ? ok(true) : json({ error: 'Connection link expired' }, 401))
    mount(); await screen.findByRole('heading', { name: 'Sign in to Denova' })
    const pair = (t: string) => act(() => { window.history.replaceState(null, '', `/#pair=${t}`); fireEvent(window, new Event('hashchange')) })
    pair('expired'); await screen.findByText(/Connection link expired/); expect(window.location.hash).toBe('')
    pair('valid'); await screen.findByText('Private workbench'); expect(callsEnding(fetchMock, '/pair')).toHaveLength(2)
    fetchMock.mockImplementation(async () => ok(true))
    await act(async () => { handleRemoteAccessChallenge() }); expect(screen.getByText('Private workbench')).toBeInTheDocument()
    fetchMock.mockImplementation(async () => ok(false))
    await act(async () => { handleRemoteAccessChallenge() })
    await waitFor(() => expect(screen.queryByText('Private workbench')).not.toBeInTheDocument())
    expect(screen.getByLabelText('Password')).toBeInTheDocument()
  })

  it('recovers failed startup status reads without losing or replaying pairing POSTs', async () => {
    vi.useFakeTimers(); window.history.replaceState(null, '', '/#pair=one-use-secret')
    const fetchMock = stubFetch().mockRejectedValueOnce(new TypeError('Load failed')).mockResolvedValueOnce(ok(false)).mockResolvedValueOnce(ok(true))
    const assertion = expect(queryClient.fetchQuery(remoteAccessQuery)).resolves.toEqual({ authenticated: true, local: false })
    await vi.advanceTimersByTimeAsync(1000); await assertion
    expect(fetchMock.mock.calls.map(([u]) => u)).toEqual(['/api/auth/status', '/api/auth/status', '/api/auth/pair'])
    expect(JSON.parse(String(fetchMock.mock.calls[2]?.[1]?.body))).toEqual({ token: 'one-use-secret' })
    expect(window.location.hash).toBe('')
    queryClient.clear(); window.history.replaceState(null, '', '/#pair=one-use-secret')
    const replayFetch = stubFetch().mockResolvedValueOnce(ok(false)).mockRejectedValueOnce(new TypeError('Load failed')).mockResolvedValue(ok(true))
    await expect(queryClient.fetchQuery(remoteAccessQuery)).rejects.toThrow('Load failed')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(callsEnding(replayFetch, '/pair')).toHaveLength(1)
  })
})

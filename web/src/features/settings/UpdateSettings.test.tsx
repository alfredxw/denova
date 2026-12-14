import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { useUpdateSettings } from './UpdateSettings'
import { applyUpdate, getUpdateStatus, installUpdateStream } from './api'
import { scheduleFrontendReloadAfterUpdate } from './update-reload'

vi.mock('./api', () => ({ getUpdateStatus: vi.fn().mockResolvedValue({ phase: 'idle', current_version: '0.5.1' }), applyUpdate: vi.fn(), checkForUpdate: vi.fn(), installUpdateStream: vi.fn(), uploadUpdate: vi.fn() }))
vi.mock('./update-reload', () => ({ scheduleFrontendReloadAfterUpdate: vi.fn(() => () => {}) }))

const sse = (...events: Array<{ event: string; data: string }>) => new ReadableStream({ start(c) { events.forEach(e => c.enqueue(e)); c.close() } })
const staged = (id: string) => ({ phase: 'staged' as const, current_version: '0.5.1', version: '0.5.2', id })
const mountHook = async (waitForReady = false) => {
  const h = renderHook(() => useUpdateSettings())
  await waitFor(() => expect(waitForReady ? h.result.current.installResult?.apply_ready : h.result.current.operation).toBe(waitForReady ? true : 'idle'))
  return h
}

afterEach(() => { vi.useRealTimers(); vi.mocked(getUpdateStatus).mockResolvedValue({ phase: 'idle', current_version: '0.5.1' }) })

it('retains the install stream cause and correlation when returning to idle', async () => {
  vi.mocked(installUpdateStream).mockResolvedValue(sse({ event: 'error', data: JSON.stringify({
    message: 'Install failed', code: 'api.update.installFailed', request_id: 'update-request',
    details: { detail: 'download checksum mismatch', operation: 'update.install', backend_version: '0.5.0', platform: 'windows/amd64' },
  }) }))
  const { result } = await mountHook()
  act(() => result.current.onInstall())
  await waitFor(() => expect(result.current.error).toContain('download checksum mismatch'))
  expect(result.current.error).toContain('update-request')
  expect(result.current.error).toContain('api.update.installFailed')
  expect(result.current.operation).toBe('idle')
  expect(result.current.installResult).toBeNull()
})

it('restores a staged update after remounting and reports/recovers truncated install streams', async () => {
  vi.mocked(getUpdateStatus).mockResolvedValueOnce(staged('staged'))
  const h1 = await mountHook(true)
  expect(h1.result.current.installResult).toMatchObject({ installed_version: '0.5.2', apply_ready: true })
  expect(h1.result.current.operation).toBe('idle'); h1.unmount()

  vi.mocked(installUpdateStream).mockResolvedValueOnce(sse())
  const h2 = await mountHook()
  act(() => h2.result.current.onInstall())
  await waitFor(() => expect(h2.result.current.error).toBeTruthy())
  expect(h2.result.current.installResult).toBeNull(); h2.unmount()

  vi.mocked(getUpdateStatus).mockResolvedValueOnce({ phase: 'idle', current_version: '0.5.1' }).mockResolvedValueOnce(staged('downloaded'))
  vi.mocked(installUpdateStream).mockResolvedValueOnce(sse())
  const h3 = await mountHook()
  act(() => h3.result.current.onInstall())
  await waitFor(() => expect(h3.result.current.installResult).toMatchObject({ apply_ready: true, installed_version: '0.5.2' }))
  h3.unmount()
})

it('retains a retryable staged package after helper handoff fails and monitors lost apply responses', async () => {
  const s = staged('retry')
  vi.mocked(getUpdateStatus).mockResolvedValueOnce(s).mockResolvedValueOnce(s)
  vi.mocked(applyUpdate).mockRejectedValueOnce(new Error('Helper could not start')).mockResolvedValueOnce({ status: 'restarting', id: 'retry', version: '0.5.2' })
  const h1 = await mountHook(true)
  await act(async () => h1.result.current.onApply())
  await waitFor(() => expect(h1.result.current.error).toBe('Helper could not start'))
  expect(h1.result.current.installResult?.apply_ready).toBe(true); expect(h1.result.current.operation).toBe('idle')
  await act(async () => h1.result.current.onApply())
  await waitFor(() => expect(h1.result.current.operation).toBe('restarting'))
  expect(scheduleFrontendReloadAfterUpdate).toHaveBeenCalledWith({ status: 'restarting', id: 'retry', version: '0.5.2' }, expect.anything())
  h1.unmount()

  vi.mocked(getUpdateStatus).mockResolvedValueOnce(staged('accepted')).mockResolvedValueOnce({ phase: 'waiting', current_version: '0.5.1', version: '0.5.2', id: 'accepted' })
  vi.mocked(applyUpdate).mockRejectedValueOnce(new Error('Connection closed'))
  const h2 = await mountHook(true)
  act(() => h2.result.current.onApply())
  await waitFor(() => expect(h2.result.current.operation).toBe('restarting'))
  expect(h2.result.current.installResult).toBeNull()
  expect(scheduleFrontendReloadAfterUpdate).toHaveBeenCalledWith({ id: 'accepted', version: '0.5.2' }, expect.anything())
  h2.unmount()
})

it('keeps restart timeout visible across polls and clears transient polling failures on recovery', async () => {
  vi.useFakeTimers(); vi.mocked(scheduleFrontendReloadAfterUpdate).mockClear()
  vi.mocked(getUpdateStatus).mockResolvedValue({ phase: 'waiting', current_version: '0.5.1', version: '0.5.2', id: 'slow-update' })
  const h1 = renderHook(() => useUpdateSettings())
  try {
    await act(async () => {}); expect(scheduleFrontendReloadAfterUpdate).toHaveBeenCalledOnce()
    act(() => vi.mocked(scheduleFrontendReloadAfterUpdate).mock.calls[0][1].onError('timeout'))
    const timeout = h1.result.current.error; expect(timeout).toBeTruthy()
    await act(async () => { await vi.advanceTimersByTimeAsync(4000) })
    expect(h1.result.current.error).toBe(timeout); expect(scheduleFrontendReloadAfterUpdate).toHaveBeenCalledOnce()
    vi.mocked(getUpdateStatus).mockResolvedValue(staged('slow-update'))
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    vi.mocked(applyUpdate).mockResolvedValueOnce({ status: 'restarting', version: '0.5.2', id: 'slow-update' })
    await act(async () => h1.result.current.onApply())
    expect(scheduleFrontendReloadAfterUpdate).toHaveBeenCalledTimes(2)
    expect(h1.result.current.operation).toBe('restarting'); expect(h1.result.current.error).toBeNull()
  } finally { h1.unmount() }

  vi.mocked(getUpdateStatus).mockRejectedValueOnce(new Error('Backend unavailable')).mockResolvedValue(staged('recovered'))
  const h2 = renderHook(() => useUpdateSettings())
  try {
    await act(async () => {}); expect(h2.result.current.error).toBe('Backend unavailable')
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(h2.result.current.installResult?.apply_ready).toBe(true); expect(h2.result.current.error).toBeNull()
  } finally { h2.unmount() }
})

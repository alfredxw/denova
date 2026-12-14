import { afterEach, expect, it, vi } from 'vitest'
import type { UpdateStatus } from './types'
import { scheduleFrontendReloadAfterUpdate, UPDATE_RELOAD_TIMEOUT_MS } from './update-reload'

afterEach(() => vi.useRealTimers())

it('waits for matching transaction and version before refreshing, and stops on failure/timeout/unmount', async () => {
  vi.useFakeTimers()
  const reload = vi.fn(), onError = vi.fn(), target = { id: 'update', version: 'v0.5.2' }
  const pollBackend = vi.fn<() => Promise<UpdateStatus>>()
    .mockResolvedValueOnce({ id: 'update', phase: 'waiting', current_version: '0.5.1' })
    .mockResolvedValueOnce({ id: 'other-update', phase: 'succeeded', current_version: '0.5.2' })
    .mockResolvedValueOnce({ id: 'update', phase: 'succeeded', current_version: '0.5.1' })
    .mockResolvedValue({ id: 'update', phase: 'succeeded', current_version: '0.5.2' })
  const cancel = scheduleFrontendReloadAfterUpdate(target, { pollBackend, reload, onError, currentHref: 'http://localhost/settings?language=zh' })
  await vi.advanceTimersByTimeAsync(3000); expect(reload).not.toHaveBeenCalled()
  await vi.advanceTimersByTimeAsync(1000)
  expect(reload).toHaveBeenCalledOnce(); expect(reload.mock.calls[0][0]).toContain('language=zh&denova_reload=v0.5.2-'); expect(onError).not.toHaveBeenCalled(); cancel()

  reload.mockClear(); pollBackend.mockReset().mockResolvedValue({ id: 'update', phase: 'failed', current_version: '0.5.1', log_path: 'apply.log' })
  scheduleFrontendReloadAfterUpdate(target, { pollBackend, reload, onError })
  await vi.advanceTimersByTimeAsync(2000)
  expect(onError).toHaveBeenCalledWith('failed', expect.objectContaining({ log_path: 'apply.log' })); expect(pollBackend).toHaveBeenCalledTimes(1)

  onError.mockClear(); pollBackend.mockRejectedValue(new Error('connection refused'))
  scheduleFrontendReloadAfterUpdate(target, { pollBackend, reload, onError })
  await vi.advanceTimersByTimeAsync(UPDATE_RELOAD_TIMEOUT_MS + 1000); expect(onError).toHaveBeenCalledWith('timeout')

  onError.mockClear()
  scheduleFrontendReloadAfterUpdate(target, { pollBackend, reload, onError })()
  await vi.advanceTimersByTimeAsync(UPDATE_RELOAD_TIMEOUT_MS)
  expect(onError).not.toHaveBeenCalled(); expect(reload).not.toHaveBeenCalled()
})

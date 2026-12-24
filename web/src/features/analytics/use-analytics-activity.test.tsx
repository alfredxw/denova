import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useInteractiveStore } from '@/features/interactive/stores/interactive-store'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { ANALYTICS_PREFERENCES_CHANGED, fetchAnalyticsPreferences, recordActivity } from './api'
import { useAnalyticsActivity } from './use-analytics-activity'

vi.mock('./api', () => ({ ANALYTICS_PREFERENCES_CHANGED: 'denova:analytics-preferences-changed', fetchAnalyticsPreferences: vi.fn(), recordActivity: vi.fn() }))
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const emitPrefs = (enabled: boolean) => act(() => window.dispatchEvent(new CustomEvent(ANALYTICS_PREFERENCES_CHANGED, { detail: { enabled, notice_seen: true, available: true } })))

describe('content-free foreground activity', () => {
  beforeEach(() => {
    vi.useFakeTimers(); vi.clearAllMocks()
    vi.spyOn(document, 'hasFocus').mockReturnValue(true); vi.spyOn(performance, 'now').mockImplementation(() => Date.now())
    vi.mocked(fetchAnalyticsPreferences).mockResolvedValue({ enabled: true, notice_seen: true, available: true })
    vi.mocked(recordActivity).mockResolvedValue({})
    useWorkspaceStore.setState({ mode: 'ide' }); useInteractiveStore.setState({ snapshot: null })
  })
  afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks() })

  it('does not count empty Writing/Game destinations as reading', async () => {
    const writing = renderHook(() => useAnalyticsActivity(false, false))
    await advance(31_000); writing.unmount()
    useWorkspaceStore.setState({ mode: 'interactive' }); renderHook(() => useAnalyticsActivity(false, true))
    await advance(31_000); expect(recordActivity).not.toHaveBeenCalled()
  })

  it('pauses background reading and sends only the fixed feature category', async () => {
    renderHook(() => useAnalyticsActivity(false, true)); await act(async () => {}); await advance(29_000)
    act(() => window.dispatchEvent(new Event('blur'))); await advance(60_000); expect(recordActivity).not.toHaveBeenCalled()
    act(() => window.dispatchEvent(new Event('focus'))); await advance(1000); expect(recordActivity).toHaveBeenCalledExactlyOnceWith('writing')
  })

  it('does not carry reading time across disabling and re-enabling statistics', async () => {
    renderHook(() => useAnalyticsActivity(false, true)); await act(async () => {}); await advance(29_000)
    emitPrefs(false); await advance(60_000); emitPrefs(true); await advance(29_000); expect(recordActivity).not.toHaveBeenCalled()
    await advance(1000); expect(recordActivity).toHaveBeenCalledExactlyOnceWith('writing')
  })
})

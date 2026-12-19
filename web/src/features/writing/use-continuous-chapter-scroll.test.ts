import { describe, expect, it, vi } from 'vitest'
import {
  CHAPTER_END_TOLERANCE_PX,
  CHAPTER_SWIPE_THRESHOLD_PX,
  ContinuousChapterScrollController,
  isAtChapterEnd,
  isAtChapterStart,
  isContinuousChapterScrollEnabled,
  type ChapterScrollMetrics,
  type ContinuousChapterScrollControllerOptions,
} from './use-continuous-chapter-scroll'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createHarness(overrides: Partial<ContinuousChapterScrollControllerOptions> = {}) {
  let enabled = true
  let atEnd = true
  let atStart = false
  let blocked = false
  const lockHistory: boolean[] = []
  const onOpenNextChapter = vi.fn(overrides.onOpenNextChapter ?? (async () => true))
  const onOpenPreviousChapter = vi.fn(overrides.onOpenPreviousChapter ?? (async () => true))
  const controller = new ContinuousChapterScrollController({
    isEnabled: () => enabled,
    isAtEnd: () => atEnd,
    isAtStart: () => atStart,
    isBlocked: () => blocked,
    ...overrides,
    onOpenNextChapter,
    onOpenPreviousChapter,
    onNavigatingChange: (navigating) => lockHistory.push(navigating),
  })
  return {
    controller,
    onOpenNextChapter,
    onOpenPreviousChapter,
    lockHistory,
    setEnabled: (value: boolean) => { enabled = value },
    setAtEnd: (value: boolean) => { atEnd = value },
    setAtStart: (value: boolean) => { atStart = value },
    setBlocked: (value: boolean) => { blocked = value },
  }
}

const point = (x: number, y: number) => ({ clientX: x, clientY: y })

async function flushPromises() {
  await Promise.resolve()
  await Promise.resolve()
}

describe('isAtChapterEnd', () => {
  it('detects the end within the 8px tolerance', () => {
    expect(CHAPTER_END_TOLERANCE_PX).toBe(8)
    expect(isAtChapterEnd({ scrollTop: 200, clientHeight: 300, scrollHeight: 500 })).toBe(true)
    expect(isAtChapterEnd({ scrollTop: 192, clientHeight: 300, scrollHeight: 500 })).toBe(true)
    expect(isAtChapterEnd({ scrollTop: 191, clientHeight: 300, scrollHeight: 500 })).toBe(false)
  })

  it('treats content shorter than the viewport and empty chapters as at the end', () => {
    expect(isAtChapterEnd({ scrollTop: 0, clientHeight: 800, scrollHeight: 120 })).toBe(true)
    expect(isAtChapterEnd({ scrollTop: 0, clientHeight: 800, scrollHeight: 807 })).toBe(true)
    expect(isAtChapterEnd({ scrollTop: 0, clientHeight: 0, scrollHeight: 0 })).toBe(true)
  })
})

describe('isAtChapterStart', () => {
  it('detects the top within the 8px tolerance', () => {
    expect(isAtChapterStart({ scrollTop: 0, clientHeight: 300, scrollHeight: 900 })).toBe(true)
    expect(isAtChapterStart({ scrollTop: 8, clientHeight: 300, scrollHeight: 900 })).toBe(true)
    expect(isAtChapterStart({ scrollTop: 9, clientHeight: 300, scrollHeight: 900 })).toBe(false)
  })
})

describe('isContinuousChapterScrollEnabled', () => {
  const allowed = {
    mobileShell: true,
    active: true,
    richTextMode: true,
    hasNextChapter: true,
    containerVisible: true,
    hasTextSelection: false,
    hostileOverlayOpen: false,
    composing: false,
  }

  it('requires every mobile, active, rich-text, visibility, and next-chapter condition', () => {
    expect(isContinuousChapterScrollEnabled(allowed)).toBe(true)
    expect(isContinuousChapterScrollEnabled({ ...allowed, mobileShell: false })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, active: false })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, richTextMode: false })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, hasNextChapter: false })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, containerVisible: false })).toBe(false)
  })

  it('disables gestures when text is selected, a hostile overlay/search is open, or IME is composing', () => {
    expect(isContinuousChapterScrollEnabled({ ...allowed, hasTextSelection: true })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, hostileOverlayOpen: true })).toBe(false)
    expect(isContinuousChapterScrollEnabled({ ...allowed, composing: true })).toBe(false)
  })

  it('allows previous-only chapters and rejects chapters with neither neighbour', () => {
    expect(isContinuousChapterScrollEnabled({ ...allowed, hasNextChapter: false, hasPreviousChapter: true })).toBe(true)
    expect(isContinuousChapterScrollEnabled({ ...allowed, hasNextChapter: false, hasPreviousChapter: false })).toBe(false)
  })
})

describe('ContinuousChapterScrollController touch gestures', () => {
  it('does not accumulate distance while the chapter is not at its end', () => {
    const harness = createHarness()
    harness.setAtEnd(false)
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 300)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()

    harness.setAtEnd(true)
    expect(harness.controller.handleTouchMove([point(100, 280)])).toBe(false)
    expect(harness.controller.handleTouchMove([point(100, 272)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
    expect(harness.controller.handleTouchMove([point(100, 244)])).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })

  it('triggers once at 56px while still at the end without waiting for touchend', async () => {
    const pending = deferred<boolean>()
    const harness = createHarness({ onOpenNextChapter: () => pending.promise })
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 380)])).toBe(false)
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
    expect(harness.controller.navigating).toBe(true)
    expect(harness.lockHistory).toEqual([true])

    expect(harness.controller.handleTouchMove([point(100, 200)])).toBe(false)
    expect(harness.controller.handleWheel(0, 120)).toBe(false)
    harness.controller.handleTouchEnd()
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 300)])).toBe(false)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)

    pending.resolve(true)
    await flushPromises()
    expect(harness.controller.navigating).toBe(true)
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 300)])).toBe(false)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })

  it('ignores horizontal swipes', () => {
    const harness = createHarness()
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(180, 390)])).toBe(false)
    expect(harness.controller.handleTouchMove([point(260, 380)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
  })

  it('ignores multi-finger gestures', () => {
    const harness = createHarness()
    harness.controller.handleTouchStart([point(100, 400), point(140, 400)])
    expect(harness.controller.handleTouchMove([point(100, 300), point(140, 300)])).toBe(false)
    expect(harness.controller.handleTouchMove([point(100, 300)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
    harness.controller.handleTouchEnd()

    harness.controller.handleTouchStart([point(100, 400)])
    harness.controller.handleTouchStart([point(100, 400), point(140, 400)])
    expect(harness.controller.handleTouchMove([point(100, 300)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
    harness.controller.handleTouchEnd()

    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })

  it('triggers for short and empty chapters that are already at the end', () => {
    const shortMetrics: ChapterScrollMetrics = { scrollTop: 0, clientHeight: 800, scrollHeight: 120 }
    const emptyMetrics: ChapterScrollMetrics = { scrollTop: 0, clientHeight: 0, scrollHeight: 0 }
    let metrics = shortMetrics
    const harness = createHarness({
      isAtEnd: () => isAtChapterEnd(metrics),
      onOpenNextChapter: vi.fn(async () => true),
    })
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 400 - CHAPTER_SWIPE_THRESHOLD_PX)])).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)

    metrics = emptyMetrics
    const emptyHarness = createHarness({
      isAtEnd: () => isAtChapterEnd(metrics),
      onOpenNextChapter: vi.fn(async () => true),
    })
    emptyHarness.controller.handleTouchStart([point(100, 400)])
    expect(emptyHarness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    expect(emptyHarness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })

  it('resets the lock when navigation fails or throws, allowing a retry', async () => {
    const onOpenNextChapter = vi.fn()
      .mockResolvedValueOnce(false)
      .mockRejectedValueOnce(new Error('save failed'))
      .mockResolvedValueOnce(true)
    const harness = createHarness({ onOpenNextChapter })
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    expect(harness.controller.navigating).toBe(true)
    await flushPromises()
    expect(harness.controller.navigating).toBe(false)

    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    await flushPromises()
    expect(harness.controller.navigating).toBe(false)

    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    await flushPromises()
    expect(harness.controller.navigating).toBe(true)
    expect(onOpenNextChapter).toHaveBeenCalledTimes(3)
  })

  it('unlocks on reset and ignores late completions from the previous attempt', async () => {
    const pending = deferred<boolean>()
    const harness = createHarness({ onOpenNextChapter: () => pending.promise })
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    harness.controller.reset()
    expect(harness.controller.navigating).toBe(false)
    pending.resolve(false)
    await flushPromises()
    expect(harness.controller.navigating).toBe(false)
  })

  it('disables touch and wheel input while blocked by selection or a search overlay', () => {
    const harness = createHarness()
    harness.setBlocked(true)
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(false)
    expect(harness.controller.handleWheel(0, 100)).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()

    harness.setBlocked(false)
    harness.controller.handleTouchStart([point(100, 400)])
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })
})

describe('ContinuousChapterScrollController previous-chapter gestures', () => {
  it('opens the previous chapter when pulling down at the start, but not below the threshold', () => {
    const harness = createHarness()
    harness.setAtEnd(false)
    harness.setAtStart(true)
    harness.controller.handleTouchStart([point(100, 300)])
    expect(harness.controller.handleTouchMove([point(100, 330)])).toBe(false)
    expect(harness.onOpenPreviousChapter).not.toHaveBeenCalled()
    expect(harness.controller.handleTouchMove([point(100, 356)])).toBe(true)
    expect(harness.onOpenPreviousChapter).toHaveBeenCalledTimes(1)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
    expect(harness.controller.navigating).toBe(true)
  })

  it('does not accumulate a previous gesture when the chapter is not at the start', () => {
    const harness = createHarness()
    harness.setAtStart(false)
    harness.controller.handleTouchStart([point(100, 300)])
    expect(harness.controller.handleTouchMove([point(100, 400)])).toBe(false)
    expect(harness.onOpenPreviousChapter).not.toHaveBeenCalled()
  })

  it('treats upward wheel deltas as a previous-chapter fallback only at the start', () => {
    const harness = createHarness()
    harness.setAtEnd(false)
    expect(harness.controller.handleWheel(0, -100)).toBe(false)
    harness.setAtStart(true)
    expect(harness.controller.handleWheel(0, -30)).toBe(false)
    expect(harness.controller.handleWheel(0, -26)).toBe(true)
    expect(harness.onOpenPreviousChapter).toHaveBeenCalledTimes(1)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
  })

  it('resets the previous-chapter lock after a failed attempt', async () => {
    const onOpenPreviousChapter = vi.fn()
      .mockResolvedValueOnce(false)
      .mockResolvedValueOnce(true)
    const harness = createHarness({ onOpenPreviousChapter })
    harness.setAtEnd(false)
    harness.setAtStart(true)
    await expect(harness.controller.openPreviousChapter()).resolves.toBe(false)
    expect(harness.controller.navigating).toBe(false)
    await expect(harness.controller.openPreviousChapter()).resolves.toBe(true)
    expect(harness.controller.navigating).toBe(true)
    expect(onOpenPreviousChapter).toHaveBeenCalledTimes(2)
  })
})

describe('ContinuousChapterScrollController wheel fallback', () => {
  it('accumulates downward wheel deltas only at the end and triggers once', () => {
    const harness = createHarness()
    harness.setAtEnd(false)
    expect(harness.controller.handleWheel(0, 100)).toBe(false)
    harness.setAtEnd(true)
    expect(harness.controller.handleWheel(0, 30)).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
    expect(harness.controller.handleWheel(0, 26)).toBe(true)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
    expect(harness.controller.navigating).toBe(true)
    expect(harness.controller.handleWheel(0, 100)).toBe(false)
    expect(harness.onOpenNextChapter).toHaveBeenCalledTimes(1)
  })

  it('resets accumulated wheel distance on upward or horizontal wheel input', () => {
    const harness = createHarness()
    expect(harness.controller.handleWheel(0, 40)).toBe(false)
    expect(harness.controller.handleWheel(0, -20)).toBe(false)
    expect(harness.controller.handleWheel(0, 30)).toBe(false)
    expect(harness.controller.handleWheel(100, 20)).toBe(false)
    expect(harness.controller.handleWheel(0, 30)).toBe(false)
    expect(harness.controller.handleWheel(0, 26)).toBe(true)
  })

  it('does not trigger when disabled or when there is no next chapter callback', () => {
    const harness = createHarness()
    harness.setEnabled(false)
    expect(harness.controller.handleWheel(0, 100)).toBe(false)
    expect(harness.controller.handleTouchMove([point(100, 344)])).toBe(false)
    expect(harness.onOpenNextChapter).not.toHaveBeenCalled()
  })
})

describe('ContinuousChapterScrollController manual open', () => {
  it('uses the same lock and resets on failure', async () => {
    const onOpenNextChapter = vi.fn()
      .mockResolvedValueOnce(false)
      .mockResolvedValueOnce(true)
    const harness = createHarness({ onOpenNextChapter })

    await expect(harness.controller.openNextChapter()).resolves.toBe(false)
    expect(harness.controller.navigating).toBe(false)
    await expect(harness.controller.openNextChapter()).resolves.toBe(true)
    expect(harness.controller.navigating).toBe(true)
    expect(harness.controller.handleWheel(0, 100)).toBe(false)
  })
})

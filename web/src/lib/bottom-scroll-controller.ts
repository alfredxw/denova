export const DEFAULT_BOTTOM_THRESHOLD = 12
export const UPWARD_SCROLL_KEYS = new Set(['ArrowUp', 'PageUp', 'Home'])
export interface DeferredBottomScrollScheduler { cancel: () => void; schedule: (scrollNow: () => void, shouldContinue: () => boolean) => void }

export const isElementNearBottom = (element: HTMLElement, threshold = DEFAULT_BOTTOM_THRESHOLD): boolean =>
  element.scrollHeight - element.scrollTop - element.clientHeight <= threshold

/** Coalesces bottom writes so one scroll container is written at most once per frame. */
export function createDeferredBottomScrollScheduler(): DeferredBottomScrollScheduler {
  let frameID: number | null = null
  let pending: { scrollNow: () => void; shouldContinue: () => boolean } | null = null
  return {
    cancel: () => { pending = null; if (frameID !== null) { cancelAnimationFrame(frameID); frameID = null } },
    schedule: (scrollNow, shouldContinue) => {
      pending = { scrollNow, shouldContinue }
      if (frameID !== null) return
      frameID = requestAnimationFrame(() => {
        frameID = null
        const req = pending
        pending = null
        if (req?.shouldContinue()) req.scrollNow()
      })
    },
  }
}

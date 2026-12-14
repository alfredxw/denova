import { useCallback, useEffect, useLayoutEffect, useRef, type KeyboardEvent, type UIEvent, type WheelEvent } from 'react'
import { createDeferredBottomScrollScheduler, DEFAULT_BOTTOM_THRESHOLD, isElementNearBottom, UPWARD_SCROLL_KEYS } from '@/lib/bottom-scroll-controller'

/** Keeps streaming panes pinned to the bottom until an upward scroll intent unlocks it. */
export function useBottomScrollLock<T extends HTMLElement>({ enabled = true, resetKey, contentKey, bottomThreshold = DEFAULT_BOTTOM_THRESHOLD }: {
  enabled?: boolean; resetKey?: string | number; contentKey?: string | number; bottomThreshold?: number
} = {}) {
  const ref = useRef<T | null>(null)
  const lockedRef = useRef(true)
  const lastScrollTopRef = useRef(0)
  const schedulerRef = useRef(createDeferredBottomScrollScheduler())

  const cancel = useCallback(() => schedulerRef.current.cancel(), [])
  const schedule = useCallback(() => {
    if (!enabled || !lockedRef.current) return
    schedulerRef.current.schedule(() => {
      const el = ref.current
      if (!el) return
      el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
      lastScrollTopRef.current = el.scrollTop
    }, () => enabled && lockedRef.current)
  }, [enabled])

  const lockToBottom = useCallback(() => { lockedRef.current = true; schedule() }, [schedule])
  const unlockFromBottom = useCallback(() => { lockedRef.current = false; cancel() }, [cancel])

  const onScroll = useCallback((e: UIEvent<T>) => {
    if (!enabled) return
    const el = e.currentTarget
    if (isElementNearBottom(el, bottomThreshold)) lockedRef.current = true
    else if (el.scrollTop < lastScrollTopRef.current - 1) unlockFromBottom()
    lastScrollTopRef.current = el.scrollTop
  }, [bottomThreshold, enabled, unlockFromBottom])

  const onWheel = useCallback((e: WheelEvent<T>) => { if (enabled && e.deltaY < 0) unlockFromBottom() }, [enabled, unlockFromBottom])
  const onKeyDown = useCallback((e: KeyboardEvent<T>) => { if (enabled && UPWARD_SCROLL_KEYS.has(e.key)) unlockFromBottom() }, [enabled, unlockFromBottom])

  useLayoutEffect(() => { lockedRef.current = true; schedule(); return cancel }, [cancel, resetKey, schedule])
  useLayoutEffect(() => { schedule() }, [contentKey, schedule])
  useEffect(() => {
    const el = ref.current
    if (!enabled || !el) return
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(schedule) : null
    const mo = typeof MutationObserver !== 'undefined' ? new MutationObserver(schedule) : null
    ro?.observe(el)
    mo?.observe(el, { childList: true, characterData: true, subtree: true })
    return () => { ro?.disconnect(); mo?.disconnect() }
  }, [enabled, schedule])
  useEffect(() => cancel, [cancel])

  return { ref, onScroll, onWheel, onKeyDown, lockToBottom, unlockFromBottom, isLockedToBottom: () => lockedRef.current }
}

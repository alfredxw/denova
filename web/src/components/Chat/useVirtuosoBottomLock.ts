import { useCallback, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type PointerEvent, type TouchEvent, type UIEvent, type WheelEvent } from 'react'
import { useReducedMotionConfig } from 'motion/react'
import type { VirtuosoHandle } from 'react-virtuoso'
import { DEFAULT_BOTTOM_THRESHOLD, isElementNearBottom, UPWARD_SCROLL_KEYS } from '@/lib/bottom-scroll-controller'

export const VIRTUOSO_BOTTOM_THRESHOLD = DEFAULT_BOTTOM_THRESHOLD
export type AfterContentAnchorMode = 'auto' | 'position'
const DOWNWARD_SCROLL_KEYS = new Set(['ArrowDown', 'PageDown', 'End', ' '])

export interface ScrollElementBottomIntoViewOptions {
  bottomInsetPx?: number
  visibleBottomPx?: number
  lockAfterScroll?: boolean
}

interface VirtuosoBottomLockOptions {
  resetKey?: string
  resetPosition?: 'start' | 'end'
  itemCount: number
  autoFollowEnabled: boolean
  revealAfterContent?: boolean
  visible?: boolean
  bottomInsetPx?: number
  awayFromBottomThreshold?: number
  resolveScroller?: () => HTMLElement | null
}

/** Coordinates bottom-following for Virtuoso chat timelines without fighting user scroll intent. */
export function useVirtuosoBottomLock({
  resetKey, resetPosition = 'end', itemCount, autoFollowEnabled, revealAfterContent = false,
  visible = true, bottomInsetPx = 0, awayFromBottomThreshold = 160, resolveScroller,
}: VirtuosoBottomLockOptions) {
  const reducedMotion = useReducedMotionConfig()
  const virtuosoRef = useRef<VirtuosoHandle | null>(null)
  const scrollerElRef = useRef<HTMLElement | null>(null)
  const lockedRef = useRef(resetPosition === 'end')
  const followIdleBottomRef = useRef(!autoFollowEnabled && resetPosition === 'end')
  const pausedForAfterContentRef = useRef(false)
  const afterContentRevealPendingRef = useRef(false)
  // When the reader scrolls away from the bottom during a live run, a growing
  // tail row can make Virtuoso apply upward-scroll compensation that moves the
  // viewport back down. Keep the reader's anchor and ignore that programmatic
  // shift unless the user explicitly scrolls downward again.
  const readingAnchorTopRef = useRef<number | null>(null)
  const lastDownwardIntentAtRef = useRef(0)
  const scrollbarDragRef = useRef(false)
  const pointerDownwardRef = useRef(false)
  const touchGestureYRef = useRef<number | null>(null)
  const touchDownwardRef = useRef(false)
  const afterContentAnchorRef = useRef<{ kind: 'bottom' } | { kind: 'position'; scrollTop: number } | null>(null)
  const pointerYRef = useRef<number | null>(null)
  const autoFollowRef = useRef(autoFollowEnabled)
  const prevAutoFollowRef = useRef(autoFollowEnabled)
  const visibleRef = useRef(visible)
  const prevVisibleRef = useRef(visible)
  autoFollowRef.current = autoFollowEnabled
  visibleRef.current = visible
  const [isAwayFromBottom, setIsAwayFromBottom] = useState(false)

  const getScroller = useCallback(() => {
    const el = scrollerElRef.current || resolveScroller?.() || null
    if (el) scrollerElRef.current = el
    return el
  }, [resolveScroller])

  const updateAway = useCallback((el = getScroller()) => {
    if (!visibleRef.current) return
    const away = Boolean(
      el && itemCount > 0 && el.scrollHeight > el.clientHeight
      && el.scrollHeight - el.scrollTop - el.clientHeight > awayFromBottomThreshold
      && !(autoFollowRef.current && lockedRef.current),
    )
    setIsAwayFromBottom((prev) => (prev === away ? prev : away))
  }, [awayFromBottomThreshold, getScroller, itemCount])

  const unlockByUser = useCallback(() => {
    lockedRef.current = false
    followIdleBottomRef.current = false
    pausedForAfterContentRef.current = false
    afterContentRevealPendingRef.current = false
    afterContentAnchorRef.current = null
    readingAnchorTopRef.current = null
    updateAway()
  }, [updateAway])

  const resetAfterContentInteraction = useCallback(() => { afterContentAnchorRef.current = null }, [])

  const markDownwardIntent = useCallback(() => {
    lastDownwardIntentAtRef.current = Date.now()
  }, [])

  const hasRecentDownwardIntent = useCallback(() => (
    scrollbarDragRef.current || Date.now() - lastDownwardIntentAtRef.current < 300
  ), [])

  const scrollToEndNow = useCallback((behavior: 'auto' | 'smooth' = 'auto') => {
    if (itemCount <= 0) { setIsAwayFromBottom(false); return }
    const effectiveBehavior = behavior === 'smooth' && !reducedMotion ? 'smooth' : 'auto'
    if (effectiveBehavior === 'smooth') {
      const el = getScroller()
      if (el && el.scrollHeight > el.clientHeight && typeof el.scrollTo === 'function') {
        el.scrollTo({ top: Math.max(0, el.scrollHeight - el.clientHeight), behavior: 'smooth' })
        setIsAwayFromBottom(false)
        return
      }
    }
    virtuosoRef.current?.scrollToIndex({ index: 'LAST', align: 'end', behavior: effectiveBehavior })
    const el = getScroller()
    if (el && effectiveBehavior === 'auto') el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
    setIsAwayFromBottom(false)
  }, [getScroller, itemCount, reducedMotion])

  const syncingTailRef = useRef(false)
  const syncStreamingTailLayout = useCallback(() => {
    if (syncingTailRef.current || !autoFollowRef.current || !visibleRef.current || !lockedRef.current || afterContentAnchorRef.current) return
    syncingTailRef.current = true
    try {
      const el = getScroller()
      if (!el) return
      const rows = el.querySelectorAll<HTMLElement>('[data-nova-chat-tail-row]')
      const tail = rows.item(rows.length - 1)
      if (!tail) { scrollToEndNow(); return }
      const spacer = el.querySelector<HTMLElement>('[data-nova-chat-bottom-spacer]')
      const contentBottom = spacer ? spacer.getBoundingClientRect().top : tail.getBoundingClientRect().bottom
      const delta = contentBottom - (el.getBoundingClientRect().bottom - Math.max(0, bottomInsetPx || 0))
      if (delta > 0.5) el.scrollTop += delta
    } finally {
      syncingTailRef.current = false
    }
  }, [bottomInsetPx, getScroller, scrollToEndNow])

  const syncIdleBottomLayout = useCallback(() => {
    if (!visibleRef.current || afterContentAnchorRef.current) return
    const el = getScroller()
    if (revealAfterContent && !followIdleBottomRef.current) {
      if (afterContentRevealPendingRef.current && el && el.clientHeight > 0) {
        const reveal = el.querySelector<HTMLElement>('[data-nova-chat-after-content-reveal]')
        if (reveal) {
          afterContentRevealPendingRef.current = false
          const delta = reveal.getBoundingClientRect().bottom - (el.getBoundingClientRect().bottom - Math.max(0, bottomInsetPx || 0))
          if (delta > 0.5) {
            if (typeof el.scrollTo === 'function') el.scrollTo({ top: el.scrollTop + delta, behavior: reducedMotion ? 'auto' : 'smooth' })
            else el.scrollTop += delta
          }
        }
      }
      updateAway(el)
      return
    }
    if (followIdleBottomRef.current && lockedRef.current) {
      if (el) {
        el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
        if (itemCount > 0 && !el.querySelector('[data-nova-chat-tail-row]')) virtuosoRef.current?.scrollToIndex({ index: 'LAST', align: 'end', behavior: 'auto' })
      }
    }
    updateAway(el)
  }, [bottomInsetPx, getScroller, itemCount, reducedMotion, revealAfterContent, updateAway])

  const scrollerRef = useCallback((el: HTMLElement | Window | null) => {
    scrollerElRef.current = el instanceof HTMLElement ? el : null
    if (el instanceof HTMLElement) updateAway(el)
  }, [updateAway])

  const onScroll = useCallback((e: UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget
    scrollerElRef.current = el
    const anchor = readingAnchorTopRef.current
    if (!lockedRef.current && anchor !== null && el.scrollTop > anchor + 1 && !hasRecentDownwardIntent()) {
      el.scrollTop = anchor
      updateAway(el)
      return
    }
    if (isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)) {
      if (autoFollowRef.current) {
        lockedRef.current = true
        readingAnchorTopRef.current = null
      }
    } else if (!lockedRef.current) {
      readingAnchorTopRef.current = el.scrollTop
    } else if (pointerYRef.current !== null) {
      lockedRef.current = false
      readingAnchorTopRef.current = el.scrollTop
    }
    updateAway(el)
  }, [hasRecentDownwardIntent, updateAway])

  const onWheel = useCallback((e: WheelEvent<HTMLDivElement>) => {
    if (e.deltaY !== 0) afterContentAnchorRef.current = null
    if (e.deltaY > 0) markDownwardIntent()
    if (e.deltaY < 0) {
      readingAnchorTopRef.current = null
      unlockByUser()
    }
  }, [markDownwardIntent, unlockByUser])
  const onKeyDown = useCallback((e: KeyboardEvent<HTMLDivElement>) => {
    if (DOWNWARD_SCROLL_KEYS.has(e.key)) markDownwardIntent()
    if (UPWARD_SCROLL_KEYS.has(e.key)) {
      readingAnchorTopRef.current = null
      unlockByUser()
      return
    }
    if (DOWNWARD_SCROLL_KEYS.has(e.key) && !(e.target instanceof Element && e.target.closest('[data-nova-chat-after-content]'))) {
      afterContentAnchorRef.current = null
    }
  }, [markDownwardIntent, unlockByUser])
  const onPointerDown = useCallback((e: PointerEvent<HTMLDivElement>) => {
    // Ignore mouse text-selection drags while tracking touch/pen gestures (and synthetic pointer events without pointerType).
    pointerYRef.current = e.pointerType === 'mouse' ? null : e.clientY
    pointerDownwardRef.current = false
    if (!(e.target instanceof Element && e.target.closest('[data-nova-chat-after-content]'))) {
      afterContentAnchorRef.current = null
      if (e.target === e.currentTarget) {
        scrollbarDragRef.current = true
        markDownwardIntent()
        unlockByUser()
      }
    }
  }, [markDownwardIntent, unlockByUser])
  const onPointerMove = useCallback((e: PointerEvent<HTMLDivElement>) => {
    if (pointerYRef.current === null) return
    if (Math.abs(e.clientY - pointerYRef.current) > 8) afterContentAnchorRef.current = null
    if (e.clientY - pointerYRef.current > 8) {
      pointerDownwardRef.current = false
      readingAnchorTopRef.current = null
      unlockByUser()
    }
    if (e.clientY < pointerYRef.current - 1) {
      pointerDownwardRef.current = true
      markDownwardIntent()
    }
  }, [markDownwardIntent, unlockByUser])

  const onTouchStart = useCallback((event: TouchEvent<HTMLDivElement>) => {
    if (!visibleRef.current) return
    const touch = event.touches[0]
    if (!touch) return
    touchGestureYRef.current = touch.clientY
    touchDownwardRef.current = false
    resetAfterContentInteraction()
  }, [resetAfterContentInteraction])

  const onTouchMove = useCallback((event: TouchEvent<HTMLDivElement>) => {
    const touch = event.touches[0]
    const previousY = touchGestureYRef.current
    if (!touch || previousY === null) return
    touchGestureYRef.current = touch.clientY
    const deltaY = touch.clientY - previousY
    if (Math.abs(deltaY) <= 1) return
    // Touch scrolling can suppress pointermove once the browser takes over the
    // gesture. Track touch events directly so a downward finger drag (scrolling
    // back through history) still releases bottom-follow before the next
    // streaming update resets the viewport.
    if (deltaY > 0) {
      touchDownwardRef.current = false
      readingAnchorTopRef.current = null
      unlockByUser()
    } else {
      touchDownwardRef.current = true
      markDownwardIntent()
    }
  }, [markDownwardIntent, unlockByUser])

  const onTouchEnd = useCallback(() => {
    touchGestureYRef.current = null
    if (touchDownwardRef.current) {
      // Momentum continues after the finger lifts; grant the same grace window
      // as the pointer path so the reading anchor is not treated as a jump.
      lastDownwardIntentAtRef.current = Date.now() + 500
      touchDownwardRef.current = false
    }
  }, [])

  const onPointerEnd = useCallback(() => {
    pointerYRef.current = null
    scrollbarDragRef.current = false
    if (pointerDownwardRef.current) {
      // Touch momentum keeps scrolling after the finger leaves; give it a grace
      // window so the reader-position guard does not mistake it for a layout jump.
      lastDownwardIntentAtRef.current = Date.now() + 500
      pointerDownwardRef.current = false
    }
  }, [])
  const onAtBottomStateChange = useCallback((atBottom: boolean) => {
    if (!atBottom) { updateAway(); return }
    readingAnchorTopRef.current = null
    setIsAwayFromBottom(false)
  }, [updateAway])

  const scrollToBottom = useCallback((behavior: 'auto' | 'smooth' = 'auto') => {
    lockedRef.current = true
    readingAnchorTopRef.current = null
    followIdleBottomRef.current = true
    afterContentRevealPendingRef.current = false
    afterContentAnchorRef.current = null
    scrollToEndNow(behavior)
  }, [scrollToEndNow])

  const beginAfterContentInteraction = useCallback((mode: AfterContentAnchorMode = 'auto', stickyRoot?: HTMLElement | null) => {
    const el = getScroller()
    if (!el) return
    if (mode === 'position') {
      lockedRef.current = false
      followIdleBottomRef.current = false
      pausedForAfterContentRef.current = false
      let scrollTop = el.scrollTop
      if (stickyRoot) {
        const delta = stickyRoot.getBoundingClientRect().top - el.getBoundingClientRect().top
        if (delta < -1) scrollTop = Math.max(0, el.scrollTop + delta)
      }
      afterContentAnchorRef.current = { kind: 'position', scrollTop }
      return
    }
    afterContentAnchorRef.current = isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)
      ? { kind: 'bottom' }
      : { kind: 'position', scrollTop: el.scrollTop }
  }, [getScroller])

  const releaseBottomLock = useCallback(() => { lockedRef.current = false; followIdleBottomRef.current = false; pausedForAfterContentRef.current = false }, [])

  const restoreAfterContentScrollPosition = useCallback(() => {
    const el = getScroller()
    const anchor = afterContentAnchorRef.current
    if (!el || !anchor) return
    el.scrollTop = anchor.kind === 'bottom' ? Math.max(0, el.scrollHeight - el.clientHeight) : anchor.scrollTop
    updateAway(el)
  }, [getScroller, updateAway])

  const scrollElementBottomIntoView = useCallback((element: HTMLElement, options: ScrollElementBottomIntoViewOptions = {}) => {
    const scroller = getScroller()
    if (!scroller) return
    const visibleBottom = options.visibleBottomPx ?? (scroller.getBoundingClientRect().bottom - Math.max(0, options.bottomInsetPx ?? bottomInsetPx))
    const targetBottom = element.getBoundingClientRect().bottom
    if (targetBottom > visibleBottom) scroller.scrollTop += targetBottom - visibleBottom + 12
    if (options.lockAfterScroll) lockedRef.current = true
    updateAway(scroller)
  }, [bottomInsetPx, getScroller, updateAway])

  const scrollToIndex = useCallback((index: number, options?: { align?: 'start' | 'center' | 'end'; behavior?: 'auto' | 'smooth'; offset?: number }) => {
    releaseBottomLock()
    if (itemCount <= 0) return
    const clamped = Math.max(0, Math.min(itemCount - 1, index))
    const behavior = options?.behavior ?? (reducedMotion ? 'auto' : 'smooth')
    virtuosoRef.current?.scrollToIndex({ align: options?.align ?? 'start', offset: options?.offset, index: clamped, behavior })
    updateAway()
  }, [itemCount, reducedMotion, releaseBottomLock, updateAway])

  useLayoutEffect(() => {
    const wasVisible = prevVisibleRef.current
    prevVisibleRef.current = visible
    if (!visible) return
    if (!wasVisible) {
      if (lockedRef.current && itemCount > 0 && (autoFollowRef.current || followIdleBottomRef.current)) {
        afterContentAnchorRef.current = null
        scrollToEndNow('auto')
      }
      updateAway()
    }
  }, [itemCount, scrollToEndNow, updateAway, visible])

  useLayoutEffect(() => {
    const wasAutoFollow = prevAutoFollowRef.current
    prevAutoFollowRef.current = autoFollowEnabled
    if (wasAutoFollow && !autoFollowEnabled && revealAfterContent) {
      const wasLocked = lockedRef.current
      followIdleBottomRef.current = false
      lockedRef.current = false
      pausedForAfterContentRef.current = true
      afterContentRevealPendingRef.current = wasLocked
      if (wasLocked) syncIdleBottomLayout()
    } else if (!wasAutoFollow && autoFollowEnabled && !lockedRef.current) {
      const el = getScroller()
      afterContentRevealPendingRef.current = false
      if (pausedForAfterContentRef.current) {
        pausedForAfterContentRef.current = false
        lockedRef.current = true
        scrollToEndNow()
      } else {
        lockedRef.current = !el || isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)
      }
    }
  }, [autoFollowEnabled, getScroller, revealAfterContent, scrollToEndNow, syncIdleBottomLayout])

  useLayoutEffect(() => {
    afterContentAnchorRef.current = null
    afterContentRevealPendingRef.current = false
    pausedForAfterContentRef.current = false
    readingAnchorTopRef.current = null
    lockedRef.current = resetPosition === 'end'
    followIdleBottomRef.current = !autoFollowRef.current && resetPosition === 'end'
  }, [resetKey, resetPosition])

  useEffect(() => {
    const el = getScroller()
    if (itemCount > 0 && (autoFollowRef.current || followIdleBottomRef.current) && visibleRef.current && lockedRef.current && el && !el.querySelector('[data-nova-chat-tail-row]')) scrollToEndNow()
    updateAway()
  }, [getScroller, itemCount, scrollToEndNow, updateAway])

  return {
    virtuosoRef, scrollerRef, onScroll, onWheel, onKeyDown, onPointerDown, onPointerMove,
    onPointerUp: onPointerEnd, onPointerCancel: onPointerEnd,
    onTouchStart, onTouchMove, onTouchEnd, onTouchCancel: onTouchEnd, onAtBottomStateChange,
    syncStreamingTailLayout, syncIdleBottomLayout, isAwayFromBottom, scrollToBottom,
    beginAfterContentInteraction, releaseBottomLock, resetAfterContentInteraction,
    restoreAfterContentScrollPosition, scrollElementBottomIntoView, scrollToIndex,
  }
}

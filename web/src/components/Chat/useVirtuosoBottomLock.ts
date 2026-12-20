import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { KeyboardEvent, PointerEvent, TouchEvent, UIEvent, WheelEvent } from 'react'
import type { VirtuosoHandle } from 'react-virtuoso'
import { useReducedMotionConfig } from 'motion/react'
import { createDeferredBottomScrollScheduler, DEFAULT_BOTTOM_THRESHOLD, isElementNearBottom, UPWARD_SCROLL_KEYS } from '@/lib/bottom-scroll-controller'
import { useStreamingTailLayout } from './useStreamingTailLayout'

export const VIRTUOSO_BOTTOM_THRESHOLD = DEFAULT_BOTTOM_THRESHOLD
const VIRTUOSO_AWAY_FROM_BOTTOM_THRESHOLD = 160
const DOWNWARD_SCROLL_KEYS = new Set(['ArrowDown', 'PageDown', 'End', ' '])

export interface ScrollElementBottomIntoViewOptions {
  bottomInsetPx?: number
  visibleBottomPx?: number
  lockAfterScroll?: boolean
}

interface VirtuosoBottomLockOptions {
  resetKey?: string
  /** Initial position applied only when the list is mounted or reset. */
  resetPosition?: 'start' | 'end'
  itemCount: number
  autoFollowEnabled: boolean
  /** Preserve the reply; reveal only the footer's data-nova-chat-after-content-reveal anchor. */
  revealAfterContent?: boolean
  /** Keep the large streaming runway only when the live tail can stream prose. */
  reserveStreamingSpace?: boolean
  /** Persistent AgentChat tabs stay mounted under `display: none`; hidden geometry is not measurable. */
  visible?: boolean
  /** Height covered by the composer and its breathing room inside the message viewport. */
  bottomInsetPx?: number
  awayFromBottomThreshold?: number
  resolveScroller?: () => HTMLElement | null
}

export function useVirtuosoBottomLock({ resetKey, resetPosition = 'end', itemCount, autoFollowEnabled, revealAfterContent = false, reserveStreamingSpace = true, visible = true, bottomInsetPx, awayFromBottomThreshold = VIRTUOSO_AWAY_FROM_BOTTOM_THRESHOLD, resolveScroller }: VirtuosoBottomLockOptions) {
  const reducedMotion = useReducedMotionConfig()
  const virtuosoRef = useRef<VirtuosoHandle | null>(null)
  const scrollerElementRef = useRef<HTMLElement | null>(null)
  const viewportScrollTopRef = useRef<number | null>(null)
  const lockedRef = useRef(true)
  // Restoring history or explicitly returning to its end must follow late row
  // measurements. Reveal-only footer behavior applies after a streamed reply,
  // when preserving the reader's position takes precedence over the list end.
  const followIdleBottomRef = useRef(!autoFollowEnabled && resetPosition === 'end')
  const afterContentRevealPendingRef = useRef(false)
  const afterContentInteractionRef = useRef(false)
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
  // Footer interactions follow the bottom only when they start there; otherwise
  // preserve the reading position until an explicit scroll gesture takes over.
  const afterContentAnchorRef = useRef<{ kind: 'bottom' } | { kind: 'position'; scrollTop: number } | null>(null)
  const pointerGestureYRef = useRef<number | null>(null)
  const autoFollowEnabledRef = useRef(autoFollowEnabled)
  const previousAutoFollowEnabledRef = useRef(autoFollowEnabled)
  const previousVisibleRef = useRef(visible)
  const visibleRef = useRef(visible)
  const resetPositionRef = useRef(resetPosition)
  const visibilitySettlingRef = useRef(!visible)
  autoFollowEnabledRef.current = autoFollowEnabled
  visibleRef.current = visible
  resetPositionRef.current = resetPosition
  const schedulerRef = useRef(createDeferredBottomScrollScheduler())
  const scheduleScrollRef = useRef<() => void>(() => {})
  const [isAwayFromBottom, setIsAwayFromBottom] = useState(false)
  const isLayoutMeasurable = useCallback(() => (
    visible && previousVisibleRef.current === visible && !visibilitySettlingRef.current
  ), [visible])

  const cancelScheduledScroll = useCallback(() => {
    schedulerRef.current.cancel()
  }, [])

  const currentScrollerElement = useCallback(() => {
    const element = scrollerElementRef.current || resolveScroller?.() || null
    if (element && element !== scrollerElementRef.current) {
      scrollerElementRef.current = element
      viewportScrollTopRef.current = element.scrollTop
    }
    return element
  }, [resolveScroller])

  const canAutoFollowStreamingTail = useCallback(() => (
    autoFollowEnabledRef.current &&
    visibleRef.current &&
    lockedRef.current &&
    !afterContentInteractionRef.current
  ), [])

  const recordScrollerPosition = useCallback((scroller: HTMLElement) => {
    viewportScrollTopRef.current = scroller.scrollTop
  }, [])

  const {
    rowRef: streamingRowRef,
    spacerPx: streamingSpacerPx,
    syncLayout: syncStreamingTailLayout,
    scrollLatestIntoView,
  } = useStreamingTailLayout({
    enabled: autoFollowEnabled,
    visible,
    resetKey,
    bottomInsetPx,
    reserveSpace: reserveStreamingSpace,
    resolveScroller: currentScrollerElement,
    canAutoFollow: canAutoFollowStreamingTail,
    onScrollTopChange: recordScrollerPosition,
  })

  const updateAwayFromBottom = useCallback((element = currentScrollerElement()) => {
    if (!isLayoutMeasurable()) return
    const layoutDistanceFromEnd = Boolean(
      element &&
      itemCount > 0 &&
      element.scrollHeight > element.clientHeight &&
      element.scrollHeight - element.scrollTop - element.clientHeight > awayFromBottomThreshold,
    )
    // A growing response deliberately leaves the absolute content end below
    // the viewport. Only explicit user intent may expose the return button.
    const away = autoFollowEnabledRef.current && lockedRef.current
      ? false
      : layoutDistanceFromEnd
    setIsAwayFromBottom(prev => prev === away ? prev : away)
  }, [awayFromBottomThreshold, currentScrollerElement, isLayoutMeasurable, itemCount])

  const isNearBottom = useCallback((element: HTMLElement) => (
    isElementNearBottom(element, VIRTUOSO_BOTTOM_THRESHOLD)
  ), [])

  const scrollToBottomNow = useCallback(() => {
    if (itemCount <= 0) {
      setIsAwayFromBottom(false)
      return
    }
    if (autoFollowEnabledRef.current && scrollLatestIntoView()) {
      setIsAwayFromBottom(false)
      return
    }
    if (virtuosoRef.current) {
      virtuosoRef.current.scrollToIndex({ index: 'LAST', align: 'end', behavior: 'auto' })
      return
    }
    const element = currentScrollerElement()
    if (element) {
      element.scrollTop = Math.max(0, element.scrollHeight - element.clientHeight)
      viewportScrollTopRef.current = element.scrollTop
      updateAwayFromBottom(element)
    }
  }, [currentScrollerElement, itemCount, scrollLatestIntoView, updateAwayFromBottom])

  const scrollToStartNow = useCallback(() => {
    lockedRef.current = false
    if (itemCount <= 0) {
      setIsAwayFromBottom(false)
      return
    }
    if (virtuosoRef.current) {
      virtuosoRef.current.scrollToIndex({ index: 0, align: 'start', behavior: 'auto' })
      return
    }
    const element = currentScrollerElement()
    if (element) {
      element.scrollTop = 0
      viewportScrollTopRef.current = 0
      updateAwayFromBottom(element)
    }
  }, [currentScrollerElement, itemCount, updateAwayFromBottom])

  const syncIdleBottomLayout = useCallback(() => {
    if (
      autoFollowEnabledRef.current ||
      !visibleRef.current ||
      !lockedRef.current ||
      afterContentInteractionRef.current
    ) return
    const element = currentScrollerElement()
    if (!element || element.clientHeight <= 0) return
    if (revealAfterContent && !followIdleBottomRef.current) {
      if (!afterContentRevealPendingRef.current) return
      const reveal = element.querySelector('[data-nova-chat-after-content-reveal]')
      // Virtuoso can mount its footer after the parent's layout effect. Consume
      // the reveal once its measured height arrives, without following the panel.
      if (!reveal) return
      afterContentRevealPendingRef.current = false
      const delta = reveal.getBoundingClientRect().bottom - (element.getBoundingClientRect().bottom - (bottomInsetPx || 0))
      if (delta > 0) element.scrollTo({ top: element.scrollTop + delta, behavior: reducedMotion ? 'auto' : 'smooth' })
      return
    }
    element.scrollTop = Math.max(0, element.scrollHeight - element.clientHeight)
    viewportScrollTopRef.current = element.scrollTop
    setIsAwayFromBottom(false)
  }, [bottomInsetPx, currentScrollerElement, revealAfterContent, reducedMotion])

  const unlockFromBottom = useCallback(() => {
    lockedRef.current = false
    // A late at-bottom callback can precede the browser's wheel/touch scroll.
    // User navigation still ends restoration following until an explicit jump.
    followIdleBottomRef.current = false
    afterContentRevealPendingRef.current = false
    cancelScheduledScroll()
  }, [cancelScheduledScroll])

  const markDownwardIntent = useCallback(() => {
    lastDownwardIntentAtRef.current = Date.now()
  }, [])

  const hasRecentDownwardIntent = useCallback(() => (
    scrollbarDragRef.current || Date.now() - lastDownwardIntentAtRef.current < 300
  ), [])

  const resetAfterContentInteraction = useCallback(() => {
    afterContentInteractionRef.current = false
    afterContentAnchorRef.current = null
  }, [])

  const beginAfterContentInteraction = useCallback(() => {
    const element = currentScrollerElement()
    afterContentAnchorRef.current = element && isNearBottom(element)
      ? { kind: 'bottom' }
      : { kind: 'position', scrollTop: element?.scrollTop ?? viewportScrollTopRef.current ?? 0 }
    afterContentInteractionRef.current = true
    unlockFromBottom()
  }, [currentScrollerElement, isNearBottom, unlockFromBottom])

  const releaseBottomLock = useCallback(() => {
    if (!afterContentInteractionRef.current) beginAfterContentInteraction()
  }, [beginAfterContentInteraction])

  const restoreAfterContentScrollPosition = useCallback(() => {
    const anchor = afterContentAnchorRef.current
    if (!afterContentInteractionRef.current || !anchor || !visibleRef.current) return
    const element = currentScrollerElement()
    if (!element) return
    const maxScrollTop = Math.max(0, element.scrollHeight - element.clientHeight)
    element.scrollTop = anchor.kind === 'bottom' ? maxScrollTop : Math.min(anchor.scrollTop, maxScrollTop)
    viewportScrollTopRef.current = element.scrollTop
    updateAwayFromBottom(element)
  }, [currentScrollerElement, updateAwayFromBottom])

  const scrollToBottom = useCallback(() => {
    resetAfterContentInteraction()
    lockedRef.current = true
    readingAnchorTopRef.current = null
    followIdleBottomRef.current = !autoFollowEnabledRef.current
    schedulerRef.current.schedule(scrollToBottomNow, () => lockedRef.current)
  }, [resetAfterContentInteraction, scrollToBottomNow])

  const scrollToStart = useCallback(() => {
    resetAfterContentInteraction()
    lockedRef.current = false
    schedulerRef.current.schedule(scrollToStartNow, () => resetPositionRef.current === 'start')
  }, [resetAfterContentInteraction, scrollToStartNow])

  const scrollElementIntoView = useCallback((element: HTMLElement) => {
    resetAfterContentInteraction()
    lockedRef.current = false
    cancelScheduledScroll()
    element.scrollIntoView?.({ block: 'start', inline: 'nearest', behavior: 'auto' })
    const scroller = currentScrollerElement()
    if (scroller) {
      viewportScrollTopRef.current = scroller.scrollTop
      updateAwayFromBottom(scroller)
    }
  }, [cancelScheduledScroll, currentScrollerElement, resetAfterContentInteraction, updateAwayFromBottom])

  const scrollElementBottomIntoView = useCallback((element: HTMLElement, options: number | ScrollElementBottomIntoViewOptions = 0) => {
    const lockAfterScroll = typeof options !== 'number' && options.lockAfterScroll === true
    resetAfterContentInteraction()
    lockedRef.current = lockAfterScroll
    cancelScheduledScroll()
    const scroller = currentScrollerElement()
    if (!scroller) {
      element.scrollIntoView?.({ block: 'end', inline: 'nearest', behavior: 'auto' })
      return
    }
    const bottomInsetPx = typeof options === 'number' ? options : Math.max(0, options.bottomInsetPx || 0)
    const visibleBottomPx = typeof options === 'number' ? undefined : options.visibleBottomPx
    const scrollerRect = scroller.getBoundingClientRect()
    const elementRect = element.getBoundingClientRect()
    const measuredBottom = typeof visibleBottomPx === 'number' && Number.isFinite(visibleBottomPx)
      ? Math.max(scrollerRect.top, Math.min(scrollerRect.bottom, visibleBottomPx))
      : null
    const targetBottom = measuredBottom ?? scrollerRect.bottom - bottomInsetPx
    const nextScrollTop = Math.max(
      0,
      Math.min(scroller.scrollHeight - scroller.clientHeight, scroller.scrollTop + elementRect.bottom - targetBottom),
    )
    scroller.scrollTop = nextScrollTop
    viewportScrollTopRef.current = nextScrollTop
    updateAwayFromBottom(scroller)
  }, [cancelScheduledScroll, currentScrollerElement, resetAfterContentInteraction, updateAwayFromBottom])

  const scrollToIndex = useCallback((index: number, options?: { align?: 'start' | 'center' | 'end'; behavior?: 'auto' | 'smooth'; offset?: number }) => {
    if (itemCount <= 0) return
    resetAfterContentInteraction()
    lockedRef.current = false
    cancelScheduledScroll()
    // Virtuoso reports visible ranges in the absolute firstItemIndex coordinate space,
    // but its imperative scrollToIndex API accepts an index relative to the current data.
    virtuosoRef.current?.scrollToIndex({
      index: Math.max(0, Math.min(itemCount - 1, index)),
      align: options?.align || 'start',
      behavior: options?.behavior || 'smooth',
      offset: options?.offset,
    })
    updateAwayFromBottom()
  }, [cancelScheduledScroll, itemCount, resetAfterContentInteraction, updateAwayFromBottom])

  const handleScrollElement = useCallback((element: HTMLElement) => {
    if (!isLayoutMeasurable()) return
    if (afterContentInteractionRef.current) {
      lockedRef.current = false
      updateAwayFromBottom(element)
      return
    }
    const anchor = readingAnchorTopRef.current
    if (!lockedRef.current && anchor !== null && element.scrollTop > anchor + 1 && !hasRecentDownwardIntent()) {
      element.scrollTop = anchor
      viewportScrollTopRef.current = anchor
      updateAwayFromBottom(element)
      return
    }
    if (isNearBottom(element)) {
      lockedRef.current = true
      readingAnchorTopRef.current = null
    } else if (!lockedRef.current) {
      readingAnchorTopRef.current = element.scrollTop
    }
    updateAwayFromBottom(element)
  }, [hasRecentDownwardIntent, isLayoutMeasurable, isNearBottom, updateAwayFromBottom])

  const onScroll = useCallback((event: UIEvent<HTMLDivElement>) => {
    scrollerElementRef.current = event.currentTarget
    viewportScrollTopRef.current = event.currentTarget.scrollTop
    handleScrollElement(event.currentTarget)
  }, [handleScrollElement])

  const onWheel = useCallback((event: WheelEvent<HTMLDivElement>) => {
    if (event.deltaY !== 0) resetAfterContentInteraction()
    if (event.deltaY > 0) markDownwardIntent()
    if (event.deltaY < 0) {
      readingAnchorTopRef.current = null
      unlockFromBottom()
    }
  }, [markDownwardIntent, resetAfterContentInteraction, unlockFromBottom])

  const onKeyDown = useCallback((event: KeyboardEvent<HTMLDivElement>) => {
    if (isAfterContentEventTarget(event.target)) return
    if (UPWARD_SCROLL_KEYS.has(event.key) || DOWNWARD_SCROLL_KEYS.has(event.key)) {
      resetAfterContentInteraction()
    }
    if (DOWNWARD_SCROLL_KEYS.has(event.key)) markDownwardIntent()
    if (UPWARD_SCROLL_KEYS.has(event.key)) {
      readingAnchorTopRef.current = null
      unlockFromBottom()
    }
  }, [markDownwardIntent, resetAfterContentInteraction, unlockFromBottom])

  const onPointerDown = useCallback((event: PointerEvent<HTMLDivElement>) => {
    pointerGestureYRef.current = event.pointerType === 'touch' || event.pointerType === 'pen'
      ? event.clientY
      : null
    pointerDownwardRef.current = false
    if (isAfterContentEventTarget(event.target)) return
    resetAfterContentInteraction()
    // Wheel/keyboard handlers carry directional intent. A pointer event whose
    // target is the scroller itself covers scrollbar dragging without treating
    // layout-driven scroll events as user input.
    if (event.target === event.currentTarget) {
      scrollbarDragRef.current = true
      markDownwardIntent()
      unlockFromBottom()
    }
  }, [markDownwardIntent, resetAfterContentInteraction, unlockFromBottom])

  const onPointerMove = useCallback((event: PointerEvent<HTMLDivElement>) => {
    const previousY = pointerGestureYRef.current
    if (previousY === null) return
    pointerGestureYRef.current = event.clientY
    // Moving a touch pointer down scrolls the content upward. Use the gesture
    // direction instead of scrollTop deltas, which also change during layout.
    if (Math.abs(event.clientY - previousY) > 1) resetAfterContentInteraction()
    if (event.clientY > previousY + 1) {
      pointerDownwardRef.current = false
      readingAnchorTopRef.current = null
      unlockFromBottom()
    }
    if (event.clientY < previousY - 1) {
      pointerDownwardRef.current = true
      markDownwardIntent()
    }
  }, [markDownwardIntent, resetAfterContentInteraction, unlockFromBottom])

  const onTouchStart = useCallback((event: TouchEvent<HTMLDivElement>) => {
    if (!isLayoutMeasurable()) return
    const touch = event.touches[0]
    if (!touch) return
    touchGestureYRef.current = touch.clientY
    touchDownwardRef.current = false
    resetAfterContentInteraction()
  }, [isLayoutMeasurable, resetAfterContentInteraction])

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
      unlockFromBottom()
    } else {
      touchDownwardRef.current = true
      markDownwardIntent()
    }
  }, [markDownwardIntent, unlockFromBottom])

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
    pointerGestureYRef.current = null
    scrollbarDragRef.current = false
    if (pointerDownwardRef.current) {
      // Touch momentum keeps scrolling after the finger leaves; give it a grace
      // window so the reader-position guard does not mistake it for a layout jump.
      lastDownwardIntentAtRef.current = Date.now() + 500
      pointerDownwardRef.current = false
    }
  }, [])

  const onAtBottomStateChange = useCallback((atBottom: boolean) => {
    if (!isLayoutMeasurable()) return
    if (atBottom) {
      if (afterContentInteractionRef.current) {
        updateAwayFromBottom()
        return
      }
      const element = scrollerElementRef.current
      if (element && !isNearBottom(element)) {
        updateAwayFromBottom(element)
        return
      }
      lockedRef.current = true
      readingAnchorTopRef.current = null
      setIsAwayFromBottom(false)
    } else {
      // A footer interaction can emit `false`, then another stale `true`, while
      // Virtuoso measures the newly revealed content. Keep the suppression
      // active until the user explicitly returns to the bottom or the list is
      // reset; otherwise that second callback immediately restores the lock.
      updateAwayFromBottom()
    }
  }, [isLayoutMeasurable, isNearBottom, updateAwayFromBottom])

  const scrollerRef = useCallback((ref: HTMLElement | Window | null) => {
    const element = ref instanceof HTMLElement ? ref : null
    scrollerElementRef.current = element
    if (element) {
      viewportScrollTopRef.current = element.scrollTop
      updateAwayFromBottom(element)
    }
  }, [updateAwayFromBottom])

  useLayoutEffect(() => {
    // Resetting a list is an explicit one-shot navigation and remains separate
    // from automatic following, which is active only while output is streaming.
    scheduleScrollRef.current = resetPosition === 'start' ? scrollToStart : scrollToBottom
  }, [resetPosition, scrollToBottom, scrollToStart])

  useLayoutEffect(() => {
    const wasEnabled = previousAutoFollowEnabledRef.current
    const wasVisible = previousVisibleRef.current
    previousAutoFollowEnabledRef.current = autoFollowEnabled
    previousVisibleRef.current = visible
    if (!visible) {
      visibilitySettlingRef.current = true
      cancelScheduledScroll()
      return
    }
    if (!wasVisible) {
      // A hidden persistent tab may have accumulated an entire run while Virtuoso had no
      // measurable viewport. Restore only a lock that existed before hiding; a user's manual
      // scroll-away remains authoritative when they return to the tab.
      const restoreBottomLock = lockedRef.current
      schedulerRef.current.schedule(() => {
        lockedRef.current = restoreBottomLock
        if (restoreBottomLock && itemCount > 0) {
          resetAfterContentInteraction()
          scrollToBottomNow()
        }
        visibilitySettlingRef.current = false
        updateAwayFromBottom()
      }, () => visible)
      return
    }
    if (!autoFollowEnabled) {
      // A confirmed result can end prose following before the transport closes.
      // Cancel work captured against the old footer and preserve the reader's
      // position; followers only need the result's marked heading revealed.
      if (wasEnabled) {
        cancelScheduledScroll()
        const element = currentScrollerElement()
        const previousScrollTop = viewportScrollTopRef.current
        if (element && previousScrollTop !== null) {
          const preservedScrollTop = Math.max(
            0,
            Math.min(previousScrollTop, element.scrollHeight - element.clientHeight),
          )
          element.scrollTop = preservedScrollTop
          viewportScrollTopRef.current = preservedScrollTop
          afterContentRevealPendingRef.current = revealAfterContent && lockedRef.current
          if (revealAfterContent) syncIdleBottomLayout()
          updateAwayFromBottom(element)
        }
      }
      return
    }
    followIdleBottomRef.current = false
    if (wasEnabled) return
    resetAfterContentInteraction()
    const element = currentScrollerElement()
    // The first streamed batch can change scrollHeight before the runway is
    // committed. Never downgrade a lock from that post-content geometry; only
    // explicit upward interaction may unlock it. An already-unlocked viewport
    // may still relock when it was effectively at the end before streaming.
    if (!lockedRef.current) lockedRef.current = !element || isNearBottom(element)
  }, [autoFollowEnabled, cancelScheduledScroll, currentScrollerElement, revealAfterContent, isNearBottom, itemCount, resetAfterContentInteraction, scrollToBottomNow, syncIdleBottomLayout, updateAwayFromBottom, visible])

  useLayoutEffect(() => {
    resetAfterContentInteraction()
    afterContentRevealPendingRef.current = false
    readingAnchorTopRef.current = null
    lockedRef.current = resetPositionRef.current === 'end'
    if (visibleRef.current) {
      visibilitySettlingRef.current = false
      scheduleScrollRef.current()
    } else {
      cancelScheduledScroll()
    }
    return cancelScheduledScroll
  }, [cancelScheduledScroll, resetAfterContentInteraction, resetKey])

  useEffect(() => {
    // A restored stream or a large batch can put the actual tail outside the
    // mounted range. Materialize it before measuring its bottom; overscan rows
    // are not the execution tail and must never become the scroll target.
    const scroller = currentScrollerElement()
    if (canAutoFollowStreamingTail() && scroller && !scroller.querySelector('[data-nova-chat-tail-row]')) scrollToBottomNow()
    updateAwayFromBottom()
  }, [canAutoFollowStreamingTail, currentScrollerElement, itemCount, scrollToBottomNow, updateAwayFromBottom])

  useEffect(() => cancelScheduledScroll, [cancelScheduledScroll])

  return {
    virtuosoRef,
    scrollerRef,
    onScroll,
    onWheel,
    onKeyDown,
    onPointerDown,
    onPointerMove,
    onPointerUp: onPointerEnd,
    onPointerCancel: onPointerEnd,
    onTouchStart,
    onTouchMove,
    onTouchEnd,
    onTouchCancel: onTouchEnd,
    onAtBottomStateChange,
    streamingRowRef,
    syncStreamingTailLayout,
    syncIdleBottomLayout,
    streamingSpacerPx,
    isAwayFromBottom,
    scrollToBottom,
    beginAfterContentInteraction,
    releaseBottomLock,
    resetAfterContentInteraction,
    restoreAfterContentScrollPosition,
    scrollElementIntoView,
    scrollElementBottomIntoView,
    scrollToIndex,
  }
}

function isAfterContentEventTarget(target: EventTarget | null): boolean {
  return target instanceof Element && Boolean(target.closest('[data-nova-chat-after-content]'))
}

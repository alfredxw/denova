import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { KeyboardEvent, PointerEvent, UIEvent, WheelEvent } from 'react'
import type { VirtuosoHandle } from 'react-virtuoso'
import { DEFAULT_BOTTOM_THRESHOLD, isElementNearBottom, UPWARD_SCROLL_KEYS } from '@/lib/bottom-scroll-controller'

export const VIRTUOSO_BOTTOM_THRESHOLD = DEFAULT_BOTTOM_THRESHOLD
const AWAY_FROM_BOTTOM_THRESHOLD = 160
const NOOP = () => {}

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
  resetKey,
  resetPosition = 'end',
  itemCount,
  autoFollowEnabled,
  revealAfterContent = false,
  visible = true,
  bottomInsetPx = 0,
  awayFromBottomThreshold = AWAY_FROM_BOTTOM_THRESHOLD,
  resolveScroller,
}: VirtuosoBottomLockOptions) {
  const virtuosoRef = useRef<VirtuosoHandle | null>(null)
  const scrollerElRef = useRef<HTMLElement | null>(null)
  const lockedRef = useRef(resetPosition === 'end')
  const followIdleBottomRef = useRef(!autoFollowEnabled && resetPosition === 'end')
  const afterContentAnchorRef = useRef<{ kind: 'bottom' } | { kind: 'position'; scrollTop: number } | null>(null)
  const pointerYRef = useRef<number | null>(null)
  const autoFollowRef = useRef(autoFollowEnabled)
  const prevAutoFollowRef = useRef(autoFollowEnabled)
  const visibleRef = useRef(visible)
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
      el &&
      itemCount > 0 &&
      el.scrollHeight > el.clientHeight &&
      el.scrollHeight - el.scrollTop - el.clientHeight > awayFromBottomThreshold &&
      !(autoFollowRef.current && lockedRef.current),
    )
    setIsAwayFromBottom((prev) => (prev === away ? prev : away))
  }, [awayFromBottomThreshold, getScroller, itemCount])

  const unlockByUser = useCallback(() => {
    lockedRef.current = false
    followIdleBottomRef.current = false
    afterContentAnchorRef.current = null
    updateAway()
  }, [updateAway])

  const scrollToEndNow = useCallback(() => {
    if (itemCount <= 0) { setIsAwayFromBottom(false); return }
    if (virtuosoRef.current) {
      virtuosoRef.current.scrollToIndex({ index: 'LAST', align: 'end', behavior: 'auto' })
    }
    const el = getScroller()
    if (el) el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
    setIsAwayFromBottom(false)
  }, [getScroller, itemCount])

  const syncStreamingTailLayout = useCallback(() => {
    if (!autoFollowRef.current || !visibleRef.current || !lockedRef.current || afterContentAnchorRef.current) return
    const el = getScroller()
    if (!el) return
    const rows = el.querySelectorAll<HTMLElement>('[data-nova-chat-tail-row]')
    const tail = rows.item(rows.length - 1)
    if (!tail) {
      scrollToEndNow()
      return
    }
    const spacer = el.querySelector<HTMLElement>('[data-nova-chat-bottom-spacer]')
    const contentBottom = spacer ? spacer.getBoundingClientRect().top : tail.getBoundingClientRect().bottom
    const safeBottom = el.getBoundingClientRect().bottom - Math.max(0, bottomInsetPx || 0)
    const delta = contentBottom - safeBottom
    if (delta > 0.5) el.scrollTop += delta
  }, [bottomInsetPx, getScroller, scrollToEndNow])

  const syncIdleBottomLayout = useCallback(() => {
    if (!visibleRef.current || afterContentAnchorRef.current) return
    if (followIdleBottomRef.current && lockedRef.current) {
      const el = getScroller()
      if (el) el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
    }
    updateAway()
  }, [getScroller, updateAway])

  const scrollerRef = useCallback((el: HTMLElement | Window | null) => {
    scrollerElRef.current = el instanceof HTMLElement ? el : null
    if (el instanceof HTMLElement) updateAway(el)
  }, [updateAway])

  const onScroll = useCallback((event: UIEvent<HTMLDivElement>) => {
    const el = event.currentTarget
    scrollerElRef.current = el
    if (isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)) {
      if (autoFollowRef.current) lockedRef.current = true
    } else if (pointerYRef.current !== null) {
      lockedRef.current = false
    }
    updateAway(el)
  }, [updateAway])

  const onWheel = useCallback((event: WheelEvent<HTMLDivElement>) => {
    if (event.deltaY < 0) unlockByUser()
  }, [unlockByUser])

  const onKeyDown = useCallback((event: KeyboardEvent<HTMLDivElement>) => {
    if (UPWARD_SCROLL_KEYS.has(event.key)) unlockByUser()
  }, [unlockByUser])

  const onPointerDown = useCallback((event: PointerEvent<HTMLDivElement>) => {
    pointerYRef.current = event.clientY
  }, [])

  const onPointerMove = useCallback((event: PointerEvent<HTMLDivElement>) => {
    if (pointerYRef.current !== null && event.clientY - pointerYRef.current > 8) {
      unlockByUser()
    }
  }, [unlockByUser])

  const onPointerEnd = useCallback(() => {
    pointerYRef.current = null
  }, [])

  const onAtBottomStateChange = useCallback((atBottom: boolean) => {
    if (!atBottom) updateAway()
    else setIsAwayFromBottom(false)
  }, [updateAway])

  const scrollToBottom = useCallback(() => {
    lockedRef.current = true
    followIdleBottomRef.current = true
    afterContentAnchorRef.current = null
    scrollToEndNow()
  }, [scrollToEndNow])

  const beginAfterContentInteraction = useCallback(() => {
    const el = getScroller()
    if (!el) return
    afterContentAnchorRef.current = isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)
      ? { kind: 'bottom' }
      : { kind: 'position', scrollTop: el.scrollTop }
  }, [getScroller])

  const releaseBottomLock = useCallback(() => {
    lockedRef.current = false
    followIdleBottomRef.current = false
  }, [])

  const resetAfterContentInteraction = useCallback(() => {
    afterContentAnchorRef.current = null
  }, [])

  const restoreAfterContentScrollPosition = useCallback(() => {
    const el = getScroller()
    const anchor = afterContentAnchorRef.current
    if (!el || !anchor) return
    el.scrollTop = anchor.kind === 'bottom'
      ? Math.max(0, el.scrollHeight - el.clientHeight)
      : anchor.scrollTop
    updateAway(el)
  }, [getScroller, updateAway])

  const scrollElementBottomIntoView = useCallback((element: HTMLElement, options: ScrollElementBottomIntoViewOptions = {}) => {
    const scroller = getScroller()
    if (!scroller) return
    const scrollerRect = scroller.getBoundingClientRect()
    const targetRect = element.getBoundingClientRect()
    const visibleBottom = options.visibleBottomPx ?? (scrollerRect.bottom - Math.max(0, options.bottomInsetPx ?? bottomInsetPx))
    if (targetRect.bottom > visibleBottom) {
      scroller.scrollTop += targetRect.bottom - visibleBottom + 12
    }
    if (options.lockAfterScroll) lockedRef.current = true
    updateAway(scroller)
  }, [bottomInsetPx, getScroller, updateAway])

  const scrollElementIntoView = useCallback((element: HTMLElement) => {
    scrollElementBottomIntoView(element)
  }, [scrollElementBottomIntoView])

  const scrollToIndex = useCallback((index: number, options?: { align?: 'start' | 'center' | 'end'; behavior?: 'auto' | 'smooth'; offset?: number }) => {
    releaseBottomLock()
    virtuosoRef.current?.scrollToIndex({ index, ...options })
  }, [releaseBottomLock])

  useLayoutEffect(() => {
    const wasAutoFollow = prevAutoFollowRef.current
    prevAutoFollowRef.current = autoFollowEnabled
    if (wasAutoFollow && !autoFollowEnabled && revealAfterContent) {
      followIdleBottomRef.current = false
      lockedRef.current = false
    } else if (!wasAutoFollow && autoFollowEnabled) {
      const el = getScroller()
      if (!lockedRef.current) lockedRef.current = !el || isElementNearBottom(el, VIRTUOSO_BOTTOM_THRESHOLD)
    }
  }, [autoFollowEnabled, getScroller, revealAfterContent])

  useLayoutEffect(() => {
    afterContentAnchorRef.current = null
    lockedRef.current = resetPosition === 'end'
    followIdleBottomRef.current = !autoFollowRef.current && resetPosition === 'end'
  }, [resetKey, resetPosition])

  useEffect(() => {
    const el = getScroller()
    if (autoFollowRef.current && visibleRef.current && lockedRef.current && el && !el.querySelector('[data-nova-chat-tail-row]')) {
      scrollToEndNow()
    }
    updateAway()
  }, [getScroller, itemCount, scrollToEndNow, updateAway])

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
    onAtBottomStateChange,
    streamingRowRef: NOOP,
    syncStreamingTailLayout,
    syncIdleBottomLayout,
    streamingSpacerPx: undefined as number | undefined,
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

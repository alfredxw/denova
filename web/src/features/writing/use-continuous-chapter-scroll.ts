import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'

/** A chapter is considered ended within this scroll remaining distance. */
export const CHAPTER_END_TOLERANCE_PX = 8
/** Upward finger travel (or wheel travel) needed to cross a chapter boundary. */
export const CHAPTER_SWIPE_THRESHOLD_PX = 56

export type ChapterNavigationDirection = 'next' | 'previous'

export interface ChapterScrollMetrics {
  scrollTop: number
  clientHeight: number
  scrollHeight: number
}

/** Short or empty chapters are already at their end because the remainder is non-positive. */
export function isAtChapterEnd(metrics: ChapterScrollMetrics): boolean {
  return metrics.scrollHeight - metrics.scrollTop - metrics.clientHeight <= CHAPTER_END_TOLERANCE_PX
}

/** At the top of a chapter, continuing to scroll up opens the previous chapter. */
export function isAtChapterStart(metrics: ChapterScrollMetrics): boolean {
  return metrics.scrollTop <= CHAPTER_END_TOLERANCE_PX
}

export interface ContinuousChapterScrollGate {
  mobileShell: boolean
  active: boolean
  richTextMode: boolean
  hasNextChapter: boolean
  hasPreviousChapter?: boolean
  containerVisible: boolean
  hasTextSelection: boolean
  hostileOverlayOpen: boolean
  composing: boolean
}

export function isContinuousChapterScrollEnabled(gate: ContinuousChapterScrollGate): boolean {
  return gate.mobileShell
    && gate.active
    && gate.richTextMode
    && (gate.hasNextChapter || Boolean(gate.hasPreviousChapter))
    && gate.containerVisible
    && !gate.hasTextSelection
    && !gate.hostileOverlayOpen
    && !gate.composing
}

export interface ChapterScrollTouchPoint {
  clientX: number
  clientY: number
}

export interface ContinuousChapterScrollControllerOptions {
  isEnabled: () => boolean
  isAtEnd: () => boolean
  isAtStart?: () => boolean
  /** Selection, overlay, visibility, and IME blockers for gesture input. */
  isBlocked?: () => boolean
  onOpenNextChapter: () => Promise<boolean>
  onOpenPreviousChapter?: () => Promise<boolean>
  onNavigatingChange?: (navigating: boolean) => void
}

interface TouchGesture {
  startX: number
  startY: number
  lastY: number
  direction: ChapterNavigationDirection | null
  distance: number
}

/**
 * Pure gesture state machine for continuous chapter reading. Touch and wheel
 * input only accumulate while the chapter is scrolled to the matching boundary:
 * at the end, continuing up opens the next chapter; at the start, continuing
 * down opens the previous chapter. A successful trigger keeps input locked until
 * the hook resets on navigation/file change.
 */
export class ContinuousChapterScrollController {
  private readonly options: ContinuousChapterScrollControllerOptions
  private locked = false
  private touch: TouchGesture | null = null
  private ignoreGesture = false
  private wheelDirection: ChapterNavigationDirection | null = null
  private wheelDistance = 0
  private epoch = 0

  constructor(options: ContinuousChapterScrollControllerOptions) {
    this.options = options
  }

  get navigating(): boolean {
    return this.locked
  }

  reset(): void {
    this.epoch += 1
    this.touch = null
    this.ignoreGesture = false
    this.wheelDirection = null
    this.wheelDistance = 0
    this.updateLocked(false)
  }

  handleTouchStart(touches: readonly ChapterScrollTouchPoint[]): void {
    if (this.locked || !this.canInteract()) {
      this.touch = null
      return
    }
    if (touches.length !== 1) {
      this.ignoreGesture = true
      this.touch = null
      return
    }
    const point = touches[0]!
    this.ignoreGesture = false
    this.touch = {
      startX: point.clientX,
      startY: point.clientY,
      lastY: point.clientY,
      direction: null,
      distance: 0,
    }
  }

  handleTouchMove(touches: readonly ChapterScrollTouchPoint[]): boolean {
    if (this.locked) return false
    if (!this.canInteract()) {
      this.touch = null
      this.ignoreGesture = true
      return false
    }
    if (touches.length !== 1) {
      this.ignoreGesture = true
      this.touch = null
      return false
    }
    if (this.ignoreGesture) return false
    const gesture = this.touch
    if (!gesture) return false
    const point = touches[0]!
    const totalDx = point.clientX - gesture.startX
    const totalDy = point.clientY - gesture.startY
    const stepDy = point.clientY - gesture.lastY
    gesture.lastY = point.clientY

    if (Math.abs(totalDx) > Math.abs(totalDy)) {
      gesture.direction = null
      gesture.distance = 0
      return false
    }
    if (stepDy === 0) return false
    const direction: ChapterNavigationDirection = stepDy < 0 ? 'next' : 'previous'
    if (gesture.direction !== direction) {
      gesture.direction = direction
      gesture.distance = 0
    }
    if (direction === 'next') {
      if (!this.options.isAtEnd()) {
        gesture.distance = 0
        return false
      }
    } else if (!(this.options.isAtStart?.() ?? false)) {
      gesture.distance = 0
      return false
    }
    gesture.distance += Math.abs(stepDy)
    if (gesture.distance < CHAPTER_SWIPE_THRESHOLD_PX) return false
    return this.startTrigger(direction) !== null
  }

  handleTouchEnd(): void {
    this.touch = null
    this.ignoreGesture = false
  }

  handleTouchCancel(): void {
    this.touch = null
    this.ignoreGesture = false
  }

  handleWheel(deltaX: number, deltaY: number): boolean {
    if (this.locked) return false
    if (!this.canInteract()) {
      this.wheelDirection = null
      this.wheelDistance = 0
      return false
    }
    if (deltaY === 0 || Math.abs(deltaX) > Math.abs(deltaY)) {
      this.wheelDirection = null
      this.wheelDistance = 0
      return false
    }
    const direction: ChapterNavigationDirection = deltaY > 0 ? 'next' : 'previous'
    if (direction === 'next') {
      if (!this.options.isAtEnd()) {
        this.wheelDirection = null
        this.wheelDistance = 0
        return false
      }
    } else if (!(this.options.isAtStart?.() ?? false)) {
      this.wheelDirection = null
      this.wheelDistance = 0
      return false
    }
    if (this.wheelDirection !== direction) {
      this.wheelDirection = direction
      this.wheelDistance = 0
    }
    this.wheelDistance += Math.abs(deltaY)
    if (this.wheelDistance < CHAPTER_SWIPE_THRESHOLD_PX) return false
    this.wheelDistance = 0
    return this.startTrigger(direction) !== null
  }

  /** Manual entry points used by the in-flow hints. */
  openNextChapter(): Promise<boolean> {
    const pending = this.startTrigger('next')
    return pending ?? Promise.resolve(false)
  }

  openPreviousChapter(): Promise<boolean> {
    const pending = this.startTrigger('previous')
    return pending ?? Promise.resolve(false)
  }

  private canInteract(): boolean {
    return this.options.isEnabled() && !(this.options.isBlocked?.() ?? false)
  }

  private startTrigger(direction: ChapterNavigationDirection): Promise<boolean> | null {
    if (this.locked || !this.options.isEnabled()) return null
    const open = direction === 'next' ? this.options.onOpenNextChapter : this.options.onOpenPreviousChapter
    if (!open) return null
    this.updateLocked(true)
    this.touch = null
    this.ignoreGesture = false
    this.wheelDirection = null
    this.wheelDistance = 0
    const epoch = this.epoch

    let pending: Promise<boolean>
    try {
      pending = Promise.resolve(open())
    } catch {
      pending = Promise.resolve(false)
    }
    return pending.then(
      (success) => {
        if (this.epoch === epoch && !success) this.updateLocked(false)
        return success
      },
      () => {
        if (this.epoch === epoch) this.updateLocked(false)
        return false
      },
    )
  }

  private updateLocked(locked: boolean): void {
    if (this.locked === locked) return
    this.locked = locked
    this.options.onNavigatingChange?.(locked)
  }
}

export interface UseContinuousChapterScrollOptions {
  containerRef: RefObject<HTMLElement | null>
  mobileShell: boolean
  active: boolean
  richTextMode: boolean
  hasNextChapter: boolean
  hasPreviousChapter?: boolean
  hasTextSelection?: boolean
  hostileOverlayOpen?: boolean
  resetKey?: string | null
  onOpenNextChapter?: (() => Promise<boolean>) | null
  onOpenPreviousChapter?: (() => Promise<boolean>) | null
}

export interface UseContinuousChapterScrollResult {
  navigating: boolean
  openNextChapter: () => Promise<boolean>
  openPreviousChapter: () => Promise<boolean>
}

function readChapterScrollMetrics(element: HTMLElement): ChapterScrollMetrics {
  return {
    scrollTop: element.scrollTop,
    clientHeight: element.clientHeight,
    scrollHeight: element.scrollHeight,
  }
}

function isContainerVisible(container: HTMLElement): boolean {
  if (container.closest('[hidden], [inert]')) return false
  if (container.clientWidth <= 0 || container.clientHeight <= 0) return false
  if (typeof container.getClientRects === 'function' && container.getClientRects().length === 0) return false
  return true
}

function hasTextSelectionWithin(container: HTMLElement): boolean {
  if (typeof window === 'undefined' || typeof window.getSelection !== 'function') return false
  const selection = window.getSelection()
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) return false
  const anchor = selection.anchorNode
  return Boolean(anchor && container.contains(anchor))
}

function hasModalOverlayOpen(): boolean {
  if (typeof document === 'undefined') return false
  return Boolean(document.querySelector('[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"]'))
}

function readTouchPoints(touchList: TouchList): ChapterScrollTouchPoint[] {
  const points: ChapterScrollTouchPoint[] = []
  for (let index = 0; index < touchList.length; index += 1) {
    const touch = touchList.item(index)
    if (touch) points.push({ clientX: touch.clientX, clientY: touch.clientY })
  }
  return points
}

function evaluateBlocked(options: UseContinuousChapterScrollOptions, composing: boolean): boolean {
  const container = options.containerRef.current
  const containerVisible = container ? isContainerVisible(container) : false
  return !isContinuousChapterScrollEnabled({
    mobileShell: options.mobileShell,
    active: options.active,
    richTextMode: options.richTextMode,
    hasNextChapter: options.hasNextChapter,
    hasPreviousChapter: options.hasPreviousChapter,
    containerVisible,
    hasTextSelection: Boolean(options.hasTextSelection) || (container ? hasTextSelectionWithin(container) : false),
    hostileOverlayOpen: Boolean(options.hostileOverlayOpen) || hasModalOverlayOpen(),
    composing,
  })
}

/**
 * Wires mobile continuous-reading gestures to the editor scroll container.
 * Static eligibility disables listeners; dynamic blockers (visibility, selection,
 * overlays, IME) are evaluated on each gesture event.
 */
export function useContinuousChapterScroll(
  options: UseContinuousChapterScrollOptions,
): UseContinuousChapterScrollResult {
  const optionsRef = useRef(options)
  optionsRef.current = options
  const composingRef = useRef(false)
  const aliveRef = useRef(true)
  const [navigating, setNavigating] = useState(false)
  const controllerRef = useRef<ContinuousChapterScrollController | null>(null)

  if (!controllerRef.current) {
    controllerRef.current = new ContinuousChapterScrollController({
      isEnabled: () => {
        const current = optionsRef.current
        return current.mobileShell
          && current.active
          && current.richTextMode
          && ((current.hasNextChapter && Boolean(current.onOpenNextChapter))
            || (Boolean(current.hasPreviousChapter) && Boolean(current.onOpenPreviousChapter)))
      },
      isAtEnd: () => {
        const container = optionsRef.current.containerRef.current
        return container ? isAtChapterEnd(readChapterScrollMetrics(container)) : false
      },
      isAtStart: () => {
        const container = optionsRef.current.containerRef.current
        return container ? isAtChapterStart(readChapterScrollMetrics(container)) : false
      },
      isBlocked: () => evaluateBlocked(optionsRef.current, composingRef.current),
      onOpenNextChapter: () => {
        const open = optionsRef.current.onOpenNextChapter
        return open ? open() : Promise.resolve(false)
      },
      onOpenPreviousChapter: () => {
        const open = optionsRef.current.onOpenPreviousChapter
        return open ? open() : Promise.resolve(false)
      },
      onNavigatingChange: (locked) => {
        if (aliveRef.current) setNavigating(locked)
      },
    })
  }

  const canListen = options.mobileShell
    && options.active
    && options.richTextMode
    && ((options.hasNextChapter && Boolean(options.onOpenNextChapter))
      || (Boolean(options.hasPreviousChapter) && Boolean(options.onOpenPreviousChapter)))
  const resetKey = options.resetKey ?? ''
  const containerRef = options.containerRef

  useEffect(() => {
    aliveRef.current = true
    return () => {
      aliveRef.current = false
      controllerRef.current?.reset()
    }
  }, [])

  useEffect(() => {
    const controller = controllerRef.current
    if (!controller) return
    controller.reset()
    if (!canListen) return
    const container = containerRef.current
    if (!container) return

    const handleTouchStart = (event: TouchEvent) => {
      controller.handleTouchStart(readTouchPoints(event.touches))
    }
    const handleTouchMove = (event: TouchEvent) => {
      controller.handleTouchMove(readTouchPoints(event.touches))
    }
    const handleTouchEnd = () => controller.handleTouchEnd()
    const handleTouchCancel = () => controller.handleTouchCancel()
    const handleWheel = (event: WheelEvent) => {
      let deltaY = event.deltaY
      if (event.deltaMode === 1) deltaY *= 16
      else if (event.deltaMode === 2) deltaY *= container.clientHeight || 800
      controller.handleWheel(event.deltaX, deltaY)
    }
    const handleCompositionStart = () => {
      composingRef.current = true
    }
    const handleCompositionEnd = () => {
      composingRef.current = false
    }

    container.addEventListener('touchstart', handleTouchStart, { passive: true })
    container.addEventListener('touchmove', handleTouchMove, { passive: true })
    container.addEventListener('touchend', handleTouchEnd, { passive: true })
    container.addEventListener('touchcancel', handleTouchCancel, { passive: true })
    container.addEventListener('wheel', handleWheel, { passive: true })
    if (typeof document !== 'undefined') {
      document.addEventListener('compositionstart', handleCompositionStart, true)
      document.addEventListener('compositionend', handleCompositionEnd, true)
    }

    return () => {
      container.removeEventListener('touchstart', handleTouchStart)
      container.removeEventListener('touchmove', handleTouchMove)
      container.removeEventListener('touchend', handleTouchEnd)
      container.removeEventListener('touchcancel', handleTouchCancel)
      container.removeEventListener('wheel', handleWheel)
      if (typeof document !== 'undefined') {
        document.removeEventListener('compositionstart', handleCompositionStart, true)
        document.removeEventListener('compositionend', handleCompositionEnd, true)
      }
      composingRef.current = false
      controller.reset()
    }
  }, [canListen, containerRef, resetKey])

  const openNextChapter = useCallback((): Promise<boolean> => {
    const pending = controllerRef.current?.openNextChapter()
    return pending ?? Promise.resolve(false)
  }, [])

  const openPreviousChapter = useCallback((): Promise<boolean> => {
    const pending = controllerRef.current?.openPreviousChapter()
    return pending ?? Promise.resolve(false)
  }, [])

  return { navigating, openNextChapter, openPreviousChapter }
}

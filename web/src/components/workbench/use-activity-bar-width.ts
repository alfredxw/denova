import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEventHandler, type PointerEventHandler } from 'react'

const STORAGE_KEY = 'nova.layout.activityBarWidth'
const MIN_WIDTH = 112
const DEFAULT_WIDTH = 160
const MAX_WIDTH = 288
const KEYBOARD_STEP = 8

const clampWidth = (w: number) => Math.min(MAX_WIDTH, Math.max(MIN_WIDTH, Math.round(w)))
const readStoredWidth = () => {
  if (typeof window === 'undefined') return DEFAULT_WIDTH
  const raw = window.localStorage.getItem(STORAGE_KEY)
  const val = raw === null ? Number.NaN : Number(raw)
  return Number.isFinite(val) ? clampWidth(val) : DEFAULT_WIDTH
}

/** Previews resizing locally; only completed gestures persist width and expansion. */
export function useActivityBarWidth({ enabled, expanded, onToggle }: { enabled: boolean; expanded: boolean; onToggle: () => void }) {
  const [width, setWidth] = useState(readStoredWidth)
  const [previewExpanded, setPreviewExpanded] = useState<boolean | null>(null)
  const previewSidebarRef = useRef<HTMLElement>(null)
  const cancelResizeRef = useRef<(() => void) | null>(null)

  useEffect(() => () => cancelResizeRef.current?.(), [enabled, expanded])
  useLayoutEffect(() => {
    const sidebar = previewSidebarRef.current
    if (previewExpanded !== null || !sidebar) return
    sidebar.style.removeProperty('--nova-activity-bar-drag-width')
    delete sidebar.dataset.novaActivityBarResizing
    previewSidebarRef.current = null
  }, [previewExpanded])

  const commitWidth = (next: number) => { setWidth(next); window.localStorage.setItem(STORAGE_KEY, String(next)) }

  const onResizePointerDown: PointerEventHandler<HTMLDivElement> = (event) => {
    const handle = event.currentTarget
    const sidebar = handle.closest<HTMLElement>('[data-slot="sidebar-container"]')
    if (!enabled || !sidebar || event.button !== 0 || !event.isPrimary || cancelResizeRef.current) return
    event.preventDefault()
    const pointerID = event.pointerId, startX = event.clientX, startWidth = sidebar.getBoundingClientRect().width
    let lastX = startX, requestedWidth = width, nextExpanded = expanded, frame: number | null = null
    previewSidebarRef.current = sidebar
    sidebar.style.setProperty('--nova-activity-bar-drag-width', `${startWidth}px`)
    sidebar.dataset.novaActivityBarResizing = 'true'
    setPreviewExpanded(expanded)
    handle.setPointerCapture(pointerID)

    const update = (x: number) => { lastX = x; requestedWidth = startWidth + x - startX; nextExpanded = requestedWidth >= MIN_WIDTH - (nextExpanded ? 8 : 0) }
    const cancel = () => finish(false)
    const onMove = (e: PointerEvent) => {
      if (e.pointerId !== pointerID || e.clientX === lastX) return
      update(e.clientX)
      if (frame === null) frame = window.requestAnimationFrame(() => { frame = null; sidebar.style.setProperty('--nova-activity-bar-drag-width', `${Math.max(0, Math.min(MAX_WIDTH, requestedWidth))}px`); setPreviewExpanded(nextExpanded) })
    }
    const onCancel = (e: PointerEvent) => { if (e.pointerId === pointerID) cancel() }
    const onEnd = (e: PointerEvent) => { if (e.pointerId === pointerID) { if (e.clientX !== lastX) update(e.clientX); finish(true) } }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') { e.preventDefault(); cancel() } }
    const listeners: Array<[EventTarget, string, EventListener]> = [
      [window, 'pointermove', onMove as EventListener], [window, 'pointerup', onEnd as EventListener], [window, 'pointercancel', onCancel as EventListener],
      [window, 'blur', cancel], [window, 'keydown', onKey as EventListener], [handle, 'lostpointercapture', onCancel as EventListener],
    ]
    const finish = (commit: boolean) => {
      cancelResizeRef.current = null
      if (frame !== null) window.cancelAnimationFrame(frame)
      for (const [target, type, fn] of listeners) target.removeEventListener(type, fn)
      if (handle.hasPointerCapture(pointerID)) handle.releasePointerCapture(pointerID)
      setPreviewExpanded(null)
      if (!commit) return
      const finalWidth = clampWidth(requestedWidth)
      if (nextExpanded && finalWidth !== width) commitWidth(finalWidth)
      if (nextExpanded !== expanded) onToggle()
    }
    cancelResizeRef.current = cancel
    for (const [target, type, fn] of listeners) target.addEventListener(type, fn)
  }

  const onResizeKeyDown: KeyboardEventHandler<HTMLDivElement> = (event) => {
    if (!enabled || cancelResizeRef.current) return
    const key = event.key
    if (key === 'Enter' || key === ' ') { event.preventDefault(); onToggle(); return }
    if (key === 'Home' || key === 'ArrowLeft') {
      event.preventDefault()
      if (!expanded) return
      if (key === 'Home' || width === MIN_WIDTH) onToggle()
      else commitWidth(clampWidth(width - KEYBOARD_STEP))
    } else if (key === 'ArrowRight' || key === 'End') {
      event.preventDefault()
      if (!expanded) { onToggle(); if (key === 'ArrowRight') return }
      const next = key === 'End' ? MAX_WIDTH : clampWidth(width + KEYBOARD_STEP)
      if (next !== width) commitWidth(next)
    }
  }

  return { width, expanded: previewExpanded ?? expanded, maxWidth: MAX_WIDTH, onResizePointerDown, onResizeKeyDown }
}

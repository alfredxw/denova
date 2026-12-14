import { useCallback, useEffect, useMemo, useRef, type KeyboardEventHandler, type PointerEventHandler } from 'react'
import type { Layout } from 'react-resizable-panels'

interface PersistedPanelLayout {
  defaultLayout: Layout | undefined
  resizeHandleIntentProps: {
    onPointerDownCapture: PointerEventHandler<HTMLElement>
    onKeyDownCapture: KeyboardEventHandler<HTMLElement>
  }
  isUserResizeActive: () => boolean
  persistUserLayout: (layout: Layout) => boolean
}

const SEP = '\u0000'
const RESIZE_KEYS = new Set(['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End'])

/**
 * Restores a panel layout on mount and only lets explicit pointer or keyboard resizes overwrite it,
 * ignoring programmatic collapse/expand and constraint recalculations.
 */
export function usePersistedPanelLayout({ storageKey, panelIds }: { storageKey?: string; panelIds: readonly string[] }): PersistedPanelLayout {
  const sig = panelIds.join(SEP)
  const resizeIntentRef = useRef(false)
  const cleanupRef = useRef<(() => void) | null>(null)
  const frameRef = useRef<number | null>(null)
  const timerRef = useRef<number | null>(null)

  const clearResizeIntent = useCallback(() => {
    resizeIntentRef.current = false
    cleanupRef.current?.()
    cleanupRef.current = null
    if (frameRef.current !== null) { window.cancelAnimationFrame(frameRef.current); frameRef.current = null }
    if (timerRef.current !== null) { window.clearTimeout(timerRef.current); timerRef.current = null }
  }, [])

  useEffect(() => { clearResizeIntent(); return clearResizeIntent }, [clearResizeIntent, sig, storageKey])

  const defaultLayout = useMemo(() => readPersistedPanelLayout(storageKey, sig.split(SEP)), [sig, storageKey])

  const armPointerResize = useCallback<PointerEventHandler<HTMLElement>>(() => {
    clearResizeIntent()
    if (!storageKey) return
    resizeIntentRef.current = true
    const clearAfterPointer = () => {
      cleanupRef.current?.()
      cleanupRef.current = null
      if (frameRef.current !== null) window.cancelAnimationFrame(frameRef.current)
      // Wait two frames so onLayoutChanged commits after pointerup remain armed.
      frameRef.current = window.requestAnimationFrame(() => {
        frameRef.current = window.requestAnimationFrame(() => { frameRef.current = null; clearResizeIntent() })
      })
    }
    window.addEventListener('pointerup', clearAfterPointer, { once: true })
    window.addEventListener('pointercancel', clearAfterPointer, { once: true })
    cleanupRef.current = () => {
      window.removeEventListener('pointerup', clearAfterPointer)
      window.removeEventListener('pointercancel', clearAfterPointer)
    }
  }, [clearResizeIntent, storageKey])

  const armKeyboardResize = useCallback<KeyboardEventHandler<HTMLElement>>((event) => {
    if (!storageKey || !RESIZE_KEYS.has(event.key)) return
    clearResizeIntent()
    resizeIntentRef.current = true
    timerRef.current = window.setTimeout(clearResizeIntent, 0)
  }, [clearResizeIntent, storageKey])

  const persistUserLayout = useCallback((layout: Layout) => {
    if (!storageKey || !resizeIntentRef.current) return false
    const normalized = normalizePanelLayout(layout, sig.split(SEP))
    if (!normalized) {
      console.warn('[panel-layout] Ignored invalid user resize layout', { storageKey, layout })
      return false
    }
    try {
      window.localStorage.setItem(storageKey, JSON.stringify(normalized))
      return true
    } catch (error) {
      console.warn('[panel-layout] Unable to persist user resize layout', { storageKey, error })
      return false
    }
  }, [sig, storageKey])

  const resizeHandleIntentProps = useMemo(
    () => ({ onPointerDownCapture: armPointerResize, onKeyDownCapture: armKeyboardResize }),
    [armKeyboardResize, armPointerResize],
  )
  const isUserResizeActive = useCallback(() => resizeIntentRef.current, [])
  return { defaultLayout, resizeHandleIntentProps, isUserResizeActive, persistUserLayout }
}

export function readPersistedPanelLayout(storageKey?: string, panelIds?: readonly string[]): Layout | undefined {
  if (!storageKey || typeof window === 'undefined') return undefined
  try {
    const stored = window.localStorage.getItem(storageKey)
    return stored ? normalizePanelLayout(JSON.parse(stored), panelIds) : undefined
  } catch (error) {
    console.warn('[panel-layout] Unable to restore persisted layout', { storageKey, error })
    return undefined
  }
}

export function resolvePanelInitialSize(layout: Layout | undefined, panelId: string, fallbackSize: number | string): number | string {
  const size = layout?.[panelId]
  return typeof size === 'number' && Number.isFinite(size) && size > 0 ? `${size}%` : fallbackSize
}

function normalizePanelLayout(value: unknown, panelIds?: readonly string[]): Layout | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined
  const candidate = value as Record<string, unknown>
  const ids = panelIds?.length ? panelIds : Object.keys(candidate)
  if (ids.length === 0) return undefined
  const normalized: Layout = {}
  let total = 0
  for (const id of ids) {
    const size = candidate[id]
    if (typeof size !== 'number' || !Number.isFinite(size) || size < 0 || size > 100) return undefined
    normalized[id] = size
    total += size
  }
  return total >= 99 && total <= 101 ? normalized : undefined
}

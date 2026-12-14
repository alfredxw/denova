import { useCallback, useEffect, useMemo, useRef, type KeyboardEventHandler, type PointerEventHandler } from 'react'
import type { Layout } from 'react-resizable-panels'

const SEP = '\u0000'
const RESIZE_KEYS = new Set(['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End'])

function normalizePanelLayout(value: unknown, panelIds?: readonly string[]): Layout | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined
  const record = value as Record<string, unknown>, ids = panelIds?.length ? panelIds : Object.keys(record)
  if (!ids.length) return undefined
  const normalized: Layout = {}
  let total = 0
  for (const id of ids) {
    const size = record[id]
    if (typeof size !== 'number' || !Number.isFinite(size) || size < 0 || size > 100) return undefined
    normalized[id] = size; total += size
  }
  return total >= 99 && total <= 101 ? normalized : undefined
}

export function readPersistedPanelLayout(storageKey?: string, panelIds?: readonly string[]): Layout | undefined {
  if (!storageKey || typeof window === 'undefined') return undefined
  try { const stored = window.localStorage.getItem(storageKey); return stored ? normalizePanelLayout(JSON.parse(stored), panelIds) : undefined }
  catch (error) { console.warn('[panel-layout] Unable to restore persisted layout', { storageKey, error }); return undefined }
}

export function resolvePanelInitialSize(layout: Layout | undefined, panelId: string, fallbackSize: number | string): number | string {
  const size = layout?.[panelId]
  return typeof size === 'number' && Number.isFinite(size) && size > 0 ? `${size}%` : fallbackSize
}

export function usePersistedPanelLayout({ storageKey, panelIds }: { storageKey?: string; panelIds: readonly string[] }) {
  const sig = panelIds.join(SEP)
  const intent = useRef({ active: false, cleanup: null as (() => void) | null, frame: null as number | null, timer: null as number | null }).current

  const clearIntent = useCallback(() => {
    intent.active = false; intent.cleanup?.(); intent.cleanup = null
    if (intent.frame !== null) { window.cancelAnimationFrame(intent.frame); intent.frame = null }
    if (intent.timer !== null) { window.clearTimeout(intent.timer); intent.timer = null }
  }, [intent])

  useEffect(() => { clearIntent(); return clearIntent }, [clearIntent, sig, storageKey])
  const defaultLayout = useMemo(() => readPersistedPanelLayout(storageKey, sig.split(SEP)), [sig, storageKey])

  const armPointerResize = useCallback<PointerEventHandler<HTMLElement>>(() => {
    clearIntent()
    if (!storageKey) return
    intent.active = true
    const disarm = () => {
      intent.cleanup?.(); intent.cleanup = null
      if (intent.frame !== null) window.cancelAnimationFrame(intent.frame)
      intent.frame = window.requestAnimationFrame(() => { intent.frame = window.requestAnimationFrame(() => { intent.frame = null; clearIntent() }) })
    }
    window.addEventListener('pointerup', disarm, { once: true })
    window.addEventListener('pointercancel', disarm, { once: true })
    intent.cleanup = () => { window.removeEventListener('pointerup', disarm); window.removeEventListener('pointercancel', disarm) }
  }, [clearIntent, intent, storageKey])

  const armKeyboardResize = useCallback<KeyboardEventHandler<HTMLElement>>((e) => {
    if (!storageKey || !RESIZE_KEYS.has(e.key)) return
    clearIntent(); intent.active = true
    intent.timer = window.setTimeout(clearIntent, 0)
  }, [clearIntent, intent, storageKey])

  const persistUserLayout = useCallback((layout: Layout) => {
    if (!storageKey || !intent.active) return false
    const normalized = normalizePanelLayout(layout, sig.split(SEP))
    if (!normalized) { console.warn('[panel-layout] Ignored invalid user resize layout', { storageKey, layout }); return false }
    try { window.localStorage.setItem(storageKey, JSON.stringify(normalized)); return true }
    catch (error) { console.warn('[panel-layout] Unable to persist user resize layout', { storageKey, error }); return false }
  }, [intent, sig, storageKey])

  const resizeHandleIntentProps = useMemo(() => ({ onPointerDownCapture: armPointerResize, onKeyDownCapture: armKeyboardResize }), [armKeyboardResize, armPointerResize])
  const isUserResizeActive = useCallback(() => intent.active, [intent])
  return { defaultLayout, resizeHandleIntentProps, isUserResizeActive, persistUserLayout }
}

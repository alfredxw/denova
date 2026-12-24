import { ChevronLeft, X } from 'lucide-react'
import { AnimatePresence, motion, useIsPresent, useReducedMotionConfig } from 'motion/react'
import { useEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import { novaEase } from '@/features/motion/motion-tokens'
import { useIsMobile } from '@/hooks/useIsMobile'
import { closeMobilePanes, MOBILE_PANES_CLOSE_EVENT } from './mobile-pane-events'

export interface MobilePane {
  id: string; title: string; side: 'left' | 'right'; content: ReactNode
  icon?: ReactNode; onOpen?: () => void; onClose?: () => void; className?: string; swipeToOpen?: boolean
}
export interface MobilePaneControls { openPaneId: string | null; openPane: (id: string) => void; closePane: () => void; togglePane: (id: string) => void }
export interface MobilePaneHostProps {
  panes: MobilePane[]; closeLabel: string; children: ReactNode | ((controls: MobilePaneControls) => ReactNode)
  className?: string; openPaneId?: string | null; onOpenPaneChange?: (id: string | null) => void; paneScope?: 'viewport' | 'surface'
}

function usePaneController(panes: MobilePane[], controlledId: string | null | undefined, onOpenPaneChange?: (id: string | null) => void, onBeforeOpen?: () => void) {
  const [internalId, setInternalId] = useState<string | null>(null)
  const openId = controlledId === undefined ? internalId : controlledId
  const pane = panes.find((p) => p.id === openId) ?? null
  const lastPaneRef = useRef<MobilePane | null>(pane)
  if (pane) lastPaneRef.current = pane

  const changePane = (nextId: string | null) => {
    if (nextId === openId) return
    if (nextId && !openId) onBeforeOpen?.()
    pane?.onClose?.()
    if (controlledId === undefined) setInternalId(nextId)
    onOpenPaneChange?.(nextId)
    if (nextId) panes.find((p) => p.id === nextId)?.onOpen?.()
  }
  const changeRef = useRef(changePane)
  changeRef.current = changePane

  useEffect(() => {
    const close = () => changeRef.current(null)
    window.addEventListener(MOBILE_PANES_CLOSE_EVENT, close)
    return () => window.removeEventListener(MOBILE_PANES_CLOSE_EVENT, close)
  }, [])
  useEffect(() => { if (openId && !pane) changeRef.current(null) }, [openId, pane])

  return {
    pane,
    renderedPane: pane ?? lastPaneRef.current,
    changePane,
    controls: {
      openPaneId: pane?.id ?? null,
      openPane: (id: string) => { if (panes.some((p) => p.id === id)) changePane(id) },
      closePane: () => changePane(null),
      togglePane: (id: string) => changePane(openId === id ? null : id),
    },
  }
}

function useDrawerSwipe(options: { surface: RefObject<HTMLDivElement | null>; drawer: RefObject<HTMLDivElement | null>; openSide?: 'left' | 'right'; sides: Array<'left' | 'right'>; onOpen: (side: 'left' | 'right') => void; onClose: () => void }) {
  const latest = useRef(options)
  latest.current = options
  useEffect(() => {
    let start: { x: number; y: number; side: 'left' | 'right'; closing: boolean } | undefined
    const begin = (e: TouchEvent) => {
      start = undefined
      const { surface, drawer, openSide, sides } = latest.current, target = e.target
      if (e.touches.length !== 1 || !(target instanceof Element) || target.closest('input, textarea, [contenteditable="true"], [role="slider"], [data-nova-swipe-ignore="true"]')) return
      const { clientX: x, clientY: y } = e.touches[0]
      if (openSide && drawer.current?.contains(target)) {
        if (target.closest('[data-mobile-drawer-header]')) start = { x, y, side: openSide, closing: true }
      } else if (!openSide && surface.current?.contains(target) && !target.closest('[role="dialog"], [role="menu"], [data-slot="popover-content"]')) {
        const side = x <= 24 ? 'left' : x >= window.innerWidth - 24 ? 'right' : undefined
        if (side && sides.includes(side)) start = { x, y, side, closing: false }
      }
    }
    const move = (e: TouchEvent) => {
      if (!start) return
      if (e.touches.length !== 1) { start = undefined; return }
      const dx = e.touches[0].clientX - start.x, dy = e.touches[0].clientY - start.y
      if (Math.abs(dy) > 8 && Math.abs(dy) >= Math.abs(dx)) { start = undefined; return }
      if (Math.abs(dx) > 8 && e.cancelable) e.preventDefault()
    }
    const end = (e: TouchEvent) => {
      const gesture = start; start = undefined
      if (!gesture || !e.changedTouches.length) return
      const dx = e.changedTouches[0].clientX - gesture.x, dy = e.changedTouches[0].clientY - gesture.y
      if (dx * (gesture.side === 'left' ? 1 : -1) * (gesture.closing ? -1 : 1) < 48 || Math.abs(dx) < Math.abs(dy) * 1.35) return
      if (e.cancelable) e.preventDefault()
      if (gesture.closing) latest.current.onClose()
      else latest.current.onOpen(gesture.side)
    }
    const cancel = () => { start = undefined }
    const listeners: Array<[keyof DocumentEventMap, (e: TouchEvent) => void, AddEventListenerOptions?]> = [
      ['touchstart', begin, { passive: true }], ['touchmove', move, { passive: false }], ['touchend', end, { passive: false }], ['touchcancel', cancel],
    ]
    listeners.forEach(([type, fn, opts]) => document.addEventListener(type, fn as EventListener, opts))
    return () => listeners.forEach(([type, fn]) => document.removeEventListener(type, fn as EventListener))
  }, [])
}

export function MobilePaneHost(props: MobilePaneHostProps) {
  return useIsMobile() ? <MobileSheetHost {...props} /> : <DesktopCollapsedPaneHost {...props} />
}

function MobileSheetHost({ panes, closeLabel, children, className, openPaneId, onOpenPaneChange }: MobilePaneHostProps) {
  const backRef = useRef<HTMLButtonElement>(null), surfaceRef = useRef<HTMLDivElement>(null), drawerRef = useRef<HTMLDivElement>(null), returnFocusRef = useRef<HTMLElement | null>(null)
  const { pane, renderedPane, changePane, controls } = usePaneController(panes, openPaneId, onOpenPaneChange, () => {
    closeMobilePanes()
    returnFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
  })
  useDrawerSwipe({
    surface: surfaceRef, drawer: drawerRef, openSide: pane?.side, sides: panes.filter((p) => p.swipeToOpen).map((p) => p.side),
    onOpen: (side) => { const target = panes.find((p) => p.side === side && p.swipeToOpen); if (target) changePane(target.id) },
    onClose: controls.closePane,
  })
  return (
    <div ref={surfaceRef} className={className ?? 'relative h-full min-h-0'} data-nova-mobile-pane-host="true">
      {typeof children === 'function' ? children(controls) : children}
      <Sheet open={Boolean(pane)} onOpenChange={(open) => { if (!open) changePane(null) }}>
        <SheetContent ref={drawerRef} side={renderedPane?.side ?? 'left'} showCloseButton={false} aria-describedby={undefined} data-nova-mobile-pane-content="true" className="nova-mobile-sheet gap-0 p-0 text-foreground"
          onOpenAutoFocus={(e) => { e.preventDefault(); backRef.current?.focus() }}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            const target = returnFocusRef.current; returnFocusRef.current = null
            if (!document.activeElement?.closest('[role="dialog"][data-state="open"]') && target?.isConnected && !target.closest('[inert], [hidden]') && target.getClientRects().length) target.focus({ preventScroll: true })
          }}>
          <header data-mobile-drawer-header className="nova-topbar flex min-h-12 shrink-0 items-center gap-2 border-b px-2">
            <Button ref={backRef} data-pane-back type="button" variant="ghost" size="icon" aria-label={closeLabel} onClick={controls.closePane}><ChevronLeft /></Button>
            <SheetTitle className="min-w-0 truncate text-sm">{renderedPane?.title}</SheetTitle>
          </header>
          <div className="min-h-0 flex-1 overflow-hidden">{renderedPane?.content}</div>
        </SheetContent>
      </Sheet>
    </div>
  )
}

function DesktopCollapsedPaneHost({ panes, closeLabel, children, className = 'relative h-full min-h-0', openPaneId, onOpenPaneChange, paneScope = 'viewport' }: MobilePaneHostProps) {
  const { pane, controls } = usePaneController(panes, openPaneId, onOpenPaneChange)
  return (
    <div className={className} data-nova-mobile-pane-host="true">
      {typeof children === 'function' ? children(controls) : children}
      <AnimatePresence initial={false}>{pane && <DesktopDrawer key={pane.id} pane={pane} closeLabel={closeLabel} paneScope={paneScope} onClose={controls.closePane} />}</AnimatePresence>
    </div>
  )
}

function DesktopDrawer({ pane, closeLabel, paneScope, onClose }: { pane: MobilePane; closeLabel: string; paneScope: 'viewport' | 'surface'; onClose: () => void }) {
  const titleId = `nova-mobile-pane-title-${pane.id}`, reducedMotion = useReducedMotionConfig(), interactive = useIsPresent()
  const closedX = pane.side === 'left' ? '-100%' : '100%', transition = reducedMotion ? { duration: 0 } : { duration: 0.18, ease: novaEase }
  const pos = paneScope === 'surface' ? 'absolute' : 'fixed', pe = { pointerEvents: interactive ? 'auto' as const : 'none' as const }
  return (
    <>
      <motion.div aria-hidden="true" data-nova-mobile-pane-overlay="true" className={`${pos} inset-0 z-50 bg-black`} initial={{ opacity: 0 }} animate={{ opacity: 0.5 }} exit={{ opacity: 0 }} transition={transition} style={pe} onClick={onClose} />
      <motion.section role="dialog" aria-modal={interactive} aria-labelledby={titleId} aria-hidden={!interactive} data-state={interactive ? 'open' : 'closed'} data-nova-mobile-pane-content="true" data-side={pane.side}
        className={`${pos} inset-y-0 z-50 flex w-[min(92vw,420px)] max-w-none flex-col gap-0 border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)] sm:max-w-none ${pane.side === 'left' ? 'left-0 border-r' : 'right-0 border-l'} ${pane.className || ''}`}
        initial={{ x: closedX }} animate={{ x: '0%' }} exit={{ x: closedX }} transition={transition} style={pe}>
        <div className="nova-topbar flex h-11 shrink-0 items-center justify-between border-b border-[var(--nova-border)] px-3">
          <h2 id={titleId} className="flex min-w-0 items-center gap-2 text-xs font-semibold text-[var(--nova-text)]">
            {pane.icon && <span className="flex h-4 w-4 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">{pane.icon}</span>}
            <span className="min-w-0 truncate">{pane.title}</span>
          </h2>
          <button type="button" className="nova-icon-button flex h-8 w-8 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" aria-label={closeLabel} onClick={onClose}><X className="h-4 w-4" /></button>
        </div>
        <div className="min-h-0 flex-1 overflow-hidden">{pane.content}</div>
      </motion.section>
    </>
  )
}

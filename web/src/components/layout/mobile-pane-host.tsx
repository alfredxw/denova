import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ChevronLeft, X } from 'lucide-react'
import { AnimatePresence, motion, useIsPresent, useReducedMotionConfig } from 'motion/react'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import { novaEase } from '@/features/motion/motion-tokens'
import { useIsMobile } from '@/hooks/useIsMobile'
import { closeMobilePanes, MOBILE_PANES_CLOSE_EVENT } from './mobile-pane-events'
import { useMobileDrawerSwipe } from './use-mobile-drawer-swipe'

export interface MobilePane {
  id: string
  title: string
  side: 'left' | 'right'
  content: ReactNode
  icon?: ReactNode
  onOpen?: () => void
  onClose?: () => void
  className?: string
  /** At most one default drawer per edge in a mobile surface. */
  swipeToOpen?: boolean
}

export interface MobilePaneControls {
  openPaneId: string | null
  openPane: (id: string) => void
  closePane: () => void
  togglePane: (id: string) => void
}

export interface MobilePaneHostProps {
  panes: MobilePane[]
  closeLabel: string
  children: ReactNode | ((controls: MobilePaneControls) => ReactNode)
  className?: string
  openPaneId?: string | null
  onOpenPaneChange?: (id: string | null) => void
  paneScope?: 'viewport' | 'surface'
}

const DRAWER_SETTLE_S = 0.18

function usePaneController(
  panes: MobilePane[],
  controlledId: string | null | undefined,
  onOpenPaneChange?: (id: string | null) => void,
  onBeforeOpen?: () => void,
) {
  const [internalId, setInternalId] = useState<string | null>(null)
  const openId = controlledId === undefined ? internalId : controlledId
  const pane = panes.find((item) => item.id === openId) ?? null
  const lastPaneRef = useRef<MobilePane | null>(pane)
  if (pane) lastPaneRef.current = pane

  const changePane = (nextId: string | null) => {
    if (nextId === openId) return
    if (nextId && !openId) onBeforeOpen?.()
    pane?.onClose?.()
    if (controlledId === undefined) setInternalId(nextId)
    onOpenPaneChange?.(nextId)
    if (nextId) panes.find((item) => item.id === nextId)?.onOpen?.()
  }
  const changeRef = useRef(changePane)
  changeRef.current = changePane

  useEffect(() => {
    const close = () => changeRef.current(null)
    window.addEventListener(MOBILE_PANES_CLOSE_EVENT, close)
    return () => window.removeEventListener(MOBILE_PANES_CLOSE_EVENT, close)
  }, [])
  useEffect(() => {
    if (openId && !pane) changeRef.current(null)
  }, [openId, pane])

  const controls: MobilePaneControls = {
    openPaneId: pane?.id ?? null,
    openPane: (id) => { if (panes.some((item) => item.id === id)) changePane(id) },
    closePane: () => changePane(null),
    togglePane: (id) => changePane(openId === id ? null : id),
  }
  return { pane, renderedPane: pane ?? lastPaneRef.current, changePane, controls }
}

export function MobilePaneHost(props: MobilePaneHostProps) {
  return useIsMobile() ? <MobileSheetHost {...props} /> : <DesktopCollapsedPaneHost {...props} />
}

/** Touch panes share modal focus, dismissal, and opt-in edge swipe behavior. */
function MobileSheetHost({ panes, closeLabel, children, className, openPaneId, onOpenPaneChange }: MobilePaneHostProps) {
  const backRef = useRef<HTMLButtonElement>(null)
  const surfaceRef = useRef<HTMLDivElement>(null)
  const drawerRef = useRef<HTMLDivElement>(null)
  const returnFocusRef = useRef<HTMLElement | null>(null)
  const { pane, renderedPane, changePane, controls } = usePaneController(panes, openPaneId, onOpenPaneChange, () => {
    closeMobilePanes()
    returnFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
  })

  useMobileDrawerSwipe({
    surface: surfaceRef, drawer: drawerRef, openSide: pane?.side,
    sides: panes.filter((item) => item.swipeToOpen).map((item) => item.side),
    onOpen: (side) => { const target = panes.find((item) => item.side === side && item.swipeToOpen); if (target) changePane(target.id) },
    onClose: controls.closePane,
  })

  return (
    <div ref={surfaceRef} className={className ?? 'relative h-full min-h-0'} data-nova-mobile-pane-host="true">
      {typeof children === 'function' ? children(controls) : children}
      <Sheet open={Boolean(pane)} onOpenChange={(open) => { if (!open) changePane(null) }}>
        <SheetContent
          ref={drawerRef}
          side={renderedPane?.side ?? 'left'}
          showCloseButton={false}
          aria-describedby={undefined}
          data-nova-mobile-pane-content="true"
          className="nova-mobile-sheet gap-0 p-0 text-foreground"
          onOpenAutoFocus={(event) => {
            // Opening a file or settings pane must not summon the soft keyboard.
            event.preventDefault()
            backRef.current?.focus()
          }}
          onCloseAutoFocus={(event) => {
            // Controls live outside SheetTrigger, so restore the original keyboard focus explicitly.
            event.preventDefault()
            const target = returnFocusRef.current
            returnFocusRef.current = null
            if (document.activeElement?.closest('[role="dialog"][data-state="open"]')) return
            if (target?.isConnected && !target.closest('[inert], [hidden]') && target.getClientRects().length) {
              target.focus({ preventScroll: true })
            }
          }}
        >
          <header data-mobile-drawer-header className="nova-topbar flex min-h-12 shrink-0 items-center gap-2 border-b px-2">
            <Button ref={backRef} data-pane-back type="button" variant="ghost" size="icon" aria-label={closeLabel} onClick={controls.closePane}>
              <ChevronLeft />
            </Button>
            <SheetTitle className="min-w-0 truncate text-sm">{renderedPane?.title}</SheetTitle>
          </header>
          <div className="min-h-0 flex-1 overflow-hidden">{renderedPane?.content}</div>
        </SheetContent>
      </Sheet>
    </div>
  )
}

/** Surface- or viewport-scoped overlay drawer used when a narrow desktop container collapses side panes. */
function DesktopCollapsedPaneHost({
  panes,
  closeLabel,
  children,
  className = 'relative h-full min-h-0',
  openPaneId,
  onOpenPaneChange,
  paneScope = 'viewport',
}: MobilePaneHostProps) {
  const { pane, controls } = usePaneController(panes, openPaneId, onOpenPaneChange)
  return (
    <div className={className} data-nova-mobile-pane-host="true">
      {typeof children === 'function' ? children(controls) : children}
      <AnimatePresence initial={false}>
        {pane ? (
          <DesktopDrawer key={pane.id} pane={pane} closeLabel={closeLabel} paneScope={paneScope} onClose={controls.closePane} />
        ) : null}
      </AnimatePresence>
    </div>
  )
}

function DesktopDrawer({ pane, closeLabel, paneScope, onClose }: {
  pane: MobilePane
  closeLabel: string
  paneScope: 'viewport' | 'surface'
  onClose: () => void
}) {
  const titleId = `nova-mobile-pane-title-${pane.id}`
  const reducedMotion = useReducedMotionConfig()
  const interactive = useIsPresent()
  const closedOffset = pane.side === 'left' ? '-100%' : '100%'
  const transition = reducedMotion ? { duration: 0 } : { duration: DRAWER_SETTLE_S, ease: novaEase }
  const positionClass = paneScope === 'surface' ? 'absolute' : 'fixed'

  return (
    <>
      <motion.div
        aria-hidden="true"
        data-nova-mobile-pane-overlay="true"
        className={`${positionClass} inset-0 z-50 bg-black`}
        initial={{ opacity: 0 }}
        animate={{ opacity: 0.5 }}
        exit={{ opacity: 0 }}
        transition={transition}
        style={{ pointerEvents: interactive ? 'auto' : 'none' }}
        onClick={onClose}
      />
      <motion.section
        role="dialog"
        aria-modal={interactive}
        aria-labelledby={titleId}
        aria-hidden={!interactive}
        data-state={interactive ? 'open' : 'closed'}
        data-nova-mobile-pane-content="true"
        data-side={pane.side}
        className={`${positionClass} inset-y-0 z-50 flex w-[min(92vw,420px)] max-w-none flex-col gap-0 border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)] sm:max-w-none ${pane.side === 'left' ? 'left-0 border-r' : 'right-0 border-l'} ${pane.className || ''}`}
        initial={{ x: closedOffset }}
        animate={{ x: '0%' }}
        exit={{ x: closedOffset }}
        transition={transition}
        style={{ pointerEvents: interactive ? 'auto' : 'none' }}
      >
        <div className="nova-topbar flex h-11 shrink-0 items-center justify-between border-b border-[var(--nova-border)] px-3">
          <h2 id={titleId} className="flex min-w-0 items-center gap-2 text-xs font-semibold text-[var(--nova-text)]">
            {pane.icon ? <span className="flex h-4 w-4 shrink-0 items-center justify-center text-[var(--nova-text-muted)]">{pane.icon}</span> : null}
            <span className="min-w-0 truncate">{pane.title}</span>
          </h2>
          <button type="button" className="nova-icon-button flex h-8 w-8 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" aria-label={closeLabel} onClick={onClose}>
            <X className="h-4 w-4" />
          </button>
        </div>
        <div className="min-h-0 flex-1 overflow-hidden">{pane.content}</div>
      </motion.section>
    </>
  )
}

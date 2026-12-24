import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { Panel, useGroupRef, type Layout } from 'react-resizable-panels'
import { useIsMobile } from '@/hooks/useIsMobile'
import { MobilePaneHost, type MobilePane, type MobilePaneControls } from './mobile-pane-host'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, InlineCollapsiblePane, PanelMotionGroup, PanelMotionPanel } from './panel-motion'
import { createStablePortalHost, StablePortalSlot } from './stable-portal-slot'
import { resolvePanelInitialSize, usePersistedPanelLayout } from './use-persisted-panel-layout'

export type AdaptivePanelSize = `${number}px` | `${number}%`

export interface AdaptiveSurfacePane {
  id: string; title: string; side: 'left' | 'right'; content: ReactNode; icon?: ReactNode; enabled?: boolean
  desktopClassName?: string; mobileClassName?: string; desktopVisible?: boolean; desktopSize?: string
  desktopCollapsedSize?: string; desktopCollapsedContent?: ReactNode; onOpen?: () => void; onClose?: () => void
}
export interface AdaptiveSurfaceControls extends MobilePaneControls { isMobile: boolean; openLeft: () => void; openRight: () => void }
export interface AdaptiveSurfaceSideResize { layoutKey: string; label: string; defaultSize?: AdaptivePanelSize; minSize?: `${number}px`; maxSize?: AdaptivePanelSize; mainMinSize?: `${number}px` }
export interface AdaptivePanelSizing { left: AdaptiveSurfaceSideResize; right: AdaptiveSurfaceSideResize; leftVisible: boolean; rightVisible: boolean; rightExpanded: boolean }

const CLOSED_CONTROLS: MobilePaneControls = { openPaneId: null, openPane: () => {}, closePane: () => {}, togglePane: () => {} }
const sizeToPx = (size: AdaptivePanelSize, available: number) => (size.endsWith('%') ? parseFloat(size) / 100 * available : parseFloat(size))
const gridFor = (hasL: boolean, hasR: boolean) => (hasL && hasR ? 'grid-cols-[18rem_minmax(0,1fr)_minmax(320px,28rem)]' : hasL ? 'grid-cols-[18rem_minmax(0,1fr)]' : hasR ? 'grid-cols-[minmax(0,1fr)_minmax(320px,28rem)]' : 'grid-cols-[minmax(0,1fr)]')

export function adaptivePanelMinimumWidth(s: AdaptivePanelSizing) {
  const main = s.rightExpanded ? 0 : parseFloat(s.right.mainMinSize ?? '240px')
  const right = s.rightVisible ? parseFloat(s.right.minSize ?? '300px') : 0
  const left = s.leftVisible ? parseFloat(s.left.minSize ?? '200px') : 0
  return left + Math.max(parseFloat(s.left.mainMinSize ?? '320px'), main + right)
}

export function resolveAdaptivePanelLayout(s: AdaptivePanelSizing, width: number, leftPixels: number, rightRatio: number) {
  if (width <= 0 || width < adaptivePanelMinimumWidth(s)) return null
  const leftMin = s.leftVisible ? parseFloat(s.left.minSize ?? '200px') : 0
  const mainMin = s.rightExpanded ? 0 : parseFloat(s.right.mainMinSize ?? '240px')
  const rightMin = s.rightVisible ? parseFloat(s.right.minSize ?? '300px') : 0
  const leftMax = s.leftVisible ? Math.max(leftMin, Math.min(sizeToPx(s.left.maxSize ?? '40%', width), width - Math.max(parseFloat(s.left.mainMinSize ?? '320px'), mainMin + rightMin))) : 0
  const left = Math.min(leftMax, Math.max(leftMin, leftPixels)), content = width - left
  const rightMax = s.rightVisible ? (s.rightExpanded ? content : Math.max(rightMin, Math.min(sizeToPx(s.right.maxSize ?? '65%', content), content - mainMin))) : 0
  const right = s.rightExpanded ? content : Math.min(rightMax, Math.max(rightMin, content * rightRatio))
  return {
    layout: { left: left / width * 100, main: (content - right) / width * 100, right: right / width * 100 },
    minimum: { left: leftMin, main: mainMin, right: rightMin },
    maximum: { left: leftMax, main: s.rightExpanded ? 0 : width, right: rightMax },
  }
}

function AdaptiveResizablePanes({ left, right, sizing, children }: { left: AdaptiveSurfacePane; right: AdaptiveSurfacePane | null; sizing: AdaptivePanelSizing; children: ReactNode }) {
  const groupRef = useGroupRef(), elementRef = useRef<HTMLDivElement>(null)
  const applyingRef = useRef(false), prevWidthRef = useRef(0)
  const [width, setWidth] = useState(0), [leftPixels, setLeftPixels] = useState<number | null>(null)
  const leftLayout = usePersistedPanelLayout({ storageKey: sizing.left.layoutKey, panelIds: ['left', 'main'] })
  const rightLayout = usePersistedPanelLayout({ storageKey: sizing.right.layoutKey, panelIds: ['main', 'right'] })
  const preferredRight = useRef<{ key: string; ratio: number | null }>({ key: sizing.right.layoutKey, ratio: null })
  if (preferredRight.current.key !== sizing.right.layoutKey) preferredRight.current = { key: sizing.right.layoutKey, ratio: null }

  const initialLeftPx = (w: number) => (leftLayout.defaultLayout?.left ? (w * leftLayout.defaultLayout.left) / 100 : sizeToPx(sizing.left.defaultSize ?? '288px', w))
  const resolve = (w: number, navPx = leftPixels ?? initialLeftPx(w)) => {
    if (w <= 0) return null
    const contentW = w - (sizing.leftVisible ? navPx : 0)
    preferredRight.current.ratio ??= rightLayout.defaultLayout?.right ? rightLayout.defaultLayout.right / 100 : sizeToPx(sizing.right.defaultSize ?? '420px', contentW) / contentW
    return resolveAdaptivePanelLayout(sizing, w, navPx, preferredRight.current.ratio)
  }

  const applyLayout = (navPx?: number) => {
    if (applyingRef.current || !groupRef.current) return
    const el = elementRef.current, measuredW = el?.clientWidth ?? 0, target = resolve(measuredW, navPx)
    if (!target) return
    if (measuredW !== prevWidthRef.current) el?.setAttribute('data-nova-panel-motion-suspended', 'true')
    applyingRef.current = true
    try { groupRef.current.setLayout(target.layout) } finally { applyingRef.current = false }
  }

  const onLayoutChange = (layout: Layout) => {
    if (applyingRef.current) return
    const measuredW = elementRef.current?.clientWidth ?? 0
    let navPx: number | undefined
    if (sizing.leftVisible && leftLayout.isUserResizeActive()) {
      navPx = (layout.left / 100) * measuredW
      setLeftPixels(navPx)
      leftLayout.persistUserLayout({ left: layout.left, main: 100 - layout.left })
    } else if (sizing.rightVisible && !sizing.rightExpanded && rightLayout.isUserResizeActive()) {
      preferredRight.current.ratio = layout.right / (layout.main + layout.right)
      rightLayout.persistUserLayout({ main: 100 * (1 - preferredRight.current.ratio), right: 100 * preferredRight.current.ratio })
    }
    applyLayout(navPx)
  }

  useLayoutEffect(() => {
    const el = elementRef.current
    if (!el) return
    const measure = () => { if (el.clientWidth > 0) { setWidth(el.clientWidth); setLeftPixels((c) => c ?? initialLeftPx(el.clientWidth)) } }
    measure()
    let frame = 0
    const observer = new ResizeObserver(() => { cancelAnimationFrame(frame); frame = requestAnimationFrame(measure) })
    observer.observe(el)
    return () => { observer.disconnect(); cancelAnimationFrame(frame) }
  }, [])

  useLayoutEffect(() => {
    const el = elementRef.current
    if (!el || width <= 0) return
    const passive = prevWidthRef.current !== width
    if (passive) el.setAttribute('data-nova-panel-motion-suspended', 'true')
    applyLayout()
    if (passive) { el.getBoundingClientRect(); el.removeAttribute('data-nova-panel-motion-suspended') }
    prevWidthRef.current = width
  })

  const resolved = resolve(width)
  const min = resolved?.minimum ?? { left: 0, main: 0, right: 0 }
  const max = resolved?.maximum ?? { left: '100%', main: '100%', right: '100%' }
  return (
    <PanelMotionGroup id={sizing.left.layoutKey} data-nova-content-layout-key={sizing.right.layoutKey} elementRef={elementRef} groupRef={groupRef} orientation="horizontal" resizeTargetMinimumSize={{ coarse: 16, fine: 1 }} onLayoutChange={onLayoutChange} className="h-full min-h-0 min-w-0 flex-1">
      <PanelMotionPanel id="left" visible={sizing.leftVisible} side="left" minSize={min.left} maxSize={max.left} disabled={!sizing.leftVisible} className={`min-w-0 ${left.desktopClassName ?? ''}`}>{left.content}</PanelMotionPanel>
      <CollapsiblePanelSeparator visible={sizing.leftVisible} aria-label={sizing.left.label} {...leftLayout.resizeHandleIntentProps} />
      <PanelMotionPanel id="main" visible={!sizing.rightExpanded} side="left" minSize={min.main} maxSize={max.main} disabled={sizing.rightExpanded} className="min-w-0">{children}</PanelMotionPanel>
      <CollapsiblePanelSeparator visible={sizing.rightVisible && !sizing.rightExpanded} aria-label={sizing.right.label} {...rightLayout.resizeHandleIntentProps} />
      <PanelMotionPanel id="right" visible={sizing.rightVisible} side="right" minSize={min.right} maxSize={max.right} disabled={!sizing.rightVisible} className={`min-w-0 ${right?.desktopClassName ?? ''}`}>{right?.content}</PanelMotionPanel>
    </PanelMotionGroup>
  )
}

export function AdaptiveSurface({
  left, right, children, desktopOverlay, className = 'h-full min-h-0', mainClassName = 'min-h-0 min-w-0',
  desktopGridClassName, leftResize, rightResize, rightExpanded = false, collapseAt, mobilePaneScope = 'viewport',
}: {
  left?: AdaptiveSurfacePane; right?: AdaptiveSurfacePane; children: ReactNode | ((controls: AdaptiveSurfaceControls) => ReactNode)
  desktopOverlay?: ReactNode; className?: string; mainClassName?: string; desktopGridClassName?: string
  leftResize?: AdaptiveSurfaceSideResize; rightResize?: AdaptiveSurfaceSideResize; rightExpanded?: boolean; collapseAt?: number; mobilePaneScope?: 'viewport' | 'surface'
}) {
  const { t } = useTranslation()
  const viewportMobile = useIsMobile()
  const desktopLeft = left && left.enabled !== false ? left : null
  const desktopRight = right && right.enabled !== false ? right : null
  const leftVisible = Boolean(desktopLeft && desktopLeft.desktopVisible !== false)
  const rightVisible = Boolean(desktopRight && desktopRight.desktopVisible !== false)
  const expandRight = rightVisible && rightExpanded
  const threePaneMin = leftResize && rightResize ? adaptivePanelMinimumWidth({ left: leftResize, right: rightResize, leftVisible, rightVisible, rightExpanded: expandRight }) : 0
  const rawCollapse = Math.max(collapseAt ?? 0, threePaneMin)
  const collapseWidth = Number.isFinite(rawCollapse) && rawCollapse > 0 ? rawCollapse : null
  const containerRef = useRef<HTMLDivElement>(null)
  const [widthCollapsed, setWidthCollapsed] = useState(false)

  useLayoutEffect(() => {
    if (collapseWidth === null) { setWidthCollapsed(false); return }
    const el = containerRef.current
    if (!el) return
    const update = (w: number) => { if (Number.isFinite(w) && w > 0) setWidthCollapsed((c) => (c === (w < collapseWidth) ? c : w < collapseWidth)) }
    update(el.getBoundingClientRect().width)
    if (typeof ResizeObserver === 'undefined') return
    let frame = 0
    const observer = new ResizeObserver((entries) => {
      const entry = entries.find((item) => item.target === el)
      if (entry) { cancelAnimationFrame(frame); frame = requestAnimationFrame(() => update(entry.contentRect.width)) }
    })
    observer.observe(el)
    return () => { observer.disconnect(); cancelAnimationFrame(frame) }
  }, [collapseWidth])

  const isMobile = viewportMobile || widthCollapsed
  const [mainHost] = useState(() => createStablePortalHost('flex h-full min-h-0 w-full min-w-0 flex-col'))
  const [mobileOpenPaneId, setMobileOpenPaneId] = useState<string | null>(null)
  const mobileControlsRef = useRef<MobilePaneControls>(CLOSED_CONTROLS)
  const retainedRef = useRef<{ left: AdaptiveSurfacePane | null; right: AdaptiveSurfacePane | null }>({ left: null, right: null })
  if (desktopLeft) retainedRef.current.left = desktopLeft
  if (desktopRight) retainedRef.current.right = desktopRight
  const leftPanelLayout = usePersistedPanelLayout({ storageKey: leftResize?.layoutKey, panelIds: ['left', 'main'] })
  const rightPanelLayout = usePersistedPanelLayout({ storageKey: rightResize?.layoutKey, panelIds: ['main', 'right'] })

  useEffect(() => { if (!isMobile) setMobileOpenPaneId(null) }, [isMobile])

  const leftId = desktopLeft?.id ?? null, rightId = desktopRight?.id ?? null
  const adaptiveControls = useMemo<AdaptiveSurfaceControls>(() => ({
    openPaneId: mobileOpenPaneId,
    openPane: (id) => mobileControlsRef.current.openPane(id),
    closePane: () => mobileControlsRef.current.closePane(),
    togglePane: (id) => mobileControlsRef.current.togglePane(id),
    isMobile,
    openLeft: () => { if (isMobile && leftId) mobileControlsRef.current.openPane(leftId) },
    openRight: () => { if (isMobile && rightId) mobileControlsRef.current.openPane(rightId) },
  }), [isMobile, leftId, mobileOpenPaneId, rightId])

  const mainContent = useMemo(() => (typeof children === 'function' ? children(adaptiveControls) : children), [adaptiveControls, children])
  const mainSlot = <StablePortalSlot host={mainHost} fallback={mainContent} data-nova-adaptive-main="true" className={`flex h-full min-h-0 min-w-0 flex-col ${mainClassName}`} />
  const { left: retainedLeft, right: retainedRight } = retainedRef.current

  let surface: ReactNode
  if (isMobile) {
    const mobilePanes: MobilePane[] = [desktopLeft, desktopRight].filter((p): p is AdaptiveSurfacePane => Boolean(p)).map(({ mobileClassName, ...p }) => ({ ...p, className: mobileClassName }))
    surface = (
      <MobilePaneHost panes={mobilePanes} closeLabel={t('common.close')} className={`relative h-full min-h-0 ${className}`} openPaneId={mobileOpenPaneId} onOpenPaneChange={setMobileOpenPaneId} paneScope={mobilePaneScope}>
        {(controls) => <AdaptiveMobileMainSlot controls={controls} controlsRef={mobileControlsRef}>{mainSlot}</AdaptiveMobileMainSlot>}
      </MobilePaneHost>
    )
  } else if (leftResize && rightResize && retainedLeft) {
    surface = (
      <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="both">
        <AdaptiveResizablePanes key={leftResize.layoutKey} left={retainedLeft} right={retainedRight} sizing={{ left: leftResize, right: rightResize, leftVisible, rightVisible, rightExpanded: expandRight }}>{mainSlot}</AdaptiveResizablePanes>
      </div>
    )
  } else if (leftResize && retainedLeft) {
    surface = (
      <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="left">
        <PanelMotionGroup id={leftResize.layoutKey} orientation="horizontal" resizeTargetMinimumSize={{ coarse: 16, fine: 1 }} defaultLayout={leftVisible ? leftPanelLayout.defaultLayout : undefined} onLayoutChanged={(l) => { if (leftVisible) leftPanelLayout.persistUserLayout(l) }} className="h-full min-h-0 min-w-0 flex-1">
          <CollapsibleResizablePanel id="left" visible={leftVisible} side="left" initialExpandSize={resolvePanelInitialSize(leftPanelLayout.defaultLayout, 'left', leftResize.defaultSize ?? '288px')} restorationKey={leftResize.layoutKey} defaultSize={leftResize.defaultSize ?? '288px'} minSize={leftResize.minSize ?? '200px'} maxSize={leftResize.maxSize ?? '40%'} groupResizeBehavior="preserve-pixel-size" collapsedSize={retainedLeft.desktopCollapsedSize} collapsedChildren={retainedLeft.desktopCollapsedContent} className={`min-w-0 ${retainedLeft.desktopClassName ?? ''}`}>{retainedLeft.content}</CollapsibleResizablePanel>
          <CollapsiblePanelSeparator visible={leftVisible} aria-label={leftResize.label} {...leftPanelLayout.resizeHandleIntentProps} />
          <Panel id="main" minSize={leftResize.mainMinSize ?? '320px'} className="min-w-0"><div className={`grid h-full min-h-0 min-w-0 ${gridFor(false, Boolean(desktopRight))}`}>{mainSlot}{desktopRight && <AdaptiveDesktopPane pane={desktopRight} />}</div></Panel>
        </PanelMotionGroup>
      </div>
    )
  } else if (rightResize) {
    surface = (
      <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="right">
        {desktopLeft && <AdaptiveDesktopPane pane={desktopLeft} />}
        <PanelMotionGroup id={rightResize.layoutKey} orientation="horizontal" resizeTargetMinimumSize={{ coarse: 16, fine: 1 }} defaultLayout={rightVisible ? rightPanelLayout.defaultLayout : undefined} onLayoutChanged={(l) => { if (rightVisible && !expandRight) rightPanelLayout.persistUserLayout(l) }} className="h-full min-h-0 min-w-0">
          <CollapsibleResizablePanel id="main" visible={!expandRight} side="left" restorationKey={rightResize.layoutKey} minSize={rightResize.mainMinSize ?? '240px'} className="min-w-0">{mainSlot}</CollapsibleResizablePanel>
          <CollapsiblePanelSeparator visible={rightVisible && !expandRight} aria-label={rightResize.label} {...rightPanelLayout.resizeHandleIntentProps} />
          <CollapsibleResizablePanel id="right" visible={rightVisible} side="right" initialExpandSize={resolvePanelInitialSize(rightPanelLayout.defaultLayout, 'right', rightResize.defaultSize ?? '420px')} restorationKey={rightResize.layoutKey} defaultSize={rightResize.defaultSize ?? '420px'} minSize={rightResize.minSize ?? '300px'} maxSize={expandRight ? '100%' : rightResize.maxSize ?? '65%'} groupResizeBehavior="preserve-pixel-size" collapsedSize={retainedRight?.desktopCollapsedSize} collapsedChildren={retainedRight?.desktopCollapsedContent} className={`min-w-0 ${retainedRight?.desktopClassName ?? ''}`}>{retainedRight?.content ?? null}</CollapsibleResizablePanel>
        </PanelMotionGroup>
      </div>
    )
  } else {
    surface = (
      <div className={`grid h-full min-h-0 ${className} ${desktopGridClassName || gridFor(Boolean(desktopLeft), Boolean(desktopRight))}`}>
        {desktopLeft && <AdaptiveDesktopPane pane={desktopLeft} />}{mainSlot}{desktopRight && <AdaptiveDesktopPane pane={desktopRight} />}
      </div>
    )
  }

  const wrapped = collapseWidth === null ? surface : <div ref={containerRef} data-nova-adaptive-container="true" className="h-full min-h-0 min-w-0 w-full">{surface}</div>
  const hosted = desktopOverlay !== undefined ? <div data-nova-adaptive-overlay-host="true" className="relative h-full min-h-0 min-w-0">{wrapped}{!isMobile && desktopOverlay}</div> : wrapped
  return <>{hosted}{mainHost && createPortal(mainContent, mainHost, 'adaptive-main-content')}</>
}

function AdaptiveDesktopPane({ pane }: { pane: AdaptiveSurfacePane }) {
  const visible = pane.desktopVisible !== false
  return pane.desktopSize
    ? <InlineCollapsiblePane visible={visible} side={pane.side} size={pane.desktopSize} collapsedSize={pane.desktopCollapsedSize} collapsedChildren={pane.desktopCollapsedContent} className={pane.desktopClassName}>{pane.content}</InlineCollapsiblePane>
    : <div className={pane.desktopClassName} hidden={!visible} aria-hidden={!visible} inert={!visible}>{pane.content}</div>
}

function AdaptiveMobileMainSlot({ controls, controlsRef, children }: { controls: MobilePaneControls; controlsRef: { current: MobilePaneControls }; children: ReactNode }) {
  useLayoutEffect(() => { controlsRef.current = controls }, [controls, controlsRef])
  return children
}

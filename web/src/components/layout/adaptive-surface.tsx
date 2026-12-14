import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Panel } from 'react-resizable-panels'
import { useTranslation } from 'react-i18next'
import { useIsMobile } from '@/hooks/useIsMobile'
import { MobilePaneHost, type MobilePane, type MobilePaneControls } from './mobile-pane-host'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, InlineCollapsiblePane, PanelMotionGroup } from './panel-motion'
import { createStablePortalHost, StablePortalSlot } from './stable-portal-slot'
import { resolvePanelInitialSize, usePersistedPanelLayout } from './use-persisted-panel-layout'
import { adaptivePanelMinimumWidth, type AdaptivePanelSize } from './adaptive-panel-layout'
import { AdaptiveResizablePanes } from './adaptive-resizable-panes'

export interface AdaptiveSurfacePane {
  id: string
  title: string
  side: 'left' | 'right'
  content: ReactNode
  icon?: ReactNode
  enabled?: boolean
  desktopClassName?: string
  mobileClassName?: string
  desktopVisible?: boolean
  desktopSize?: string
  desktopCollapsedSize?: string
  desktopCollapsedContent?: ReactNode
  onOpen?: () => void
  onClose?: () => void
}

export interface AdaptiveSurfaceControls extends MobilePaneControls {
  isMobile: boolean
  openLeft: () => void
  openRight: () => void
}

export interface AdaptiveSurfaceSideResize {
  layoutKey: string
  label: string
  defaultSize?: AdaptivePanelSize
  minSize?: `${number}px`
  maxSize?: AdaptivePanelSize
  mainMinSize?: `${number}px`
}

interface AdaptiveSurfaceProps {
  left?: AdaptiveSurfacePane
  right?: AdaptiveSurfacePane
  children: ReactNode | ((controls: AdaptiveSurfaceControls) => ReactNode)
  desktopOverlay?: ReactNode
  className?: string
  mainClassName?: string
  desktopGridClassName?: string
  leftResize?: AdaptiveSurfaceSideResize
  rightResize?: AdaptiveSurfaceSideResize
  rightExpanded?: boolean
  collapseAt?: number
  mobilePaneScope?: 'viewport' | 'surface'
}

const RESIZE_SEP_CLASS = 'nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none'
const CLOSED_CONTROLS: MobilePaneControls = { openPaneId: null, openPane: () => {}, closePane: () => {}, togglePane: () => {} }

export function AdaptiveSurface({
  left,
  right,
  children,
  desktopOverlay,
  className = 'h-full min-h-0',
  mainClassName = 'min-h-0 min-w-0',
  desktopGridClassName,
  leftResize,
  rightResize,
  rightExpanded = false,
  collapseAt,
  mobilePaneScope = 'viewport',
}: AdaptiveSurfaceProps) {
  const { t } = useTranslation()
  const viewportMobile = useIsMobile()
  const leftVisible = Boolean(left && left.enabled !== false && left.desktopVisible !== false)
  const rightVisible = Boolean(right && right.enabled !== false && right.desktopVisible !== false)
  const threePaneMin = leftResize && rightResize
    ? adaptivePanelMinimumWidth({ left: leftResize, right: rightResize, leftVisible, rightVisible, rightExpanded: rightVisible && rightExpanded })
    : 0
  const collapseWidth = normalizeCollapseWidth(Math.max(collapseAt ?? 0, threePaneMin))
  const { containerRef, widthCollapsed } = useWidthCollapse(collapseWidth)
  const isMobile = viewportMobile || widthCollapsed
  const panes = [left, right].filter((pane): pane is AdaptiveSurfacePane => Boolean(pane && pane.enabled !== false))
  const [mainContentHost] = useState(() => createStablePortalHost('flex h-full min-h-0 w-full min-w-0 flex-col'))
  const [mobileOpenPaneId, setMobileOpenPaneId] = useState<string | null>(null)
  const mobileControlsRef = useRef<MobilePaneControls>(CLOSED_CONTROLS)
  const retainedLeftRef = useRef<AdaptiveSurfacePane | null>(null)
  const retainedRightRef = useRef<AdaptiveSurfacePane | null>(null)
  if (left && left.enabled !== false) retainedLeftRef.current = left
  if (right && right.enabled !== false) retainedRightRef.current = right
  const leftPanelLayout = usePersistedPanelLayout({ storageKey: leftResize?.layoutKey, panelIds: ['left', 'main'] })
  const rightPanelLayout = usePersistedPanelLayout({ storageKey: rightResize?.layoutKey, panelIds: ['main', 'right'] })

  useEffect(() => { if (!isMobile) setMobileOpenPaneId(null) }, [isMobile])

  const openPane = useCallback((id: string) => mobileControlsRef.current.openPane(id), [])
  const closePane = useCallback(() => mobileControlsRef.current.closePane(), [])
  const togglePane = useCallback((id: string) => mobileControlsRef.current.togglePane(id), [])
  const leftPaneId = left && left.enabled !== false ? left.id : null
  const rightPaneId = right && right.enabled !== false ? right.id : null
  const openLeft = useCallback(() => { if (isMobile && leftPaneId) openPane(leftPaneId) }, [isMobile, leftPaneId, openPane])
  const openRight = useCallback(() => { if (isMobile && rightPaneId) openPane(rightPaneId) }, [isMobile, openPane, rightPaneId])
  const adaptiveControls = useMemo<AdaptiveSurfaceControls>(
    () => ({ openPaneId: mobileOpenPaneId, openPane, closePane, togglePane, isMobile, openLeft, openRight }),
    [closePane, isMobile, mobileOpenPaneId, openLeft, openPane, openRight, togglePane],
  )
  const mainContent = useMemo(() => (typeof children === 'function' ? children(adaptiveControls) : children), [adaptiveControls, children])
  const mainContentPortal = mainContentHost ? createPortal(mainContent, mainContentHost, 'adaptive-main-content') : null
  const mainContentSlot = (
    <StablePortalSlot host={mainContentHost} fallback={mainContent} data-nova-adaptive-main="true" className={`flex h-full min-h-0 min-w-0 flex-col ${mainClassName}`} />
  )

  let surface: ReactNode
  if (isMobile) {
    const mobilePanes: MobilePane[] = panes.map(({ mobileClassName, ...pane }) => ({ ...pane, className: mobileClassName }))
    surface = (
      <MobilePaneHost panes={mobilePanes} closeLabel={t('common.close')} className={`relative h-full min-h-0 ${className}`} openPaneId={mobileOpenPaneId} onOpenPaneChange={setMobileOpenPaneId} paneScope={mobilePaneScope}>
        {(controls) => <AdaptiveMobileMainSlot controls={controls} controlsRef={mobileControlsRef}>{mainContentSlot}</AdaptiveMobileMainSlot>}
      </MobilePaneHost>
    )
  } else {
    const desktopLeft = left && left.enabled !== false ? left : null
    const desktopRight = right && right.enabled !== false ? right : null
    const retainedLeft = retainedLeftRef.current
    const retainedRight = retainedRightRef.current
    const expandRight = rightVisible && rightExpanded

    const rightResizeSurface = rightResize ? (
      <PanelMotionGroup
        id={rightResize.layoutKey}
        orientation="horizontal"
        resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
        defaultLayout={rightVisible ? rightPanelLayout.defaultLayout : undefined}
        onLayoutChanged={(layout) => { if (rightVisible && !expandRight) rightPanelLayout.persistUserLayout(layout) }}
        className="h-full min-h-0 min-w-0"
      >
        <CollapsibleResizablePanel id="main" visible={!expandRight} side="left" restorationKey={rightResize.layoutKey} minSize={rightResize.mainMinSize ?? '240px'} className="min-w-0">
          {mainContentSlot}
        </CollapsibleResizablePanel>
        <CollapsiblePanelSeparator visible={rightVisible && !expandRight} aria-label={rightResize.label} className={RESIZE_SEP_CLASS} {...rightPanelLayout.resizeHandleIntentProps} />
        <CollapsibleResizablePanel
          id="right"
          visible={rightVisible}
          side="right"
          initialExpandSize={resolvePanelInitialSize(rightPanelLayout.defaultLayout, 'right', rightResize.defaultSize ?? '420px')}
          restorationKey={rightResize.layoutKey}
          defaultSize={rightResize.defaultSize ?? '420px'}
          minSize={rightResize.minSize ?? '300px'}
          maxSize={expandRight ? '100%' : rightResize.maxSize ?? '65%'}
          groupResizeBehavior="preserve-pixel-size"
          collapsedSize={retainedRight?.desktopCollapsedSize}
          collapsedChildren={retainedRight?.desktopCollapsedContent}
          className={`min-w-0 ${retainedRight?.desktopClassName ?? ''}`}
        >
          {retainedRight?.content ?? null}
        </CollapsibleResizablePanel>
      </PanelMotionGroup>
    ) : null

    if (leftResize && rightResize && retainedLeft) {
      surface = (
        <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="both">
          <AdaptiveResizablePanes key={leftResize.layoutKey} left={retainedLeft} right={retainedRight} sizing={{ left: leftResize, right: rightResize, leftVisible, rightVisible, rightExpanded: expandRight }}>
            {mainContentSlot}
          </AdaptiveResizablePanes>
        </div>
      )
    } else if (leftResize && retainedLeft) {
      const mainAndRight = rightResizeSurface ?? (
        <div className={`grid h-full min-h-0 min-w-0 ${defaultDesktopGridClassName(false, Boolean(desktopRight))}`}>
          {mainContentSlot}
          {desktopRight ? <AdaptiveDesktopPane pane={desktopRight} /> : null}
        </div>
      )
      surface = (
        <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="left">
          <PanelMotionGroup
            id={leftResize.layoutKey}
            orientation="horizontal"
            resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
            defaultLayout={leftVisible ? leftPanelLayout.defaultLayout : undefined}
            onLayoutChanged={(layout) => { if (leftVisible) leftPanelLayout.persistUserLayout(layout) }}
            className="h-full min-h-0 min-w-0 flex-1"
          >
            <CollapsibleResizablePanel
              id="left"
              visible={leftVisible}
              side="left"
              initialExpandSize={resolvePanelInitialSize(leftPanelLayout.defaultLayout, 'left', leftResize.defaultSize ?? '288px')}
              restorationKey={leftResize.layoutKey}
              defaultSize={leftResize.defaultSize ?? '288px'}
              minSize={leftResize.minSize ?? '200px'}
              maxSize={leftResize.maxSize ?? '40%'}
              groupResizeBehavior="preserve-pixel-size"
              collapsedSize={retainedLeft.desktopCollapsedSize}
              collapsedChildren={retainedLeft.desktopCollapsedContent}
              className={`min-w-0 ${retainedLeft.desktopClassName ?? ''}`}
            >
              {retainedLeft.content}
            </CollapsibleResizablePanel>
            <CollapsiblePanelSeparator visible={leftVisible} aria-label={leftResize.label} className={RESIZE_SEP_CLASS} {...leftPanelLayout.resizeHandleIntentProps} />
            <Panel id="main" minSize={leftResize.mainMinSize ?? '320px'} className="min-w-0">{mainAndRight}</Panel>
          </PanelMotionGroup>
        </div>
      )
    } else if (rightResizeSurface) {
      surface = (
        <div className={`flex h-full min-h-0 min-w-0 ${className}`} data-nova-adaptive-resizable="right">
          {desktopLeft ? <AdaptiveDesktopPane pane={desktopLeft} /> : null}
          {rightResizeSurface}
        </div>
      )
    } else {
      const gridClassName = desktopGridClassName || defaultDesktopGridClassName(Boolean(desktopLeft), Boolean(desktopRight))
      surface = (
        <div className={`grid h-full min-h-0 ${className} ${gridClassName}`}>
          {desktopLeft ? <AdaptiveDesktopPane pane={desktopLeft} /> : null}
          {mainContentSlot}
          {desktopRight ? <AdaptiveDesktopPane pane={desktopRight} /> : null}
        </div>
      )
    }
  }

  const renderedSurface = collapseWidth === null ? surface : (
    <div ref={containerRef} data-nova-adaptive-container="true" className="h-full min-h-0 min-w-0 w-full">{surface}</div>
  )
  const hostedSurface = desktopOverlay !== undefined ? (
    <div data-nova-adaptive-overlay-host="true" className="relative h-full min-h-0 min-w-0">
      {renderedSurface}
      {isMobile ? null : desktopOverlay}
    </div>
  ) : renderedSurface

  return <>{hostedSurface}{mainContentPortal}</>
}

function AdaptiveDesktopPane({ pane }: { pane: AdaptiveSurfacePane }) {
  const visible = pane.desktopVisible !== false
  if (pane.desktopSize) {
    return (
      <InlineCollapsiblePane visible={visible} side={pane.side} size={pane.desktopSize} collapsedSize={pane.desktopCollapsedSize} collapsedChildren={pane.desktopCollapsedContent} className={pane.desktopClassName}>
        {pane.content}
      </InlineCollapsiblePane>
    )
  }
  return <div className={pane.desktopClassName} hidden={!visible} aria-hidden={!visible} inert={!visible}>{pane.content}</div>
}

function AdaptiveMobileMainSlot({ controls, controlsRef, children }: { controls: MobilePaneControls; controlsRef: { current: MobilePaneControls }; children: ReactNode }) {
  useLayoutEffect(() => { controlsRef.current = controls }, [controls, controlsRef])
  return children
}

function normalizeCollapseWidth(value: number | undefined) {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : null
}

function useWidthCollapse(collapseWidth: number | null) {
  const containerRef = useRef<HTMLDivElement>(null)
  const [widthCollapsed, setWidthCollapsed] = useState(false)

  useLayoutEffect(() => {
    if (collapseWidth === null) { setWidthCollapsed(false); return }
    const container = containerRef.current
    if (!container) return
    const update = (width: number) => {
      if (!Number.isFinite(width) || width <= 0) return
      setWidthCollapsed((current) => { const next = width < collapseWidth; return current === next ? current : next })
    }
    update(container.getBoundingClientRect().width)
    if (typeof ResizeObserver === 'undefined') return
    let frame = 0
    const observer = new ResizeObserver((entries) => {
      const entry = entries.find((item) => item.target === container)
      if (entry) { cancelAnimationFrame(frame); frame = requestAnimationFrame(() => update(entry.contentRect.width)) }
    })
    observer.observe(container)
    return () => { observer.disconnect(); cancelAnimationFrame(frame) }
  }, [collapseWidth])

  return { containerRef, widthCollapsed }
}

function defaultDesktopGridClassName(hasLeft: boolean, hasRight: boolean) {
  if (hasLeft && hasRight) return 'grid-cols-[18rem_minmax(0,1fr)_minmax(320px,28rem)]'
  if (hasLeft) return 'grid-cols-[18rem_minmax(0,1fr)]'
  if (hasRight) return 'grid-cols-[minmax(0,1fr)_minmax(320px,28rem)]'
  return 'grid-cols-[minmax(0,1fr)]'
}

import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useGroupRef, type Layout } from 'react-resizable-panels'
import type { AdaptiveSurfacePane } from './adaptive-surface'
import { panelSizeInPixels, resolveAdaptivePanelLayout, type AdaptivePanelSizing } from './adaptive-panel-layout'
import { CollapsiblePanelSeparator, PanelMotionGroup, PanelMotionPanel } from './panel-motion'
import { usePersistedPanelLayout } from './use-persisted-panel-layout'

const SEP_CLASS = 'nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none'

/** One horizontal group owns all three panes; no nested ResizeObserver can fight its toggle. */
export function AdaptiveResizablePanes({ left, right, sizing, children }: {
  left: AdaptiveSurfacePane
  right: AdaptiveSurfacePane | null
  sizing: AdaptivePanelSizing
  children: ReactNode
}) {
  const groupRef = useGroupRef()
  const elementRef = useRef<HTMLDivElement>(null)
  const applyingLayout = useRef(false)
  const [width, setWidth] = useState(0)
  const [leftPixels, setLeftPixels] = useState<number | null>(null)
  const previousWidth = useRef(0)
  const leftLayout = usePersistedPanelLayout({ storageKey: sizing.left.layoutKey, panelIds: ['left', 'main'] })
  const rightLayout = usePersistedPanelLayout({ storageKey: sizing.right.layoutKey, panelIds: ['main', 'right'] })
  const preferredRight = useRef<{ key: string; ratio: number | null }>({ key: sizing.right.layoutKey, ratio: null })
  if (preferredRight.current.key !== sizing.right.layoutKey) preferredRight.current = { key: sizing.right.layoutKey, ratio: null }

  const initialLeftPixels = (w: number) =>
    leftLayout.defaultLayout?.left ? (w * leftLayout.defaultLayout.left) / 100 : panelSizeInPixels(sizing.left.defaultSize ?? '288px', w)

  const resolve = (w: number, navPx = leftPixels ?? initialLeftPixels(w)) => {
    if (w <= 0) return null
    const contentW = w - (sizing.leftVisible ? navPx : 0)
    preferredRight.current.ratio ??= rightLayout.defaultLayout?.right
      ? rightLayout.defaultLayout.right / 100
      : panelSizeInPixels(sizing.right.defaultSize ?? '420px', contentW) / contentW
    return resolveAdaptivePanelLayout(sizing, w, navPx, preferredRight.current.ratio)
  }

  const applyLayout = (navPx?: number) => {
    if (applyingLayout.current || !groupRef.current) return
    const element = elementRef.current
    const measuredW = element?.clientWidth ?? 0
    const target = resolve(measuredW, navPx)
    if (!target) return
    if (measuredW !== previousWidth.current) element?.setAttribute('data-nova-panel-motion-suspended', 'true')
    applyingLayout.current = true
    try { groupRef.current.setLayout(target.layout) } finally { applyingLayout.current = false }
  }

  const onLayoutChange = (layout: Layout) => {
    if (applyingLayout.current) return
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
    const element = elementRef.current
    if (!element) return
    const measure = () => {
      if (element.clientWidth > 0) {
        setWidth(element.clientWidth)
        setLeftPixels((current) => current ?? initialLeftPixels(element.clientWidth))
      }
    }
    measure()
    let frame = 0
    const observer = new ResizeObserver(() => { cancelAnimationFrame(frame); frame = requestAnimationFrame(measure) })
    observer.observe(element)
    return () => { observer.disconnect(); cancelAnimationFrame(frame) }
  }, [])

  useLayoutEffect(() => {
    const element = elementRef.current
    if (!element || width <= 0) return
    const passiveResize = previousWidth.current !== width
    if (passiveResize) element.setAttribute('data-nova-panel-motion-suspended', 'true')
    applyLayout()
    if (passiveResize) {
      element.getBoundingClientRect()
      element.removeAttribute('data-nova-panel-motion-suspended')
    }
    previousWidth.current = width
  })

  const resolved = resolve(width)
  const minimum = resolved?.minimum ?? { left: 0, main: 0, right: 0 }
  const maximum = resolved?.maximum ?? { left: '100%', main: '100%', right: '100%' }
  return (
    <PanelMotionGroup
      id={sizing.left.layoutKey}
      data-nova-content-layout-key={sizing.right.layoutKey}
      elementRef={elementRef}
      groupRef={groupRef}
      orientation="horizontal"
      resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
      onLayoutChange={onLayoutChange}
      className="h-full min-h-0 min-w-0 flex-1"
    >
      <PanelMotionPanel id="left" visible={sizing.leftVisible} side="left" minSize={minimum.left} maxSize={maximum.left} disabled={!sizing.leftVisible} className={`min-w-0 ${left.desktopClassName ?? ''}`}>
        {left.content}
      </PanelMotionPanel>
      <CollapsiblePanelSeparator visible={sizing.leftVisible} aria-label={sizing.left.label} className={SEP_CLASS} {...leftLayout.resizeHandleIntentProps} />
      <PanelMotionPanel id="main" visible={!sizing.rightExpanded} side="left" minSize={minimum.main} maxSize={maximum.main} disabled={sizing.rightExpanded} className="min-w-0">
        {children}
      </PanelMotionPanel>
      <CollapsiblePanelSeparator visible={sizing.rightVisible && !sizing.rightExpanded} aria-label={sizing.right.label} className={SEP_CLASS} {...rightLayout.resizeHandleIntentProps} />
      <PanelMotionPanel id="right" visible={sizing.rightVisible} side="right" minSize={minimum.right} maxSize={maximum.right} disabled={!sizing.rightVisible} className={`min-w-0 ${right?.desktopClassName ?? ''}`}>
        {right?.content}
      </PanelMotionPanel>
    </PanelMotionGroup>
  )
}

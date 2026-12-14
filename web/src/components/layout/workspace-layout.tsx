import { useLayoutEffect, useRef, type KeyboardEventHandler, type PointerEventHandler, type ReactNode } from 'react'
import { Panel, useGroupRef, usePanelRef, type Layout } from 'react-resizable-panels'
import { useTranslation } from 'react-i18next'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from './panel-motion'
import { readPersistedPanelLayout, usePersistedPanelLayout } from './use-persisted-panel-layout'

const DEFAULT_SIDEBAR_WIDTH_PX = 240
const COMFORTABLE_SIDEBAR_WIDTH_PX = 224
const MIN_SIDEBAR_WIDTH_PX = 180
const MAX_STORED_SIDEBAR_WIDTH_PX = 8192
const SIDEBAR_WIDTH_STORAGE_KEY = 'nova.layout.workspaceSidebarWidth:v1'
const MIN_PINNED_AGENT_WIDTH_PX = 528

interface WorkspaceLayoutProps {
  appSidebar: ReactNode
  sidebar?: ReactNode
  main: ReactNode
  rightPanel?: ReactNode
  sidebarVisible?: boolean
  rightPanelVisible?: boolean
  rightPanelRailVisible?: boolean
  centerFocus?: boolean
  /** Route-level layout identity; changes bypass panel motion while explicit pane toggles animate. */
  routeLayoutKey?: string | number
}

/** Composes the resizable workbench regions without owning feature behavior. */
export function WorkspaceLayout({
  appSidebar,
  sidebar,
  main,
  rightPanel,
  sidebarVisible = true,
  rightPanelVisible = true,
  rightPanelRailVisible = false,
  centerFocus = false,
  routeLayoutKey,
}: WorkspaceLayoutProps) {
  const { t } = useTranslation()
  const horizontalGroupRef = useGroupRef()
  const sidebarPanelRef = usePanelRef()
  const rightPanelRef = usePanelRef()
  const rightPanelElementRef = useRef<HTMLDivElement | null>(null)
  const storedSidebarWidthRef = useRef<number | null | undefined>(undefined)
  if (storedSidebarWidthRef.current === undefined) storedSidebarWidthRef.current = readStoredWorkspaceSidebarWidth()
  const sidebarWidthInitializedRef = useRef(false)
  const retainedRightPanelRef = useRef<ReactNode>(null)
  if (rightPanel != null) retainedRightPanelRef.current = rightPanel
  const rightPanelOpen = rightPanel != null && rightPanelVisible

  const motionSnapshot = { routeLayoutKey, sidebarVisible, rightPanelOpen, rightPanelRailVisible, centerFocus }
  const prevSnapshotRef = useRef(motionSnapshot)
  const motionSuspendedRef = useRef(false)
  const prev = prevSnapshotRef.current
  if (routeLayoutKey !== undefined && prev.routeLayoutKey !== routeLayoutKey) {
    motionSuspendedRef.current = true
  } else if (
    prev.sidebarVisible !== sidebarVisible
    || prev.rightPanelOpen !== rightPanelOpen
    || prev.rightPanelRailVisible !== rightPanelRailVisible
    || prev.centerFocus !== centerFocus
  ) {
    motionSuspendedRef.current = false
  }
  prevSnapshotRef.current = motionSnapshot

  const lastNormalLayoutRef = useRef<Layout | null>(readPersistedPanelLayout('nova-workspace-horizontal', ['sidebar', 'center', 'right']) ?? null)
  const lastRightPanelPixelsRef = useRef<number | null>(null)
  const centerWidthReadyRef = useRef(false)
  const prevEmphasisRef = useRef<'normal' | 'center'>('normal')
  const layoutEmphasis = centerFocus ? 'center' : 'normal'
  const layoutEmphasisRef = useRef(layoutEmphasis)
  layoutEmphasisRef.current = layoutEmphasis
  const rightPanelWidthBeforePinRef = useRef<number | null>(null)
  const wasSessionRailVisibleRef = useRef(false)
  const horizontalPanelLayout = usePersistedPanelLayout({
    storageKey: 'nova-workspace-horizontal',
    panelIds: sidebar ? ['sidebar', 'center', 'right'] : ['center', 'right'],
  })

  useLayoutEffect(() => {
    if (!sidebar || !sidebarVisible || sidebarWidthInitializedRef.current) return
    const panel = sidebarPanelRef.current
    if (!panel) return
    const currentWidth = panel.getSize().inPixels
    const targetWidth = resolveInitialWorkspaceSidebarWidth(storedSidebarWidthRef.current ?? null, currentWidth)
    if (Math.abs(currentWidth - targetWidth) > 1) panel.resize(`${targetWidth}px`)
    if (storedSidebarWidthRef.current === null) {
      persistWorkspaceSidebarWidth(targetWidth)
      storedSidebarWidthRef.current = targetWidth
    }
    sidebarWidthInitializedRef.current = true
  }, [sidebar, sidebarPanelRef, sidebarVisible])

  useLayoutEffect(() => {
    if (!rightPanelOpen || layoutEmphasis !== 'normal' || prevEmphasisRef.current !== 'normal') return
    const width = rightPanelElementRef.current?.getBoundingClientRect().width ?? 0
    if (width > 0) lastRightPanelPixelsRef.current = width
  }, [layoutEmphasis, rightPanelOpen])

  useLayoutEffect(() => {
    if (!rightPanelOpen) { wasSessionRailVisibleRef.current = false; return }
    if (layoutEmphasis !== 'normal' || wasSessionRailVisibleRef.current === rightPanelRailVisible) return
    wasSessionRailVisibleRef.current = rightPanelRailVisible
    const panel = rightPanelRef.current
    if (!panel) return
    if (rightPanelRailVisible) {
      const currentWidth = panel.getSize().inPixels
      if (currentWidth > 0 && currentWidth < MIN_PINNED_AGENT_WIDTH_PX) {
        rightPanelWidthBeforePinRef.current ??= currentWidth
        panel.resize(`${MIN_PINNED_AGENT_WIDTH_PX}px`)
      }
      return
    }
    const restoreWidth = rightPanelWidthBeforePinRef.current
    rightPanelWidthBeforePinRef.current = null
    if (restoreWidth !== null) panel.resize(`${restoreWidth}px`)
  }, [layoutEmphasis, rightPanelOpen, rightPanelRailVisible, rightPanelRef])

  useLayoutEffect(() => {
    if (!rightPanelOpen) { centerWidthReadyRef.current = false; prevEmphasisRef.current = 'normal'; return }
    const syncRightWidth = () => {
      const retainedPixels = lastRightPanelPixelsRef.current
      const transitionChanged = prevEmphasisRef.current !== layoutEmphasis
      prevEmphasisRef.current = layoutEmphasis
      centerWidthReadyRef.current = layoutEmphasis === 'center'
      if (transitionChanged && retainedPixels !== null) rightPanelRef.current?.resize(retainedPixels)
    }
    syncRightWidth()
    const frame = window.requestAnimationFrame(syncRightWidth)
    return () => window.cancelAnimationFrame(frame)
  }, [layoutEmphasis, rightPanelOpen, rightPanelRef])

  const resizeHandleProps = horizontalPanelLayout.resizeHandleIntentProps
  return (
    <div data-nova-app-shell="true" className="flex h-dvh w-screen overflow-hidden bg-[var(--nova-bg-deep)]">
      {appSidebar}
      <div data-nova-workspace-frame="true" className="nova-workspace-frame my-2 mr-2 flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        <PanelMotionGroup
          id="nova-workspace-horizontal"
          motionSuspended={motionSuspendedRef.current}
          data-nova-layout-emphasis={layoutEmphasis}
          groupRef={horizontalGroupRef}
          defaultLayout={horizontalPanelLayout.defaultLayout}
          onLayoutChanged={(layout) => {
            if (layoutEmphasis !== 'normal' || (sidebar && !sidebarVisible)) return
            let normalLayout = layout
            if (!rightPanelOpen) {
              const retainedRight = lastNormalLayoutRef.current?.right ?? (typeof layout.right === 'number' && layout.right > 0 ? layout.right : undefined)
              if (typeof retainedRight !== 'number') return
              const sidebarSize = typeof layout.sidebar === 'number' ? layout.sidebar : 0
              normalLayout = { ...layout, center: Math.max(100 - sidebarSize - retainedRight, 0), right: retainedRight }
            }
            if (horizontalPanelLayout.persistUserLayout(normalLayout)) lastNormalLayoutRef.current = normalLayout
          }}
          orientation="horizontal"
          resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
          className="min-h-0 min-w-0 flex-1"
        >
          {sidebar ? (
            <>
              <CollapsibleResizablePanel
                id="sidebar"
                panelRef={sidebarPanelRef}
                visible={sidebarVisible}
                side="left"
                initialExpandSize={`${storedSidebarWidthRef.current ?? DEFAULT_SIDEBAR_WIDTH_PX}px`}
                defaultSize={`${DEFAULT_SIDEBAR_WIDTH_PX}px`}
                minSize={`${MIN_SIDEBAR_WIDTH_PX}px`}
                maxSize="36%"
                groupResizeBehavior="preserve-pixel-size"
                className="min-w-[180px]"
                data-nova-collapsible-panel="sidebar"
                data-nova-leading-pane={sidebarVisible}
                onResize={(size) => {
                  if (!horizontalPanelLayout.isUserResizeActive() || !Number.isFinite(size.inPixels) || size.inPixels <= 0) return
                  persistWorkspaceSidebarWidth(size.inPixels)
                  storedSidebarWidthRef.current = size.inPixels
                }}
              >
                {sidebar}
              </CollapsibleResizablePanel>
              <VerticalResizeHandle visible={sidebarVisible} label={t('layout.resize.sidebar')} {...resizeHandleProps} />
            </>
          ) : null}
          <Panel id="center" minSize="30%" className="min-h-0 min-w-0" data-nova-leading-pane={!sidebar || !sidebarVisible}>
            {main}
          </Panel>
          <VerticalResizeHandle visible={rightPanelOpen} label={t('layout.resize.right')} {...resizeHandleProps} />
          <CollapsibleResizablePanel
            id="right"
            panelRef={rightPanelRef}
            elementRef={rightPanelElementRef}
            visible={rightPanelOpen}
            side="right"
            defaultSize="34%"
            minSize="360px"
            maxSize="55%"
            groupResizeBehavior="preserve-pixel-size"
            className="min-w-[360px]"
            data-nova-right-panel="default"
            data-nova-resize-behavior="preserve-pixel-size"
            onResize={(size) => {
              if (horizontalPanelLayout.isUserResizeActive() && rightPanelRailVisible) rightPanelWidthBeforePinRef.current = null
              const emphasis = layoutEmphasisRef.current
              if (((emphasis === 'normal' && prevEmphasisRef.current === 'normal') || (emphasis === 'center' && centerWidthReadyRef.current)) && size.inPixels > 0) {
                lastRightPanelPixelsRef.current = size.inPixels
              }
            }}
          >
            {retainedRightPanelRef.current}
          </CollapsibleResizablePanel>
        </PanelMotionGroup>
      </div>
    </div>
  )
}

function VerticalResizeHandle({ label, visible = true, onPointerDownCapture, onKeyDownCapture }: {
  label: string
  visible?: boolean
  onPointerDownCapture?: PointerEventHandler<HTMLElement>
  onKeyDownCapture?: KeyboardEventHandler<HTMLElement>
}) {
  return (
    <CollapsiblePanelSeparator
      visible={visible}
      aria-label={label}
      className="nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none"
      onPointerDownCapture={onPointerDownCapture}
      onKeyDownCapture={onKeyDownCapture}
    />
  )
}

export function resolveInitialWorkspaceSidebarWidth(storedWidth: number | null, currentWidth: number): number {
  if (storedWidth !== null) return storedWidth
  return currentWidth >= COMFORTABLE_SIDEBAR_WIDTH_PX ? currentWidth : DEFAULT_SIDEBAR_WIDTH_PX
}

function readStoredWorkspaceSidebarWidth(): number | null {
  if (typeof window === 'undefined') return null
  try {
    const raw = window.localStorage.getItem(SIDEBAR_WIDTH_STORAGE_KEY)
    const width = raw === null ? NaN : Number(raw)
    return Number.isFinite(width) && width >= MIN_SIDEBAR_WIDTH_PX && width <= MAX_STORED_SIDEBAR_WIDTH_PX ? width : null
  } catch (error) {
    console.warn('[workspace-layout] Unable to restore the Writing sidebar width', { error })
    return null
  }
}

function persistWorkspaceSidebarWidth(width: number) {
  if (typeof window === 'undefined' || !Number.isFinite(width) || width <= 0) return
  try {
    window.localStorage.setItem(SIDEBAR_WIDTH_STORAGE_KEY, String(Math.round(width)))
  } catch (error) {
    console.warn('[workspace-layout] Unable to persist the Writing sidebar width', { error })
  }
}

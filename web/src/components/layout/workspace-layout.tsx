import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Panel, useGroupRef, usePanelRef, type Layout } from 'react-resizable-panels'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from './panel-motion'
import { readPersistedPanelLayout, usePersistedPanelLayout } from './use-persisted-panel-layout'

const DEFAULT_SIDEBAR_PX = 240
const COMFORTABLE_SIDEBAR_PX = 224
const MIN_SIDEBAR_PX = 180
const MAX_SIDEBAR_PX = 8192
const SIDEBAR_WIDTH_KEY = 'nova.layout.workspaceSidebarWidth:v1'
const MIN_PINNED_AGENT_PX = 528

export function resolveInitialWorkspaceSidebarWidth(storedWidth: number | null, currentWidth: number): number {
  return storedWidth ?? (currentWidth >= COMFORTABLE_SIDEBAR_PX ? currentWidth : DEFAULT_SIDEBAR_PX)
}

function readStoredSidebarWidth(): number | null {
  if (typeof window === 'undefined') return null
  try {
    const raw = window.localStorage.getItem(SIDEBAR_WIDTH_KEY)
    const width = raw === null ? NaN : Number(raw)
    return Number.isFinite(width) && width >= MIN_SIDEBAR_PX && width <= MAX_SIDEBAR_PX ? width : null
  } catch (error) {
    console.warn('[workspace-layout] Unable to restore the Writing sidebar width', { error })
    return null
  }
}

let pendingSidebarWidth: number | null = null
let sidebarPersistTimer: number | null = null

function flushSidebarWidth() {
  if (sidebarPersistTimer !== null) { window.clearTimeout(sidebarPersistTimer); sidebarPersistTimer = null }
  if (pendingSidebarWidth === null || typeof window === 'undefined') return
  const width = pendingSidebarWidth
  pendingSidebarWidth = null
  try { window.localStorage.setItem(SIDEBAR_WIDTH_KEY, String(Math.round(width))) }
  catch (error) { console.warn('[workspace-layout] Unable to persist the Writing sidebar width', { error }) }
}

if (typeof window !== 'undefined') window.addEventListener('pagehide', flushSidebarWidth)

function persistSidebarWidth(width: number, immediate = false) {
  if (typeof window === 'undefined' || !Number.isFinite(width) || width <= 0) return
  pendingSidebarWidth = width
  if (immediate) { flushSidebarWidth(); return }
  if (sidebarPersistTimer !== null) window.clearTimeout(sidebarPersistTimer)
  sidebarPersistTimer = window.setTimeout(flushSidebarWidth, 200)
}

/** Composes the resizable workbench regions without owning feature behavior. */
export function WorkspaceLayout({ appSidebar, sidebar, main, rightPanel, sidebarVisible = true, rightPanelVisible = true, rightPanelRailVisible = false, centerFocus = false, routeLayoutKey }: {
  appSidebar: ReactNode; sidebar?: ReactNode; main: ReactNode; rightPanel?: ReactNode
  sidebarVisible?: boolean; rightPanelVisible?: boolean; rightPanelRailVisible?: boolean; centerFocus?: boolean; routeLayoutKey?: string | number
}) {
  const { t } = useTranslation()
  const groupRef = useGroupRef()
  const sidebarRef = usePanelRef()
  const rightRef = usePanelRef()
  const rightElRef = useRef<HTMLDivElement | null>(null)
  const rightPanelOpen = rightPanel != null && rightPanelVisible
  const layoutEmphasis = centerFocus ? 'center' : 'normal'

  const refs = useRef({
    storedSidebar: undefined as number | null | undefined,
    sidebarInit: false,
    retainedRight: null as ReactNode,
    motionSuspended: false,
    prevSnap: { routeLayoutKey, sidebarVisible, rightPanelOpen, rightPanelRailVisible, centerFocus },
    lastNormalLayout: readPersistedPanelLayout('nova-workspace-horizontal', ['sidebar', 'center', 'right']) ?? null as Layout | null,
    lastRightPx: null as number | null,
    centerWidthReady: false,
    prevEmphasis: 'normal' as 'normal' | 'center',
    layoutEmphasis,
    rightBeforePin: null as number | null,
    wasRailVisible: false,
  }).current

  if (refs.storedSidebar === undefined) refs.storedSidebar = readStoredSidebarWidth()
  if (rightPanel != null) refs.retainedRight = rightPanel
  refs.layoutEmphasis = layoutEmphasis
  if (routeLayoutKey !== undefined && refs.prevSnap.routeLayoutKey !== routeLayoutKey) {
    refs.motionSuspended = true
  } else if (refs.prevSnap.sidebarVisible !== sidebarVisible || refs.prevSnap.rightPanelOpen !== rightPanelOpen || refs.prevSnap.rightPanelRailVisible !== rightPanelRailVisible || refs.prevSnap.centerFocus !== centerFocus) {
    refs.motionSuspended = false
  }
  refs.prevSnap = { routeLayoutKey, sidebarVisible, rightPanelOpen, rightPanelRailVisible, centerFocus }

  const layoutState = usePersistedPanelLayout({ storageKey: 'nova-workspace-horizontal', panelIds: sidebar ? ['sidebar', 'center', 'right'] : ['center', 'right'] })

  useLayoutEffect(() => {
    if (!sidebar || !sidebarVisible || refs.sidebarInit || !sidebarRef.current) return
    const cur = sidebarRef.current.getSize().inPixels
    const target = resolveInitialWorkspaceSidebarWidth(refs.storedSidebar ?? null, cur)
    if (Math.abs(cur - target) > 1) sidebarRef.current.resize(`${target}px`)
    if (refs.storedSidebar === null) { persistSidebarWidth(target, true); refs.storedSidebar = target }
    refs.sidebarInit = true
  }, [refs, sidebar, sidebarRef, sidebarVisible])

  useLayoutEffect(() => {
    if (!rightPanelOpen || layoutEmphasis !== 'normal' || refs.prevEmphasis !== 'normal') return
    const w = rightElRef.current?.getBoundingClientRect().width ?? 0
    if (w > 0) refs.lastRightPx = w
  }, [layoutEmphasis, refs, rightPanelOpen])

  useLayoutEffect(() => {
    if (!rightPanelOpen) { refs.wasRailVisible = false; return }
    if (layoutEmphasis !== 'normal' || refs.wasRailVisible === rightPanelRailVisible || !rightRef.current) return
    refs.wasRailVisible = rightPanelRailVisible
    if (rightPanelRailVisible) {
      const cur = rightRef.current.getSize().inPixels
      if (cur > 0 && cur < MIN_PINNED_AGENT_PX) { refs.rightBeforePin ??= cur; rightRef.current.resize(`${MIN_PINNED_AGENT_PX}px`) }
    } else if (refs.rightBeforePin !== null) {
      const restore = refs.rightBeforePin; refs.rightBeforePin = null
      rightRef.current.resize(`${restore}px`)
    }
  }, [layoutEmphasis, refs, rightPanelOpen, rightPanelRailVisible, rightRef])

  useLayoutEffect(() => {
    if (!rightPanelOpen) { refs.centerWidthReady = false; refs.prevEmphasis = 'normal'; return }
    const sync = () => {
      const changed = refs.prevEmphasis !== layoutEmphasis
      refs.prevEmphasis = layoutEmphasis
      refs.centerWidthReady = layoutEmphasis === 'center'
      if (changed && refs.lastRightPx !== null) rightRef.current?.resize(refs.lastRightPx)
    }
    sync()
    const frame = window.requestAnimationFrame(sync)
    return () => window.cancelAnimationFrame(frame)
  }, [layoutEmphasis, refs, rightPanelOpen, rightRef])

  return (
    <div data-nova-app-shell="true" className="flex h-dvh w-screen overflow-hidden bg-[var(--nova-bg-deep)]">
      {appSidebar}
      <div data-nova-workspace-frame="true" className="nova-workspace-frame my-2 mr-2 flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        <PanelMotionGroup
          id="nova-workspace-horizontal"
          motionSuspended={refs.motionSuspended}
          data-nova-layout-emphasis={layoutEmphasis}
          groupRef={groupRef}
          defaultLayout={layoutState.defaultLayout}
          onLayoutChanged={(layout) => {
            if (layoutEmphasis !== 'normal' || (sidebar && !sidebarVisible)) return
            let normal = layout
            if (!rightPanelOpen) {
              const retainedRight = refs.lastNormalLayout?.right ?? (typeof layout.right === 'number' && layout.right > 0 ? layout.right : undefined)
              if (typeof retainedRight !== 'number') return
              const sidebarSize = typeof layout.sidebar === 'number' ? layout.sidebar : 0
              normal = { ...layout, center: Math.max(100 - sidebarSize - retainedRight, 0), right: retainedRight }
            }
            if (layoutState.persistUserLayout(normal)) refs.lastNormalLayout = normal
          }}
          orientation="horizontal"
          resizeTargetMinimumSize={{ coarse: 16, fine: 1 }}
          className="min-h-0 min-w-0 flex-1"
        >
          {sidebar && (
            <>
              <CollapsibleResizablePanel id="sidebar" panelRef={sidebarRef} visible={sidebarVisible} side="left"
                initialExpandSize={`${refs.storedSidebar ?? DEFAULT_SIDEBAR_PX}px`} defaultSize={`${DEFAULT_SIDEBAR_PX}px`} minSize={`${MIN_SIDEBAR_PX}px`} maxSize="36%"
                groupResizeBehavior="preserve-pixel-size" className="min-w-[180px]" data-nova-collapsible-panel="sidebar" data-nova-leading-pane={sidebarVisible}
                onResize={(size) => {
                  if (!layoutState.isUserResizeActive() || !Number.isFinite(size.inPixels) || size.inPixels <= 0) return
                  persistSidebarWidth(size.inPixels); refs.storedSidebar = size.inPixels
                }}>{sidebar}</CollapsibleResizablePanel>
              <CollapsiblePanelSeparator visible={sidebarVisible} aria-label={t('layout.resize.sidebar')} {...layoutState.resizeHandleIntentProps} />
            </>
          )}
          <Panel id="center" minSize="30%" className="min-h-0 min-w-0" data-nova-leading-pane={!sidebar || !sidebarVisible}>{main}</Panel>
          <CollapsiblePanelSeparator visible={rightPanelOpen} aria-label={t('layout.resize.right')} {...layoutState.resizeHandleIntentProps} />
          <CollapsibleResizablePanel id="right" panelRef={rightRef} elementRef={rightElRef} visible={rightPanelOpen} side="right"
            defaultSize="34%" minSize="360px" maxSize="55%" groupResizeBehavior="preserve-pixel-size" className="min-w-[360px]"
            data-nova-right-panel="default" data-nova-resize-behavior="preserve-pixel-size"
            onResize={(size) => {
              if (layoutState.isUserResizeActive() && rightPanelRailVisible) refs.rightBeforePin = null
              const emphasis = refs.layoutEmphasis
              if (((emphasis === 'normal' && refs.prevEmphasis === 'normal') || (emphasis === 'center' && refs.centerWidthReady)) && size.inPixels > 0) refs.lastRightPx = size.inPixels
            }}>{refs.retainedRight}</CollapsibleResizablePanel>
        </PanelMotionGroup>
      </div>
    </div>
  )
}

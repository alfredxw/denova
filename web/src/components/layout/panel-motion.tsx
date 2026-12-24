import { useCallback, useEffect, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from 'react'
import { Group, Panel, Separator, usePanelRef, type GroupProps, type PanelImperativeHandle, type PanelProps, type SeparatorProps } from 'react-resizable-panels'
import { cn } from '@/lib/utils'

type PanelSide = 'left' | 'right'

export const VERTICAL_RESIZE_SEPARATOR_CLASS = 'nova-resize-handle nova-resize-divider nova-resize-divider-vertical relative z-30 -mx-1 w-2 shrink-0 touch-none cursor-col-resize select-none'

function paneMotionAttrs(mode: 'resizable' | 'inline', visible: boolean, side: PanelSide, hasCollapsed: boolean) {
  return {
    'data-nova-panel-motion': mode,
    'data-nova-panel-side': side,
    'data-state': visible ? 'open' : 'closed',
    'data-nova-panel-has-collapsed-content': hasCollapsed ? 'true' : undefined,
    'aria-hidden': !visible && !hasCollapsed,
    inert: !visible && !hasCollapsed,
  }
}

export function PanelMotionGroup({ motionSuspended = false, onPointerDownCapture, ...groupProps }: GroupProps & { motionSuspended?: boolean }) {
  const activeGroupRef = useRef<HTMLDivElement | null>(null)
  const cleanupRef = useRef<(() => void) | null>(null)

  const clearResizeState = useCallback(() => {
    activeGroupRef.current?.removeAttribute('data-nova-panel-resizing')
    activeGroupRef.current = null
    cleanupRef.current?.(); cleanupRef.current = null
  }, [])

  const handlePointerDownCapture = useCallback<NonNullable<GroupProps['onPointerDownCapture']>>((event) => {
    onPointerDownCapture?.(event)
    if (!(event.target instanceof Element)) return
    const sep = event.target.closest<HTMLElement>('[data-separator]')
    if (!sep || sep.parentElement !== event.currentTarget || sep.ariaDisabled === 'true') return
    clearResizeState()
    activeGroupRef.current = event.currentTarget
    event.currentTarget.setAttribute('data-nova-panel-resizing', 'true')
    const finish = () => queueMicrotask(clearResizeState)
    const entries: Array<[string, EventListener, boolean]> = [['pointerup', finish, true], ['pointercancel', finish, true], ['blur', clearResizeState, false]]
    entries.forEach(([type, fn, cap]) => window.addEventListener(type, fn, cap))
    cleanupRef.current = () => entries.forEach(([type, fn, cap]) => window.removeEventListener(type, fn, cap))
  }, [clearResizeState, onPointerDownCapture])

  useEffect(() => clearResizeState, [clearResizeState])

  return <Group {...groupProps} disableCursor data-nova-panel-motion-group="true" data-nova-panel-motion-suspended={motionSuspended ? 'true' : undefined} onPointerDownCapture={handlePointerDownCapture} />
}

interface CollapsibleResizablePanelProps extends Omit<PanelProps, 'children' | 'collapsedSize' | 'collapsible' | 'disabled' | 'panelRef'> {
  visible: boolean; side: PanelSide; children: ReactNode; initialExpandSize?: number | string
  restorationKey?: string; collapsedSize?: string; collapsedChildren?: ReactNode
  panelRef?: RefObject<PanelImperativeHandle | null>; contentClassName?: string
}

export function CollapsibleResizablePanel({ visible, side, children, initialExpandSize, restorationKey, collapsedSize = '0px', collapsedChildren, panelRef: externalRef, className, contentClassName, onResize, ...panelProps }: CollapsibleResizablePanelProps) {
  const internalRef = usePanelRef()
  const panelRef = externalRef ?? internalRef
  const [programmaticCollapse, setProgrammaticCollapse] = useState(!visible)
  const stateRef = useRef({ hasBeenVisible: visible, lastVisibleSize: null as number | null, restorationKey })

  const handleResize = useCallback<NonNullable<PanelProps['onResize']>>((size, id, prev) => {
    onResize?.(size, id, prev)
    if (visible && Number.isFinite(size.inPixels) && size.inPixels > 0) stateRef.current.lastVisibleSize = size.inPixels
  }, [onResize, visible])

  useEffect(() => {
    const panel = panelRef.current
    if (!panel) return
    const st = stateRef.current
    if (st.restorationKey !== restorationKey) {
      st.restorationKey = restorationKey; st.hasBeenVisible = false; st.lastVisibleSize = null
      if (visible && !programmaticCollapse) {
        if (initialExpandSize != null) panel.resize(initialExpandSize)
        st.hasBeenVisible = true
        return
      }
    }
    if (visible) {
      if (!programmaticCollapse) { st.hasBeenVisible = true; return }
      const restore = st.hasBeenVisible ? st.lastVisibleSize : initialExpandSize
      panel.expand()
      if (restore != null) panel.resize(restore)
      st.hasBeenVisible = true
      setProgrammaticCollapse(false)
    } else if (!programmaticCollapse) setProgrammaticCollapse(true)
    else panel.collapse()
  }, [initialExpandSize, panelRef, programmaticCollapse, restorationKey, visible])

  return (
    <PanelMotionPanel {...panelProps} visible={visible} side={side} collapsedChildren={collapsedChildren} contentClassName={contentClassName} className={className}
      defaultSize={visible ? panelProps.defaultSize : collapsedSize} panelRef={panelRef} onResize={handleResize}
      collapsedSize={collapsedSize} collapsible={!visible || programmaticCollapse} disabled={!visible}>{children}</PanelMotionPanel>
  )
}

function PanelMotionBody({ visible, side, children, collapsedChildren, collapsedStyle, contentClassName, contentStyle }: {
  visible: boolean; side: PanelSide; children: ReactNode; collapsedChildren?: ReactNode; collapsedStyle?: CSSProperties; contentClassName?: string; contentStyle?: CSSProperties
}) {
  return (
    <>
      <div data-nova-panel-motion-clip="true" className="h-full min-h-0 overflow-hidden">
        <div data-nova-panel-motion-content="true" data-nova-panel-side={side} data-state={visible ? 'open' : 'closed'} aria-hidden={!visible} className={cn('h-full min-h-0', contentClassName)} style={contentStyle}>{children}</div>
      </div>
      {collapsedChildren != null && (
        <div data-nova-panel-motion-collapsed-content="true" data-nova-panel-side={side} data-state={visible ? 'open' : 'closed'} aria-hidden={visible} className={cn('absolute inset-y-0 min-h-0', side === 'left' ? 'left-0' : 'right-0')} style={collapsedStyle}>{collapsedChildren}</div>
      )}
    </>
  )
}

export function PanelMotionPanel({ visible, side, children, collapsedSize = '0px', collapsedChildren, className, contentClassName, ...panelProps }: PanelProps & Pick<CollapsibleResizablePanelProps, 'visible' | 'side' | 'collapsedChildren' | 'contentClassName'>) {
  const hasCollapsed = collapsedChildren != null
  const minWidth = typeof panelProps.minSize === 'number' ? `${panelProps.minSize}px` : panelProps.minSize
  return (
    <Panel {...panelProps} {...paneMotionAttrs('resizable', visible, side, hasCollapsed)} collapsedSize={collapsedSize} data-nova-drag-collapse="disabled" className={cn('relative min-h-0', hasCollapsed ? 'overflow-visible' : 'overflow-hidden', className)}>
      <PanelMotionBody visible={visible} side={side} collapsedChildren={collapsedChildren} collapsedStyle={{ width: collapsedSize, minWidth: collapsedSize }} contentClassName={contentClassName} contentStyle={{ minWidth }}>{children}</PanelMotionBody>
    </Panel>
  )
}

export function CollapsiblePanelSeparator({ visible, className = VERTICAL_RESIZE_SEPARATOR_CLASS, ...props }: SeparatorProps & { visible: boolean }) {
  return <Separator {...props} disabled={!visible} aria-hidden={!visible} inert={!visible} data-nova-panel-motion-separator="true" data-state={visible ? 'open' : 'closed'} className={className} />
}

export function InlineCollapsiblePane({ visible, side, size, children, collapsedSize = '0px', collapsedChildren, className }: {
  visible: boolean; side: PanelSide; size: string; children: ReactNode; collapsedSize?: string; collapsedChildren?: ReactNode; className?: string
}) {
  const hasCollapsed = collapsedChildren != null
  return (
    <div {...paneMotionAttrs('inline', visible, side, hasCollapsed)} className={cn('relative min-h-0 min-w-0 shrink-0', hasCollapsed ? 'overflow-visible' : 'overflow-hidden', className)}
      style={{ '--nova-inline-panel-size': size, '--nova-inline-panel-collapsed-size': collapsedSize } as CSSProperties}>
      <PanelMotionBody visible={visible} side={side} collapsedChildren={collapsedChildren}>{children}</PanelMotionBody>
    </div>
  )
}

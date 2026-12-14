import { useCallback, useEffect, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from 'react'
import {
  Group,
  Panel,
  Separator,
  usePanelRef,
  type GroupProps,
  type PanelImperativeHandle,
  type PanelProps,
  type SeparatorProps,
} from 'react-resizable-panels'
import { cn } from '@/lib/utils'

type PanelSide = 'left' | 'right'

interface PanelMotionGroupProps extends GroupProps {
  /** Keeps programmatic layout updates immediate until the owner enables motion again. */
  motionSuspended?: boolean
}

/**
 * A panel group whose resize state is explicit rather than derived with CSS `:has()`.
 * Capturing resize state at the interaction boundary avoids whole-group style invalidation during scrolls.
 */
export function PanelMotionGroup({ motionSuspended = false, onPointerDownCapture, ...groupProps }: PanelMotionGroupProps) {
  const activeGroupRef = useRef<HTMLDivElement | null>(null)
  const pointerCleanupRef = useRef<(() => void) | null>(null)
  const clearResizeState = useCallback(() => {
    activeGroupRef.current?.removeAttribute('data-nova-panel-resizing')
    activeGroupRef.current = null
    pointerCleanupRef.current?.()
    pointerCleanupRef.current = null
  }, [])

  const handlePointerDownCapture = useCallback<NonNullable<GroupProps['onPointerDownCapture']>>((event) => {
    onPointerDownCapture?.(event)
    if (!(event.target instanceof Element)) return
    const separator = event.target.closest<HTMLElement>('[data-separator]')
    if (!separator || separator.parentElement !== event.currentTarget || separator.ariaDisabled === 'true') return

    clearResizeState()
    activeGroupRef.current = event.currentTarget
    event.currentTarget.setAttribute('data-nova-panel-resizing', 'true')
    const finishResize = () => queueMicrotask(clearResizeState)
    window.addEventListener('pointerup', finishResize, true)
    window.addEventListener('pointercancel', finishResize, true)
    window.addEventListener('blur', clearResizeState)
    pointerCleanupRef.current = () => {
      window.removeEventListener('pointerup', finishResize, true)
      window.removeEventListener('pointercancel', finishResize, true)
      window.removeEventListener('blur', clearResizeState)
    }
  }, [clearResizeState, onPointerDownCapture])

  useEffect(() => clearResizeState, [clearResizeState])

  return (
    <Group
      {...groupProps}
      disableCursor
      data-nova-panel-motion-group="true"
      data-nova-panel-motion-suspended={motionSuspended ? 'true' : undefined}
      onPointerDownCapture={handlePointerDownCapture}
    />
  )
}

interface CollapsibleResizablePanelProps extends Omit<PanelProps, 'children' | 'collapsedSize' | 'collapsible' | 'disabled' | 'panelRef'> {
  visible: boolean
  side: PanelSide
  children: ReactNode
  initialExpandSize?: number | string
  restorationKey?: string
  collapsedSize?: string
  collapsedChildren?: ReactNode
  panelRef?: RefObject<PanelImperativeHandle | null>
  contentClassName?: string
}

/** A resizable panel that stays mounted while its flex share animates to or from its compact size. */
export function CollapsibleResizablePanel({
  visible,
  side,
  children,
  initialExpandSize,
  restorationKey,
  collapsedSize = '0px',
  collapsedChildren,
  panelRef: externalPanelRef,
  className,
  contentClassName,
  onResize,
  ...panelProps
}: CollapsibleResizablePanelProps) {
  const internalPanelRef = usePanelRef()
  const panelRef = externalPanelRef ?? internalPanelRef
  const [programmaticCollapseEnabled, setProgrammaticCollapseEnabled] = useState(!visible)
  const hasBeenVisibleRef = useRef(visible)
  const lastVisibleSizeRef = useRef<number | null>(null)
  const restorationKeyRef = useRef(restorationKey)

  const handleResize = useCallback<NonNullable<PanelProps['onResize']>>((size, id, previousSize) => {
    onResize?.(size, id, previousSize)
    if (visible && Number.isFinite(size.inPixels) && size.inPixels > 0) lastVisibleSizeRef.current = size.inPixels
  }, [onResize, visible])

  useEffect(() => {
    const panel = panelRef.current
    if (!panel) return
    if (restorationKeyRef.current !== restorationKey) {
      restorationKeyRef.current = restorationKey
      hasBeenVisibleRef.current = false
      lastVisibleSizeRef.current = null
      if (visible && !programmaticCollapseEnabled) {
        if (initialExpandSize !== null && initialExpandSize !== undefined) panel.resize(initialExpandSize)
        hasBeenVisibleRef.current = true
        return
      }
    }
    if (visible) {
      if (!programmaticCollapseEnabled) { hasBeenVisibleRef.current = true; return }
      const firstOpen = !hasBeenVisibleRef.current
      panel.expand()
      const restoreSize = firstOpen ? initialExpandSize : lastVisibleSizeRef.current
      if (restoreSize !== null && restoreSize !== undefined) panel.resize(restoreSize)
      hasBeenVisibleRef.current = true
      setProgrammaticCollapseEnabled(false)
    } else if (!programmaticCollapseEnabled) {
      setProgrammaticCollapseEnabled(true)
    } else {
      panel.collapse()
    }
  }, [initialExpandSize, panelRef, programmaticCollapseEnabled, restorationKey, visible])

  return (
    <PanelMotionPanel
      {...panelProps}
      visible={visible}
      side={side}
      collapsedChildren={collapsedChildren}
      contentClassName={contentClassName}
      className={className}
      defaultSize={visible ? panelProps.defaultSize : collapsedSize}
      panelRef={panelRef}
      onResize={handleResize}
      collapsedSize={collapsedSize}
      collapsible={!visible || programmaticCollapseEnabled}
      disabled={!visible}
    >
      {children}
    </PanelMotionPanel>
  )
}

function PanelMotionBody({
  visible,
  side,
  children,
  collapsedChildren,
  collapsedStyle,
  contentClassName,
  contentStyle,
}: {
  visible: boolean
  side: PanelSide
  children: ReactNode
  collapsedChildren?: ReactNode
  collapsedStyle?: CSSProperties
  contentClassName?: string
  contentStyle?: CSSProperties
}) {
  return (
    <>
      <div data-nova-panel-motion-clip="true" className="h-full min-h-0 overflow-hidden">
        <div
          data-nova-panel-motion-content="true"
          data-nova-panel-side={side}
          data-state={visible ? 'open' : 'closed'}
          aria-hidden={!visible}
          className={cn('h-full min-h-0', contentClassName)}
          style={contentStyle}
        >
          {children}
        </div>
      </div>
      {collapsedChildren != null ? (
        <div
          data-nova-panel-motion-collapsed-content="true"
          data-nova-panel-side={side}
          data-state={visible ? 'open' : 'closed'}
          aria-hidden={visible}
          className={cn('absolute inset-y-0 min-h-0', side === 'left' ? 'left-0' : 'right-0')}
          style={collapsedStyle}
        >
          {collapsedChildren}
        </div>
      ) : null}
    </>
  )
}

/** Presentation only: the containing Group owns all sizing and visibility constraints. */
export function PanelMotionPanel({
  visible, side, children, collapsedSize = '0px', collapsedChildren, className, contentClassName, ...panelProps
}: PanelProps & Pick<CollapsibleResizablePanelProps, 'visible' | 'side' | 'collapsedChildren' | 'contentClassName'>) {
  const hasCollapsedContent = collapsedChildren != null
  const stableContentMinWidth = typeof panelProps.minSize === 'number' ? `${panelProps.minSize}px` : panelProps.minSize
  return (
    <Panel
      {...panelProps}
      collapsedSize={collapsedSize}
      aria-hidden={!visible && !hasCollapsedContent}
      inert={!visible && !hasCollapsedContent}
      data-nova-panel-motion="resizable"
      data-nova-panel-side={side}
      data-state={visible ? 'open' : 'closed'}
      data-nova-drag-collapse="disabled"
      data-nova-panel-has-collapsed-content={hasCollapsedContent ? 'true' : undefined}
      className={cn('relative min-h-0', hasCollapsedContent ? 'overflow-visible' : 'overflow-hidden', className)}
    >
      <PanelMotionBody
        visible={visible}
        side={side}
        collapsedChildren={collapsedChildren}
        collapsedStyle={{ width: collapsedSize, minWidth: collapsedSize }}
        contentClassName={contentClassName}
        contentStyle={{ minWidth: stableContentMinWidth }}
      >
        {children}
      </PanelMotionBody>
    </Panel>
  )
}

/** A resize target that contracts with its adjacent animated panel. */
export function CollapsiblePanelSeparator({ visible, className, ...separatorProps }: SeparatorProps & { visible: boolean }) {
  return (
    <Separator
      {...separatorProps}
      disabled={!visible}
      aria-hidden={!visible}
      inert={!visible}
      data-nova-panel-motion-separator="true"
      data-state={visible ? 'open' : 'closed'}
      className={className}
    />
  )
}

/** Fixed-size inline pane for flex/grid layouts that need the same motion as resizable panels. */
export function InlineCollapsiblePane({
  visible,
  side,
  size,
  children,
  collapsedSize = '0px',
  collapsedChildren,
  className,
}: {
  visible: boolean
  side: PanelSide
  size: string
  children: ReactNode
  collapsedSize?: string
  collapsedChildren?: ReactNode
  className?: string
}) {
  const hasCollapsedContent = collapsedChildren != null
  return (
    <div
      data-nova-panel-motion="inline"
      data-nova-panel-side={side}
      data-state={visible ? 'open' : 'closed'}
      data-nova-panel-has-collapsed-content={hasCollapsedContent ? 'true' : undefined}
      aria-hidden={!visible && !hasCollapsedContent}
      inert={!visible && !hasCollapsedContent}
      className={cn('relative min-h-0 min-w-0 shrink-0', hasCollapsedContent ? 'overflow-visible' : 'overflow-hidden', className)}
      style={{ '--nova-inline-panel-size': size, '--nova-inline-panel-collapsed-size': collapsedSize } as CSSProperties}
    >
      <PanelMotionBody visible={visible} side={side} collapsedChildren={collapsedChildren}>
        {children}
      </PanelMotionBody>
    </div>
  )
}

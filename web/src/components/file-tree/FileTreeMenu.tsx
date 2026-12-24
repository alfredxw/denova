import type { ContextMenuAnchorRect } from '@pierre/trees'
import { useEffect, useLayoutEffect, useRef, type ComponentProps, type KeyboardEvent, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { cn } from '@/lib/utils'
import './FileTreeMenu.css'

const VIEWPORT_INSET = 8
const ANCHOR_GAP = 4

function placeAxis(preferred: number, fallback: number, size: number, viewportSize: number) {
  const max = Math.max(VIEWPORT_INSET, viewportSize - size - VIEWPORT_INSET)
  const candidate = preferred + size <= viewportSize - VIEWPORT_INSET || fallback < VIEWPORT_INSET ? preferred : fallback
  return Math.round(Math.min(Math.max(candidate, VIEWPORT_INSET), max))
}

function moveMenuFocus(event: KeyboardEvent<HTMLDivElement>) {
  if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
  const items = [...event.currentTarget.querySelectorAll<HTMLElement>('[role="menuitem"]:not(:disabled)')]
  if (!items.length) return
  event.preventDefault()
  const cur = items.indexOf(document.activeElement as HTMLElement)
  const next = event.key === 'Home' ? 0
    : event.key === 'End' ? items.length - 1
    : event.key === 'ArrowDown' ? (cur + 1) % items.length
    : (cur <= 0 ? items.length : cur) - 1
  items[next]?.focus()
}

/** Accessible menu portaled out of Pierre's slot so it never changes tree sizing. */
export function FileTreeMenu({ children, anchorRect }: { children: ReactNode; anchorRect: ContextMenuAnchorRect }) {
  const ref = useRef<HTMLDivElement | null>(null)

  useLayoutEffect(() => {
    const menu = ref.current
    if (!menu) return
    const position = () => {
      const { width, height } = menu.getBoundingClientRect()
      menu.style.left = `${placeAxis(anchorRect.right + ANCHOR_GAP, anchorRect.left - width - ANCHOR_GAP, width, window.innerWidth)}px`
      menu.style.top = `${placeAxis(anchorRect.bottom + ANCHOR_GAP, anchorRect.top - height - ANCHOR_GAP, height, window.innerHeight)}px`
      menu.style.visibility = 'visible'
    }
    position()
    window.addEventListener('resize', position)
    return () => window.removeEventListener('resize', position)
  }, [anchorRect])

  useEffect(() => { ref.current?.focus() }, [])

  return createPortal(
    <div ref={ref} role="menu" tabIndex={-1} data-file-tree-context-menu-root="true" className="nova-file-tree-menu nova-file-tree-menu-surface" onKeyDown={moveMenuFocus}>
      {children}
    </div>,
    document.body,
  )
}

export function FileTreeMenuItem({ className, variant = 'default', ...props }: ComponentProps<'button'> & { variant?: 'default' | 'destructive' }) {
  return <button type="button" role="menuitem" data-variant={variant} className={cn('nova-file-tree-menu-item', className)} {...props} />
}

export function FileTreeMenuSeparator() {
  return <div role="separator" className="nova-file-tree-menu-separator" />
}

export function FileTreeMenuShortcut({ children }: { children: ReactNode }) {
  return <span aria-hidden="true" className="nova-file-tree-menu-shortcut">{children}</span>
}

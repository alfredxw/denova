import { useLayoutEffect } from 'react'

/** The compact shell owns keyboard resizing, including its portalled sheets. */
export function useMobileViewport() {
  useLayoutEffect(() => {
    const root = document.documentElement
    const viewport = window.visualViewport
    let frame = 0
    const update = () => {
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(() => {
        if (viewport && viewport.scale !== 1) return
        const height = viewport?.height ?? window.innerHeight
        const keyboardOpen = Boolean(document.activeElement?.matches('input, textarea, [contenteditable="true"]') && window.innerHeight - height > 120)
        if (keyboardOpen) root.style.setProperty('--nova-mobile-height', `${height}px`)
        else root.style.removeProperty('--nova-mobile-height')
        root.style.setProperty('--nova-mobile-top', keyboardOpen ? `${viewport?.offsetTop ?? 0}px` : '0px')
        root.dataset.novaKeyboardOpen = String(keyboardOpen)
      })
    }
    const listeners: Array<[EventTarget | null | undefined, string]> = [
      [viewport, 'resize'], [viewport, 'scroll'], [window, 'resize'], [window, 'pageshow'],
      [document, 'visibilitychange'], [document, 'focusin'], [document, 'focusout'],
    ]
    update()
    for (const [target, event] of listeners) target?.addEventListener(event, update)
    return () => {
      cancelAnimationFrame(frame)
      for (const [target, event] of listeners) target?.removeEventListener(event, update)
      root.style.removeProperty('--nova-mobile-height')
      root.style.removeProperty('--nova-mobile-top')
      delete root.dataset.novaKeyboardOpen
    }
  }, [])
}

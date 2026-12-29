import { useLayoutEffect, useRef, useState, type ComponentProps } from 'react'
import { cn } from '@/lib/utils'

export interface ImageFocus { x: number; y: number }

// Center the source point where possible; clamp at image edges to avoid gaps.
export function coverPosition(width: number, height: number, imageWidth: number, imageHeight: number, focus: ImageFocus = { x: 0.5, y: 0.5 }): string {
  if (!width || !height || !imageWidth || !imageHeight) return '50% 50%'
  const scale = Math.max(width / imageWidth, height / imageHeight)
  const position = (viewport: number, image: number, point: number) => {
    const overflow = image * scale - viewport
    return overflow > 0 ? Math.max(0, Math.min(1, (point * image * scale - viewport / 2) / overflow)) * 100 : 50
  }
  return `${position(width, imageWidth, focus.x)}% ${position(height, imageHeight, focus.y)}%`
}

const resizeListeners = new WeakMap<Element, () => void>()
let sharedResizeObserver: ResizeObserver | null = null

function observeElementResize(el: Element, callback: () => void): () => void {
  if (typeof ResizeObserver === 'undefined') return () => {}
  if (!sharedResizeObserver) {
    sharedResizeObserver = new ResizeObserver((entries) => {
      for (const entry of entries) resizeListeners.get(entry.target)?.()
    })
  }
  resizeListeners.set(el, callback)
  sharedResizeObserver.observe(el)
  return () => {
    if (resizeListeners.get(el) === callback) resizeListeners.delete(el)
    sharedResizeObserver?.unobserve(el)
  }
}

/** Responsive cover rendering with an optional focal point in source-image coordinates. */
export function CoverImage({ focus, className, style, onLoad, decoding = 'async', ...props }: ComponentProps<'img'> & { focus?: ImageFocus }) {
  const ref = useRef<HTMLImageElement>(null)
  const hasCustomFocus = Boolean(focus && (focus.x !== 0.5 || focus.y !== 0.5))
  const [position, setPosition] = useState('50% 50%')
  const [loadedSrc, setLoadedSrc] = useState<string | undefined>(undefined)
  const measure = () => {
    if (!hasCustomFocus) { setPosition((cur) => (cur === '50% 50%' ? cur : '50% 50%')); return }
    const image = ref.current
    if (image) {
      const next = coverPosition(image.clientWidth, image.clientHeight, image.naturalWidth, image.naturalHeight, focus)
      setPosition((cur) => (cur === next ? cur : next))
    }
  }
  useLayoutEffect(() => {
    const image = ref.current
    if (image && image.complete && image.naturalWidth > 0 && props.src) setLoadedSrc(props.src)
    measure()
    if (!hasCustomFocus || !image) return
    return observeElementResize(image, measure)
  }, [hasCustomFocus, focus?.x, focus?.y, props.src])
  const revealed = !props.src || loadedSrc === props.src || decoding === 'sync'
  return (
    <img
      {...props}
      ref={ref}
      decoding={decoding}
      className={cn(
        'object-cover object-center',
        decoding !== 'sync' && 'transition-opacity duration-150 motion-reduce:transition-none',
        !revealed && 'opacity-0',
        className,
      )}
      style={{ ...style, objectPosition: position }}
      onLoad={event => {
        if (props.src) setLoadedSrc(props.src)
        measure()
        onLoad?.(event)
      }}
    />
  )
}

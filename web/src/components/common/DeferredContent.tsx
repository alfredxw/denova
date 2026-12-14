import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react'

const pending = new Map<Element, () => void>()
let observer: IntersectionObserver | undefined

/** Mounts offscreen content lazily on intersect or keyboard focus, then keeps it mounted. */
export function DeferredContent({ children, placeholder, style, className, eager = false }: {
  children: ReactNode
  placeholder: ReactNode
  style?: CSSProperties
  className?: string
  eager?: boolean
}) {
  const ref = useRef<HTMLDivElement>(null)
  const focusPending = useRef(false)
  const [mounted, setMounted] = useState(eager)

  useLayoutEffect(() => {
    if (eager) setMounted(true)
    if (mounted && focusPending.current) {
      focusPending.current = false
      ref.current?.querySelector<HTMLElement>('button, [tabindex="0"]')?.focus({ preventScroll: true })
    }
  }, [eager, mounted])

  useEffect(() => {
    const el = ref.current
    if (mounted || !el) return
    if (!('IntersectionObserver' in window)) { setMounted(true); return }
    observer ??= new IntersectionObserver((entries, obs) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue
        pending.get(entry.target)?.()
        pending.delete(entry.target)
        obs.unobserve(entry.target)
      }
    }, { rootMargin: '400px' })
    const obs = observer
    pending.set(el, () => setMounted(true))
    obs.observe(el)
    return () => {
      pending.delete(el)
      obs.unobserve(el)
      if (!pending.size && observer === obs) { obs.disconnect(); observer = undefined }
    }
  }, [mounted])

  return (
    <div ref={ref} className={className} style={style} onFocusCapture={(e) => {
      if (!mounted && e.target.matches(':focus-visible')) { focusPending.current = true; setMounted(true) }
    }}>
      {mounted ? children : placeholder}
    </div>
  )
}

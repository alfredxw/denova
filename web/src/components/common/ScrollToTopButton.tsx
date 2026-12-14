import { ArrowUp } from 'lucide-react'
import { useReducedMotionConfig } from 'motion/react'
import { useEffect, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'

export function ScrollToTopButton({ scrollRef }: { scrollRef: RefObject<HTMLDivElement | null> }) {
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const update = () => setVisible(el.scrollTop > 320)
    update()
    el.addEventListener('scroll', update, { passive: true })
    return () => el.removeEventListener('scroll', update)
  }, [scrollRef])

  if (!visible) return null
  return (
    <Button type="button" variant="outline" size="icon" className="absolute bottom-4 right-4 z-20 rounded-full shadow-md"
      aria-label={t('common.backToTop')} title={t('common.backToTop')}
      onClick={() => scrollRef.current?.scrollTo({ top: 0, behavior: reducedMotion ? 'instant' : 'smooth' })}>
      <ArrowUp />
    </Button>
  )
}

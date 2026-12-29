import { useLayoutEffect, useRef, useState } from 'react'
import { ImageOff } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { CoverImage, type ImageFocus } from '@/components/cover-image'
import { cn } from '@/lib/utils'

/** A failed remote image keeps its material accessible instead of showing a broken icon. */
export function MaterialImage({ src, alt, className, focus }: { src: string; alt: string; className?: string; focus?: ImageFocus }) {
  const { t } = useTranslation()
  const [failed, setFailed] = useState(false)
  const [loadedSrc, setLoadedSrc] = useState<string | undefined>(undefined)
  const imgRef = useRef<HTMLImageElement>(null)
  useLayoutEffect(() => {
    const img = imgRef.current
    if (img && img.complete && img.naturalWidth > 0) setLoadedSrc(src)
  }, [src])
  if (failed) {
    return (
      <span role="img" aria-label={t('lore.materials.imageFailed')} className="flex min-h-24 w-full flex-col items-center justify-center gap-2 p-3 text-xs text-muted-foreground">
        <ImageOff className="size-5" />{t('lore.materials.imageFailed')}
      </span>
    )
  }
  const shared = { src, alt, loading: 'lazy' as const, decoding: 'async' as const, referrerPolicy: 'no-referrer' as const, onError: () => setFailed(true) }
  if (focus) return <CoverImage {...shared} className={className} focus={focus} />
  const revealed = loadedSrc === src
  return (
    <img
      {...shared}
      ref={imgRef}
      onLoad={() => setLoadedSrc(src)}
      className={cn('transition-opacity duration-150 motion-reduce:transition-none', !revealed && 'opacity-0', className)}
    />
  )
}

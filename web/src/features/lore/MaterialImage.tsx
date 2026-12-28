import { useState } from 'react'
import { ImageOff } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { CoverImage, type ImageFocus } from '@/components/cover-image'

/** A failed remote image keeps its material accessible instead of showing a broken icon. */
export function MaterialImage({ src, alt, className, focus }: { src: string; alt: string; className?: string; focus?: ImageFocus }) {
  const { t } = useTranslation()
  const [failed, setFailed] = useState(false)
  if (failed) {
    return (
      <span role="img" aria-label={t('lore.materials.imageFailed')} className="flex min-h-24 w-full flex-col items-center justify-center gap-2 p-3 text-xs text-muted-foreground">
        <ImageOff className="size-5" />{t('lore.materials.imageFailed')}
      </span>
    )
  }
  const shared = { src, alt, className, loading: 'lazy' as const, decoding: 'async' as const, referrerPolicy: 'no-referrer' as const, onError: () => setFailed(true) }
  return focus ? <CoverImage {...shared} focus={focus} /> : <img {...shared} />
}

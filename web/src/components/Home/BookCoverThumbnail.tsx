import { useEffect, useState } from 'react'
import { BookOpen } from 'lucide-react'
import { bookCoverURL, type BookRecord } from '@/lib/api'

export function BookCoverThumbnail({ book, version, previewURL, title, decorative = false, className, iconClassName }: {
  book?: Pick<BookRecord, 'name' | 'path'> | null
  version?: string
  previewURL?: string
  title?: string
  decorative?: boolean
  className?: string
  iconClassName?: string
}) {
  const [failed, setFailed] = useState(false)
  useEffect(() => { setFailed(false) }, [book?.path, version, previewURL])
  const src = previewURL || (book?.path && version ? bookCoverURL(book.path, version) : '')
  return (
    <div className={`relative flex min-w-0 items-center justify-center overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] ${className || ''}`} aria-hidden={decorative || undefined}>
      {src && !failed ? (
        <img loading="lazy" decoding="async" src={src} alt={decorative ? '' : (title || book?.name || book?.path || '')} className="absolute inset-0 h-full w-full object-cover" onError={() => setFailed(true)} />
      ) : (
        <BookOpen className={iconClassName || 'h-4 w-4 text-[var(--nova-text-muted)]'} />
      )}
    </div>
  )
}

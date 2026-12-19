import { useTranslation } from 'react-i18next'
import { ChevronDown } from 'lucide-react'

import { Button } from '@/components/ui/button'

interface NextChapterHintProps {
  nextChapterTitle: string
  onOpenNextChapter: () => void
  navigating?: boolean
}

/** In-flow end-of-chapter prompt with a manual fallback for the swipe gesture. */
export function NextChapterHint({
  nextChapterTitle,
  onOpenNextChapter,
  navigating = false,
}: NextChapterHintProps) {
  const { t } = useTranslation()
  return (
    <div
      data-testid="next-chapter-hint"
      className="mt-10 flex select-none flex-col items-center gap-3 border-t border-[var(--nova-border-soft)] px-2 pb-10 pt-6 text-center"
    >
      <ChevronDown className="h-4 w-4 text-[var(--nova-text-faint)]" aria-hidden="true" />
      <div className="flex flex-col items-center gap-1">
        <span className="text-xs text-[var(--nova-text-muted)]">{t('editor.nextChapter.swipeHint')}</span>
        <span className="text-sm font-medium text-[var(--nova-text)]">
          {t('editor.nextChapter.nextLabel', { title: nextChapterTitle })}
        </span>
      </div>
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={navigating}
        aria-busy={navigating || undefined}
        onClick={onOpenNextChapter}
      >
        {t('editor.nextChapter.open')}
      </Button>
    </div>
  )
}

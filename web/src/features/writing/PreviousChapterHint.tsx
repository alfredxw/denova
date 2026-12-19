import { useTranslation } from 'react-i18next'
import { ChevronUp } from 'lucide-react'

import { Button } from '@/components/ui/button'

interface PreviousChapterHintProps {
  previousChapterTitle: string
  onOpenPreviousChapter: () => void
  navigating?: boolean
}

/** In-flow start-of-chapter prompt with a manual fallback for the reverse swipe gesture. */
export function PreviousChapterHint({
  previousChapterTitle,
  onOpenPreviousChapter,
  navigating = false,
}: PreviousChapterHintProps) {
  const { t } = useTranslation()
  return (
    <div
      data-testid="previous-chapter-hint"
      className="mb-10 flex select-none flex-col items-center gap-3 border-b border-[var(--nova-border-soft)] px-2 pb-6 pt-10 text-center"
    >
      <ChevronUp className="h-4 w-4 text-[var(--nova-text-faint)]" aria-hidden="true" />
      <div className="flex flex-col items-center gap-1">
        <span className="text-xs text-[var(--nova-text-muted)]">{t('editor.previousChapter.swipeHint')}</span>
        <span className="text-sm font-medium text-[var(--nova-text)]">
          {t('editor.previousChapter.nextLabel', { title: previousChapterTitle })}
        </span>
      </div>
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={navigating}
        aria-busy={navigating || undefined}
        onClick={onOpenPreviousChapter}
      >
        {t('editor.previousChapter.open')}
      </Button>
    </div>
  )
}

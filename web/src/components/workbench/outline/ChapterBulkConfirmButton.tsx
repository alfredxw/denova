import { useState } from 'react'
import { CheckCircle2, Circle, Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ChapterSummary } from '@/lib/api'

interface ChapterBulkConfirmButtonProps {
  chapters: readonly ChapterSummary[]
  scope: 'volume' | 'book'
  onSetChaptersConfirmed: (paths: string[], confirmed: boolean) => void | Promise<void>
  className?: string
}

/** Aggregate confirmation control for a volume or the whole book. Empty chapters are skipped. */
export function ChapterBulkConfirmButton({
  chapters,
  scope,
  onSetChaptersConfirmed,
  className = '',
}: ChapterBulkConfirmButtonProps) {
  const { t } = useTranslation()
  const [saving, setSaving] = useState(false)
  const targets = chapters.filter(chapter => chapter.words > 0)
  if (targets.length === 0) return null
  const allConfirmed = targets.every(chapter => chapter.confirmed)
  const handleToggle = async () => {
    if (saving) return
    setSaving(true)
    try {
      await onSetChaptersConfirmed(targets.map(chapter => chapter.path), !allConfirmed)
    } catch (error) {
      console.error('Failed to update aggregate chapter confirmation state', error)
    } finally {
      setSaving(false)
    }
  }
  const Icon = saving ? Loader2 : allConfirmed ? CheckCircle2 : Circle
  const label = saving
    ? t('common.loading')
    : t(allConfirmed
      ? (scope === 'book' ? 'bookStructure.markBookDraft' : 'bookStructure.markVolumeDraft')
      : (scope === 'book' ? 'bookStructure.confirmBook' : 'bookStructure.confirmVolume'))
  return (
    <button
      type="button"
      data-chapter-bulk-confirm={scope}
      className={`inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-[var(--nova-radius)] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-ring)] disabled:cursor-not-allowed disabled:opacity-40 ${className}`}
      aria-label={label}
      title={label}
      aria-busy={saving}
      disabled={saving}
      onClick={() => { void handleToggle() }}
    >
      <Icon className={`h-3.5 w-3.5 ${saving ? 'animate-spin' : ''}`} />
    </button>
  )
}

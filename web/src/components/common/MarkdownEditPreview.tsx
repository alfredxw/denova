import { Eye, PencilLine } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ThemedMarkdownRenderer } from '@/components/common/MarkdownRenderer'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'

export function MarkdownViewToggle({ preview, onPreviewChange, previewDisabled = false, sourceLabel, className }: {
  preview: boolean
  onPreviewChange: (preview: boolean) => void
  previewDisabled?: boolean
  sourceLabel?: string
  className?: string
}) {
  const { t } = useTranslation()
  return (
    <div className={cn('inline-flex shrink-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-0.5', className)}>
      <button type="button" onClick={() => onPreviewChange(true)} disabled={previewDisabled} aria-pressed={preview}
        className={cn('nova-nav-item inline-flex h-6 items-center gap-1 rounded px-2 text-[11px] disabled:cursor-not-allowed disabled:opacity-45', preview ? 'is-active' : 'text-[var(--nova-text-muted)]')}>
        <Eye className="h-3.5 w-3.5" />{t('common.preview')}
      </button>
      <button type="button" onClick={() => onPreviewChange(false)} aria-pressed={!preview}
        className={cn('nova-nav-item inline-flex h-6 items-center gap-1 rounded px-2 text-[11px]', !preview ? 'is-active' : 'text-[var(--nova-text-muted)]')}>
        <PencilLine className="h-3.5 w-3.5" />{sourceLabel ?? t('common.raw')}
      </button>
    </div>
  )
}

export function MarkdownEditPreview({ value, onChange, preview, readOnly = false, previewContent, renderEditor, className }: {
  value: string
  onChange: (value: string) => void
  preview: boolean
  readOnly?: boolean
  previewContent?: string
  renderEditor?: (props: { value: string; onChange: (value: string) => void; readOnly: boolean }) => ReactNode
  className?: string
}) {
  if (preview) {
    return (
      <div className={cn('min-h-0 flex-1 overflow-y-auto bg-[var(--nova-bg)] px-5 py-4', className)}>
        <ThemedMarkdownRenderer content={previewContent ?? value} className="max-w-4xl text-xs leading-5" />
      </div>
    )
  }
  if (renderEditor) return <>{renderEditor({ value, onChange, readOnly })}</>
  return (
    <Textarea autoResize={false} value={value} onChange={(e) => onChange(e.target.value)} readOnly={readOnly} spellCheck={false}
      className={cn('min-h-0 flex-1 resize-none rounded-none border-0 bg-[var(--nova-bg)] px-5 py-4 font-mono text-xs leading-5 text-[var(--nova-text)] shadow-none focus-visible:ring-0', className)} />
  )
}

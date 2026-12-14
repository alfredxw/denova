import { useEffect, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from '@/components/ui/alert-dialog'
import { Spinner } from '@/components/ui/spinner'

export function ConfirmDialog({ open, onOpenChange, title, description, confirmLabel, pendingLabel, tone = 'default', details, detailContent, onConfirm }: {
  open: boolean; onOpenChange: (open: boolean) => void; title: string; description: ReactNode; confirmLabel?: string; pendingLabel?: string
  tone?: 'default' | 'danger'; details?: string[]; detailContent?: ReactNode; onConfirm: () => boolean | void | Promise<boolean | void>
}) {
  const { t } = useTranslation()
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)
  useEffect(() => { if (open) setError('') }, [open])

  const handleConfirm = async () => {
    setSubmitting(true); setError('')
    try { if ((await onConfirm()) !== false) onOpenChange(false) }
    catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setSubmitting(false) }
  }

  return (
    <AlertDialog open={open} onOpenChange={(next) => { if (next || !submitting) onOpenChange(next) }}>
      <AlertDialogContent className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)]">
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription className="text-[var(--nova-text-muted)]">{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {details && details.length > 0 && (
          <div className="max-h-28 overflow-y-auto rounded border border-border bg-muted p-2 text-xs text-muted-foreground">
            {details.map((item, i) => <div key={`${i}:${item}`} className="truncate">{item}</div>)}
          </div>
        )}
        {detailContent}
        {error && <div role="alert" className="text-xs text-destructive">{error}</div>}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={submitting}>{t('common.cancel')}</AlertDialogCancel>
          <AlertDialogAction variant={tone === 'danger' ? 'destructive' : 'default'} disabled={submitting} aria-busy={submitting} onClick={(e) => { e.preventDefault(); void handleConfirm() }}>
            {submitting && <Spinner aria-hidden="true" />}
            {submitting && pendingLabel ? pendingLabel : (confirmLabel ?? t('common.confirm'))}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

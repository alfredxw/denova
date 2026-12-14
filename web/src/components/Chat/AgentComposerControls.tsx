import type { ReactNode } from 'react'
import { Play, Send, Square } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'

/** Operation-aware actions shared by writing and game composers. */
export function AgentComposerControls({
  generationActive, hasSendableContent, resumeAvailable = false, onStop, onSend, sendDisabled, disabled,
  abortPending = false, actionPending = false, activeControlsDisabled = false, stopDisabled, sendLabel, sendIcon,
}: {
  generationActive: boolean; hasSendableContent: boolean; resumeAvailable?: boolean; onStop?: () => void; onSend: () => void
  sendDisabled: boolean; disabled: boolean; abortPending?: boolean; actionPending?: boolean; activeControlsDisabled?: boolean
  stopDisabled?: boolean; sendLabel?: string; sendIcon?: ReactNode
}) {
  const { t } = useTranslation()
  const commandDisabled = disabled || activeControlsDisabled || abortPending || actionPending
  const showStop = generationActive && Boolean(onStop)
  const resuming = !generationActive && resumeAvailable && !hasSendableContent
  const actionLabel = resuming ? t('chat.input.resume') : (sendLabel || t('chat.input.send'))
  return (
    <div className="flex shrink-0 items-center gap-2" aria-busy={abortPending || actionPending || undefined}>
      {showStop && (
        <Button type="button" data-action="stop" onClick={onStop} disabled={disabled || (stopDisabled ?? activeControlsDisabled) || abortPending || actionPending} variant="destructive" size="icon-lg" className="nova-agent-composer-stop rounded-[10px]" aria-label={t('chat.input.stop')}>
          <Square data-icon="inline-start" className="fill-current" />
        </Button>
      )}
      {(!showStop || hasSendableContent) && (
        <Button type="button" data-action={resuming ? 'resume' : 'send'} onClick={onSend} disabled={commandDisabled || sendDisabled} variant="default" size="icon-lg" className="nova-agent-composer-submit rounded-[10px] bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_1px_0_rgba(255,255,255,0.12)] hover:bg-[var(--nova-hover)] disabled:bg-[var(--nova-active)]" aria-label={actionLabel} title={actionLabel}>
          {resuming ? <Play data-icon="inline-start" className="fill-current" /> : sendIcon || <Send data-icon="inline-start" />}
        </Button>
      )}
    </div>
  )
}

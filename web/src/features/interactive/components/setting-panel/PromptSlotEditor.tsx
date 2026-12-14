import type { ReactNode } from 'react'
import { FileText, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { isSaveShortcut } from '@/lib/keyboard'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { PresetEmptyState, PresetField as Field, presetIconActionClassName as iconActionClassName, presetInputClassName as inputClassName } from '../preset-config/PresetEditorChrome'

export interface PromptSlotItem<TTarget extends string> {
  id: string
  name: string
  target: TTarget
  enabled: boolean
  content: string
}

interface PromptSlotEditorProps<TTarget extends string> {
  slots: PromptSlotItem<TTarget>[]
  activeSlot: PromptSlotItem<TTarget> | null
  layoutClassName: string
  asideClassName: string
  ruleGridClassName: string
  summaryClassName: string
  rulesTitle: string
  emptyDescription: string
  targetLabel: (target: TTarget) => string
  targetSummary: (target: TTarget) => string
  targetDetail: (target: TTarget) => string
  renderTargetPicker: (slot: PromptSlotItem<TTarget>) => ReactNode
  onSelectSlot: (id: string) => void
  onAddSlot: () => void
  onDeleteSlot: () => void
  onToggleSlot: (id: string, enabled: boolean) => void
  onUpdateSlot: (id: string, patch: Partial<PromptSlotItem<TTarget>>) => void
  onSave: () => void
  contentLabel?: string
  contentLimit?: number
  contentPlaceholder?: string
  sectionClassName?: string
  textareaClassName?: string
}

/** Shared sidebar + rule editor layout used by both TellerEditor and ImagePresetEditor. */
export function PromptSlotEditor<TTarget extends string>({
  slots,
  activeSlot,
  layoutClassName,
  asideClassName,
  ruleGridClassName,
  summaryClassName,
  rulesTitle,
  emptyDescription,
  targetLabel,
  targetSummary,
  targetDetail,
  renderTargetPicker,
  onSelectSlot,
  onAddSlot,
  onDeleteSlot,
  onToggleSlot,
  onUpdateSlot,
  onSave,
  contentLabel,
  contentLimit,
  contentPlaceholder,
  sectionClassName = 'flex min-h-0 min-w-0 flex-col',
  textareaClassName = 'nova-field h-full min-h-[240px] resize-none font-mono text-sm leading-7 shadow-none',
}: PromptSlotEditorProps<TTarget>) {
  const { t } = useTranslation()

  return (
    <div className={layoutClassName}>
      <aside className={`${asideClassName} flex max-h-56 min-h-0 min-w-0 flex-col overflow-hidden border-b border-[var(--preset-line)] bg-[var(--preset-surface)]`}>
        <div className="flex h-11 items-center justify-between border-b border-[var(--nova-border)] px-3">
          <div className="text-xs font-medium text-[var(--nova-text-muted)]">{rulesTitle}</div>
          <Button className={iconActionClassName} variant="outline" size="icon" onClick={onAddSlot} aria-label={t('settingPanel.injectRules.new')}>
            <Plus data-icon="inline-start" />
          </Button>
        </div>
        <ScrollArea className="preset-rule-list-scroll min-h-0 flex-1">
          <div className="p-2">
            {slots.map((slot) => (
              <div
                key={slot.id}
                className={`mb-0.5 flex min-h-10 w-full min-w-0 items-center gap-2 overflow-hidden rounded-[9px] border px-2.5 py-1.5 text-xs transition ${
                  activeSlot?.id === slot.id
                    ? 'border-[var(--preset-line)] bg-[var(--nova-active)] text-[var(--nova-text)]'
                    : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
                }`}
              >
                <button type="button" onClick={() => onSelectSlot(slot.id)} className="flex min-w-0 flex-1 items-center gap-2 overflow-hidden text-left">
                  <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate font-medium">{slot.name}</span>
                    <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[11px] text-[var(--nova-text-faint)]">
                      <span className="min-w-0 flex-1 truncate">{targetLabel(slot.target)}</span>
                      <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${slot.enabled ? 'bg-[var(--nova-accent-green)]' : 'bg-[var(--nova-text-faint)]/35'}`} />
                      <span className="shrink-0">{slot.enabled ? t('settingPanel.enabled') : t('settingPanel.disabled')}</span>
                    </span>
                  </span>
                </button>
                <Switch
                  checked={slot.enabled}
                  onCheckedChange={(enabled) => onToggleSlot(slot.id, enabled)}
                  aria-label={slot.enabled ? t('settingPanel.switch.disableRule') : t('settingPanel.switch.enableRule')}
                />
              </div>
            ))}
          </div>
        </ScrollArea>
      </aside>

      {activeSlot ? (
        <section className={sectionClassName}>
          <div className="shrink-0 border-b border-[var(--preset-line)] bg-[var(--preset-surface)] p-3 sm:p-4">
            <div className={`${ruleGridClassName} grid min-w-0 gap-3`}>
              <Field label={t('settingPanel.field.ruleName')}>
                <Input className={inputClassName} value={activeSlot.name} onChange={(e) => onUpdateSlot(activeSlot.id, { name: e.target.value })} />
              </Field>
              {renderTargetPicker(activeSlot)}
              <div className="flex items-end justify-end">
                <Button className={iconActionClassName} variant="outline" size="icon" disabled={slots.length <= 1} onClick={onDeleteSlot} aria-label={t('settingPanel.injectRules.delete')}>
                  <Trash2 data-icon="inline-start" />
                </Button>
              </div>
              <div className={summaryClassName}>
                <div className="min-w-0 rounded-[12px] border border-[var(--preset-line)] bg-[var(--preset-raised)] px-3 py-2.5">
                  <div className="flex items-center gap-2 text-xs font-medium text-[var(--nova-text)]">
                    <span>{targetLabel(activeSlot.target)}</span>
                    <span className="h-1 w-1 rounded-full bg-[var(--nova-text-faint)]/50" />
                    <span className="text-[var(--nova-text-faint)]">{targetSummary(activeSlot.target)}</span>
                  </div>
                  <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-muted)]">{targetDetail(activeSlot.target)}</div>
                </div>
              </div>
            </div>
          </div>
          <div className="min-h-[280px] flex-1 p-3 sm:p-4">
            {contentLabel && contentLimit !== undefined && (
              <div className="mb-2 flex min-w-0 items-center justify-between gap-3">
                <span className="text-xs font-medium text-[var(--nova-text)]">{contentLabel}</span>
                <span className="shrink-0 font-mono text-[10px] text-[var(--nova-text-faint)]">{activeSlot.content.length}/{contentLimit}</span>
              </div>
            )}
            <Textarea
              autoResize={false}
              className={textareaClassName}
              value={activeSlot.content}
              maxLength={contentLimit}
              placeholder={contentPlaceholder}
              onChange={(e) => onUpdateSlot(activeSlot.id, { content: contentLimit ? e.target.value.slice(0, contentLimit) : e.target.value })}
              onKeyDown={(e) => {
                if (isSaveShortcut(e)) {
                  e.preventDefault()
                  e.stopPropagation()
                  onSave()
                }
              }}
            />
          </div>
        </section>
      ) : (
        <PresetEmptyState title={t('settingPanel.injectRules.emptyTitle')} description={emptyDescription} />
      )}
    </div>
  )
}

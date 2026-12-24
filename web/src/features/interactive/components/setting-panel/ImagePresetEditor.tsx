import { useEffect, useState, type ReactNode } from 'react'
import { FileText, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { isSaveShortcut } from '@/lib/keyboard'
import { toast } from '@/lib/toast'
import type { ImagePreset, ImagePresetSlot } from '../../types'
import {
  PresetEmptyState, PresetField as Field, presetIconActionClassName as iconActionClassName,
  presetInputClassName as inputClassName, PresetMetadataPanel, PresetSelect, presetStatusLabel,
} from '../preset-config/PresetEditorChrome'

// --- Shared PromptSlotEditor (used by TellerEditor & ImagePresetEditor) -----

export interface PromptSlotItem<TTarget extends string> { id: string; name: string; target: TTarget; enabled: boolean; content: string }

export function PromptSlotEditor<TTarget extends string>({
  slots, activeSlot, layoutClassName, asideClassName, ruleGridClassName, summaryClassName, rulesTitle, emptyDescription,
  targetLabel, targetSummary, targetDetail, renderTargetPicker, onSelectSlot, onAddSlot, onDeleteSlot, onToggleSlot, onUpdateSlot, onSave,
  contentLabel, contentLimit, contentPlaceholder,
  sectionClassName = 'flex min-h-0 min-w-0 flex-col',
  textareaClassName = 'nova-field h-full min-h-[240px] resize-none font-mono text-sm leading-7 shadow-none',
}: {
  slots: PromptSlotItem<TTarget>[]; activeSlot: PromptSlotItem<TTarget> | null
  layoutClassName: string; asideClassName: string; ruleGridClassName: string; summaryClassName: string
  rulesTitle: string; emptyDescription: string
  targetLabel: (target: TTarget) => string; targetSummary: (target: TTarget) => string; targetDetail: (target: TTarget) => string
  renderTargetPicker: (slot: PromptSlotItem<TTarget>) => ReactNode
  onSelectSlot: (id: string) => void; onAddSlot: () => void; onDeleteSlot: () => void
  onToggleSlot: (id: string, enabled: boolean) => void; onUpdateSlot: (id: string, patch: Partial<PromptSlotItem<TTarget>>) => void
  onSave: () => void; contentLabel?: string; contentLimit?: number; contentPlaceholder?: string; sectionClassName?: string; textareaClassName?: string
}) {
  const { t } = useTranslation()
  return (
    <div className={layoutClassName}>
      <aside className={`${asideClassName} flex max-h-56 min-h-0 min-w-0 flex-col overflow-hidden border-b border-[var(--preset-line)] bg-[var(--preset-surface)]`}>
        <div className="flex h-11 items-center justify-between border-b border-[var(--nova-border)] px-3">
          <div className="text-xs font-medium text-[var(--nova-text-muted)]">{rulesTitle}</div>
          <Button className={iconActionClassName} variant="outline" size="icon" onClick={onAddSlot} aria-label={t('settingPanel.injectRules.new')}><Plus data-icon="inline-start" /></Button>
        </div>
        <ScrollArea className="preset-rule-list-scroll min-h-0 flex-1">
          <div className="p-2">
            {slots.map((slot) => (
              <div key={slot.id} className={`mb-0.5 flex min-h-10 w-full min-w-0 items-center gap-2 overflow-hidden rounded-[9px] border px-2.5 py-1.5 text-xs transition ${activeSlot?.id === slot.id ? 'border-[var(--preset-line)] bg-[var(--nova-active)] text-[var(--nova-text)]' : 'border-transparent text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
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
                <Switch checked={slot.enabled} onCheckedChange={(enabled) => onToggleSlot(slot.id, enabled)} aria-label={slot.enabled ? t('settingPanel.switch.disableRule') : t('settingPanel.switch.enableRule')} />
              </div>
            ))}
          </div>
        </ScrollArea>
      </aside>
      {activeSlot ? (
        <section className={sectionClassName}>
          <div className="shrink-0 border-b border-[var(--preset-line)] bg-[var(--preset-surface)] p-3 sm:p-4">
            <div className={`${ruleGridClassName} grid min-w-0 gap-3`}>
              <Field label={t('settingPanel.field.ruleName')}><Input className={inputClassName} value={activeSlot.name} onChange={(e) => onUpdateSlot(activeSlot.id, { name: e.target.value })} /></Field>
              {renderTargetPicker(activeSlot)}
              <div className="flex items-end justify-end">
                <Button className={iconActionClassName} variant="outline" size="icon" disabled={slots.length <= 1} onClick={onDeleteSlot} aria-label={t('settingPanel.injectRules.delete')}><Trash2 data-icon="inline-start" /></Button>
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
              autoResize={false} className={textareaClassName} value={activeSlot.content} maxLength={contentLimit} placeholder={contentPlaceholder}
              onChange={(e) => onUpdateSlot(activeSlot.id, { content: contentLimit ? e.target.value.slice(0, contentLimit) : e.target.value })}
              onKeyDown={(e) => { if (isSaveShortcut(e)) { e.preventDefault(); e.stopPropagation(); onSave() } }}
            />
          </div>
        </section>
      ) : <PresetEmptyState title={t('settingPanel.injectRules.emptyTitle')} description={emptyDescription} />}
    </div>
  )
}

// --- ImagePresetEditor ------------------------------------------------------

const IMAGE_PRESET_PROMPT_LIMIT = 4000
const TARGETS = ['agent_system', 'tool_request'] as const
type ImagePresetTarget = ImagePresetSlot['target']
const hasUsableRuleContent = (slot: ImagePresetSlot) => slot.enabled && slot.content.trim() !== ''

export function ImagePresetEditor({ draft, setDraft, onSave }: { draft: ImagePreset | null; setDraft: (draft: ImagePreset | null) => void; onSave: () => void }) {
  const { t } = useTranslation()
  const [activeSlotId, setActiveSlotId] = useState('')
  const slots = draft ? normalizedImagePresetSlots(draft, t('settingPanel.imagePreset.target.tool_request')) : []
  const activeSlot = slots.find((s) => s.id === activeSlotId) || slots[0] || null
  const slotIDs = slots.map((s) => s.id).join('|')
  useEffect(() => { setActiveSlotId((cur) => (cur && slots.some((s) => s.id === cur) ? cur : slots[0]?.id || '')) }, [draft?.id, slotIDs])

  if (!draft) return <PresetEmptyState title={t('settingPanel.editor.noImagePresetSelected')} description={t('settingPanel.editor.noImagePresetSelectedDesc')} />

  const setSlots = (nextSlots: ImagePresetSlot[]) => {
    const prompt = nextSlots.filter((s) => s.enabled && s.target === 'tool_request' && s.content.trim()).map((s) => `## ${s.name}（${s.target}）\n\n${s.content.trim()}`).join('\n\n')
    setDraft({ ...draft, slots: nextSlots, prompt, version: 2 })
  }
  const updateSlotById = (slotId: string, patch: Partial<ImagePresetSlot>) => setSlots(slots.map((s) => (s.id === slotId ? { ...s, ...patch } : s)))

  return (
    <div data-testid="image-preset-editor" className="image-preset-editor flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <PresetMetadataPanel
        name={draft.name} description={draft.description} status={presetStatusLabel(draft, t)}
        hint={t(draft.custom ? 'settingPanel.storyDirector.customEditable' : 'settingPanel.storyDirector.builtInEditHint')}
        onNameChange={(name) => setDraft({ ...draft, name })} onDescriptionChange={(description) => setDraft({ ...draft, description })}
      />
      <PromptSlotEditor<ImagePresetTarget>
        slots={slots} activeSlot={activeSlot}
        layoutClassName="image-preset-layout grid min-h-[320px] min-w-0 flex-1 overflow-y-auto"
        asideClassName="image-preset-rules" ruleGridClassName="image-preset-rule-grid" summaryClassName="image-preset-rule-summary"
        sectionClassName="flex min-h-0 min-w-0 flex-col overflow-hidden"
        textareaClassName="nova-field h-[calc(100%-1.75rem)] min-h-[240px] resize-none font-mono text-sm leading-7 shadow-none"
        rulesTitle={t('settingPanel.imagePreset.rulesTitle')} emptyDescription={t('settingPanel.imagePreset.emptyRulesDesc')}
        contentLabel={t('settingPanel.imagePreset.ruleContent')} contentLimit={IMAGE_PRESET_PROMPT_LIMIT} contentPlaceholder={t('settingPanel.imagePreset.promptPlaceholder')}
        targetLabel={(v) => t(`settingPanel.imagePreset.target.${v}`)} targetSummary={(v) => t(`settingPanel.imagePreset.targetSummary.${v}`)} targetDetail={(v) => t(`settingPanel.imagePreset.targetDetail.${v}`)}
        renderTargetPicker={(slot) => (
          <PresetSelect label={t('settingPanel.field.injectTarget')} value={slot.target} options={TARGETS.map((v) => ({ value: v, label: t(`settingPanel.imagePreset.target.${v}`) }))} onChange={(v) => updateSlotById(slot.id, { target: v as ImagePresetTarget })} />
        )}
        onSelectSlot={setActiveSlotId}
        onAddSlot={() => { const id = `slot-${Date.now()}`; setSlots([...slots, { id, name: t('settingPanel.imagePreset.newRuleName'), target: 'tool_request', enabled: true, content: '' }]); setActiveSlotId(id) }}
        onDeleteSlot={() => { if (!activeSlot || slots.length <= 1) return; const next = slots.filter((s) => s.id !== activeSlot.id); setSlots(next); setActiveSlotId(next[0]?.id || '') }}
        onToggleSlot={(id, enabled) => { const next = slots.map((s) => (s.id === id ? { ...s, enabled } : s)); if (!next.some(hasUsableRuleContent)) { toast.error(t('settingPanel.imagePreset.keepEnabledRule')); return } setSlots(next) }}
        onUpdateSlot={updateSlotById} onSave={onSave}
      />
    </div>
  )
}

export function normalizedImagePresetSlots(preset: Partial<ImagePreset> | null | undefined, fallbackName = 'tool_request'): ImagePresetSlot[] {
  if (!preset) return []
  const slots = Array.isArray(preset.slots) ? preset.slots : []
  if (slots.length > 0) {
    return slots.map((slot, i) => {
      const id = (slot.id || '').replace(/[^a-zA-Z0-9_-]/g, '').trim() || `slot-${i + 1}`
      return { id, name: slot.name?.trim() || id, target: slot.target === 'agent_system' || slot.target === 'tool_request' ? slot.target : 'tool_request', enabled: slot.enabled !== false, content: (slot.content || '').slice(0, IMAGE_PRESET_PROMPT_LIMIT) }
    })
  }
  return [{ id: 'tool_request', name: fallbackName, target: 'tool_request', enabled: true, content: (preset.prompt?.trim() || '').slice(0, IMAGE_PRESET_PROMPT_LIMIT) }]
}

export const enabledImagePresetSlotCount = (preset: Partial<ImagePreset>) => normalizedImagePresetSlots(preset).filter((s) => s.enabled).length
export const imagePresetDraftIsValid = (preset: ImagePreset | null) => !preset || (Boolean((preset.name || '').trim()) && normalizedImagePresetSlots(preset).some(hasUsableRuleContent))

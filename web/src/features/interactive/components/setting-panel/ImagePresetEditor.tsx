import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { ImagePreset, ImagePresetSlot } from '../../types'
import { PresetEmptyState, PresetField as Field, PresetMetadataPanel, presetSelectClassName as selectClassName, presetStatusLabel } from '../preset-config/PresetEditorChrome'
import { PromptSlotEditor } from './PromptSlotEditor'

const IMAGE_PRESET_PROMPT_LIMIT = 4000
const TARGETS = ['agent_system', 'tool_request'] as const
type ImagePresetTarget = ImagePresetSlot['target']

export function ImagePresetEditor({
  draft,
  setDraft,
  onSave,
}: {
  draft: ImagePreset | null
  setDraft: (draft: ImagePreset | null) => void
  onSave: () => void
}) {
  const { t } = useTranslation()
  const [activeSlotId, setActiveSlotId] = useState('')
  const slots = draft ? normalizedImagePresetSlots(draft, t('settingPanel.imagePreset.target.tool_request')) : []
  const activeSlot = slots.find((slot) => slot.id === activeSlotId) || slots[0] || null
  const slotIDs = slots.map((slot) => slot.id).join('|')

  useEffect(() => {
    setActiveSlotId((current) => (current && slots.some((slot) => slot.id === current) ? current : slots[0]?.id || ''))
  }, [draft?.id, slotIDs])

  if (!draft) {
    return <PresetEmptyState title={t('settingPanel.editor.noImagePresetSelected')} description={t('settingPanel.editor.noImagePresetSelectedDesc')} />
  }

  const setSlots = (nextSlots: ImagePresetSlot[]) => {
    const prompt = nextSlots
      .filter((s) => s.enabled && s.target === 'tool_request' && s.content.trim())
      .map((s) => `## ${s.name}（${s.target}）\n\n${s.content.trim()}`)
      .join('\n\n')
    setDraft({ ...draft, slots: nextSlots, prompt, version: 2 })
  }

  const updateSlotById = (slotId: string, patch: Partial<ImagePresetSlot>) =>
    setSlots(slots.map((slot) => (slot.id === slotId ? { ...slot, ...patch } : slot)))

  const setSlotEnabled = (slotId: string, enabled: boolean) => {
    const nextSlots = slots.map((slot) => (slot.id === slotId ? { ...slot, enabled } : slot))
    if (!nextSlots.some(hasUsableRuleContent)) {
      toast.error(t('settingPanel.imagePreset.keepEnabledRule'))
      return
    }
    setSlots(nextSlots)
  }

  const addSlot = () => {
    const id = `slot-${Date.now()}`
    setSlots([...slots, { id, name: t('settingPanel.imagePreset.newRuleName'), target: 'tool_request', enabled: true, content: '' }])
    setActiveSlotId(id)
  }

  const deleteSlot = () => {
    if (!activeSlot || slots.length <= 1) return
    const nextSlots = slots.filter((slot) => slot.id !== activeSlot.id)
    setSlots(nextSlots)
    setActiveSlotId(nextSlots[0]?.id || '')
  }

  return (
    <div data-testid="image-preset-editor" className="image-preset-editor flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <PresetMetadataPanel
        name={draft.name}
        description={draft.description}
        status={presetStatusLabel(draft, t)}
        hint={draft.custom ? t('settingPanel.storyDirector.customEditable') : t('settingPanel.storyDirector.builtInEditHint')}
        onNameChange={(name) => setDraft({ ...draft, name })}
        onDescriptionChange={(description) => setDraft({ ...draft, description })}
      />
      <PromptSlotEditor<ImagePresetTarget>
        slots={slots}
        activeSlot={activeSlot}
        layoutClassName="image-preset-layout grid min-h-[320px] min-w-0 flex-1 overflow-y-auto"
        asideClassName="image-preset-rules"
        ruleGridClassName="image-preset-rule-grid"
        summaryClassName="image-preset-rule-summary"
        sectionClassName="flex min-h-0 min-w-0 flex-col overflow-hidden"
        textareaClassName="nova-field h-[calc(100%-1.75rem)] min-h-[240px] resize-none font-mono text-sm leading-7 shadow-none"
        rulesTitle={t('settingPanel.imagePreset.rulesTitle')}
        emptyDescription={t('settingPanel.imagePreset.emptyRulesDesc')}
        contentLabel={t('settingPanel.imagePreset.ruleContent')}
        contentLimit={IMAGE_PRESET_PROMPT_LIMIT}
        contentPlaceholder={t('settingPanel.imagePreset.promptPlaceholder')}
        targetLabel={(target) => t(`settingPanel.imagePreset.target.${target}`)}
        targetSummary={(target) => t(`settingPanel.imagePreset.targetSummary.${target}`)}
        targetDetail={(target) => t(`settingPanel.imagePreset.targetDetail.${target}`)}
        renderTargetPicker={(slot) => (
          <Field label={t('settingPanel.field.injectTarget')}>
            <Select value={slot.target} onValueChange={(value) => updateSlotById(slot.id, { target: value as ImagePresetTarget })}>
              <SelectTrigger className={selectClassName}><SelectValue /></SelectTrigger>
              <SelectContent className="nova-panel border text-[var(--nova-text)]">
                <SelectGroup>
                  {TARGETS.map((value) => (
                    <SelectItem key={value} value={value}>{t(`settingPanel.imagePreset.target.${value}`)}</SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
        )}
        onSelectSlot={setActiveSlotId}
        onAddSlot={addSlot}
        onDeleteSlot={deleteSlot}
        onToggleSlot={setSlotEnabled}
        onUpdateSlot={updateSlotById}
        onSave={onSave}
      />
    </div>
  )
}

export function normalizedImagePresetSlots(preset: Partial<ImagePreset> | null | undefined, fallbackName = 'tool_request'): ImagePresetSlot[] {
  if (!preset) return []
  const slots = Array.isArray(preset.slots) ? preset.slots : []
  if (slots.length > 0) {
    return slots.map((slot, index) => {
      const id = (slot.id || '').replace(/[^a-zA-Z0-9_-]/g, '').trim() || `slot-${index + 1}`
      return {
        id,
        name: slot.name?.trim() || id,
        target: slot.target === 'agent_system' || slot.target === 'tool_request' ? slot.target : 'tool_request',
        enabled: slot.enabled !== false,
        content: (slot.content || '').slice(0, IMAGE_PRESET_PROMPT_LIMIT),
      }
    })
  }
  return [{ id: 'tool_request', name: fallbackName, target: 'tool_request', enabled: true, content: (preset.prompt?.trim() || '').slice(0, IMAGE_PRESET_PROMPT_LIMIT) }]
}

export const enabledImagePresetSlotCount = (preset: Partial<ImagePreset>) =>
  normalizedImagePresetSlots(preset).filter((slot) => slot.enabled).length

/** Mirrors the server rule: a name and at least one enabled, non-empty rule. */
export function imagePresetDraftIsValid(preset: ImagePreset | null): boolean {
  if (!preset) return true
  return Boolean((preset.name || '').trim()) && normalizedImagePresetSlots(preset).some(hasUsableRuleContent)
}

const hasUsableRuleContent = (slot: ImagePresetSlot) => slot.enabled && slot.content.trim() !== ''

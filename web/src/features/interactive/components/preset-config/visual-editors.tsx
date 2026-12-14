import { useEffect, useState } from 'react'
import { Copy, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { EventPackageModule, TellerEventCard } from '../../types'
import {
  presetDetailScrollPaneClassName as detailScrollPaneClassName,
  PresetField as Field,
  presetFieldGridClassName as fieldGridClassName,
  presetIconActionClassName as iconActionClassName,
  presetInputClassName as inputClassName,
} from './PresetEditorChrome'
import { PresetTabsList } from './PresetTabsList'
import { cloneWithNewId, itemKey, joinListInput, nextPresetId, splitListInput } from './utils'

export function EventPackageVisualEditor({ value, onChange, onValidityChange }: {
  value: EventPackageModule
  onChange: (value: EventPackageModule) => void
  onValidityChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const [activeCardId, setActiveCardId] = useState('')
  const cards = value.events || []

  useEffect(() => onValidityChange(true), [onValidityChange])
  useEffect(() => {
    if (!cards.some((c, i) => itemKey(c, i, 'card') === activeCardId)) {
      setActiveCardId(cards[0] ? itemKey(cards[0], 0, 'card') : '')
    }
  }, [activeCardId, cards])

  const setCards = (events: TellerEventCard[]) => onChange({ ...value, events })
  const activeIndex = cards.findIndex((c, i) => itemKey(c, i, 'card') === activeCardId)
  const activeCard = activeIndex >= 0 ? cards[activeIndex] : null
  const patchCard = (patch: Partial<TellerEventCard>) => {
    if (!activeCard) return
    const next = { ...activeCard, ...patch }
    if (patch.id !== undefined) setActiveCardId(itemKey(next, activeIndex, 'card'))
    setCards(cards.map((c, i) => (i === activeIndex ? next : c)))
  }
  const appendCard = (card: TellerEventCard) => { setCards([...cards, card]); setActiveCardId(card.id || '') }
  const deleteCard = () => {
    if (!activeCard) return
    const next = cards.filter((_, i) => i !== activeIndex)
    setCards(next)
    setActiveCardId(next[0] ? itemKey(next[0], 0, 'card') : '')
  }

  return (
    <div className="preset-visual-editor-shell grid h-full min-h-0 min-w-0 gap-3 overflow-hidden" data-testid="event-package-card-editor">
      <PresetTabsList
        items={cards}
        activeId={activeCardId}
        getId={(c, i) => itemKey(c, i, 'card')}
        getTitle={(c, i) => c.type_name || c.id || `${t('settingPanel.presetConfig.eventCard')} ${i + 1}`}
        getSubtitle={(c) => [c.category, c.intensity].filter(Boolean).join(' · ')}
        addLabel={t('settingPanel.presetConfig.addEventCard')}
        emptyLabel={t('settingPanel.presetConfig.eventCards')}
        layout="rail"
        testIdPrefix="event-package-cards"
        onAdd={() => appendCard({ id: nextPresetId('event-card'), type_name: '', enabled: true })}
        onActiveIdChange={setActiveCardId}
        onItemsChange={setCards}
      />
      <div className={detailScrollPaneClassName} data-testid="event-package-card-detail-scroll">
        {activeCard ? (
          <section className="grid min-w-0 gap-3 rounded-[14px] bg-[var(--nova-surface-2)] p-3">
            <div className="flex justify-end gap-2">
              <Button className={iconActionClassName} variant="outline" size="icon-sm" onClick={() => appendCard(cloneWithNewId(activeCard, 'event-card'))} aria-label={t('settingPanel.presetConfig.copy')}><Copy data-icon="inline-start" /></Button>
              <Button className={iconActionClassName} variant="outline" size="icon-sm" onClick={deleteCard} aria-label={t('common.delete')}><Trash2 data-icon="inline-start" /></Button>
            </div>
            <div className={fieldGridClassName}>
              <Field label={t('settingPanel.presetConfig.id')}><Input className={inputClassName} value={activeCard.id || ''} onChange={(e) => patchCard({ id: e.target.value })} /></Field>
              <Field label={t('settingPanel.presetConfig.typeName')}><Input className={inputClassName} value={activeCard.type_name || ''} onChange={(e) => patchCard({ type_name: e.target.value })} /></Field>
              <Field label={t('settingPanel.orchestration.category')}><Input className={inputClassName} value={activeCard.category || ''} onChange={(e) => patchCard({ category: e.target.value })} /></Field>
              <Field label={t('settingPanel.field.tags')}><Input className={inputClassName} value={joinListInput(activeCard.tags)} onChange={(e) => patchCard({ tags: splitListInput(e.target.value) })} /></Field>
              <Field label={t('settingPanel.presetConfig.intensity')}><Input className={inputClassName} value={activeCard.intensity || ''} onChange={(e) => patchCard({ intensity: e.target.value })} /></Field>
              <div className="flex items-end">
                <div className="flex h-9 w-full items-center justify-between gap-2 rounded-[14px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 shadow-[inset_0_1px_0_rgba(255,255,255,0.04)]">
                  <span className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('settingPanel.field.enabled')}</span>
                  <Switch checked={activeCard.enabled !== false} onCheckedChange={(enabled) => patchCard({ enabled })} />
                </div>
              </div>
            </div>
            <Field label={t('settingPanel.presetConfig.descriptionMarkdown')}>
              <Textarea autoResize={false} className="nova-field min-h-28 resize-y text-xs leading-5 shadow-none focus-visible:ring-0" value={activeCard.description_markdown || ''} onChange={(e) => patchCard({ description_markdown: e.target.value })} />
            </Field>
          </section>
        ) : (
          <div className="flex min-h-48 items-center justify-center rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-8 text-center text-xs text-[var(--nova-text-faint)]">
            {t('settingPanel.presetConfig.emptyEventCards')}
          </div>
        )}
      </div>
    </div>
  )
}

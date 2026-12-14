import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { GripVertical, Plus, Trash2 } from 'lucide-react'
import { Fragment, useEffect, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Separator } from '@/components/ui/separator'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import { gamePlanningSectionDescription, gamePlanningSectionTitle, gamePlanningTemplateDescription, gamePlanningTemplateName } from '../../game-planning'
import type { GamePlanningSection, GamePlanningTemplate } from '../../types'
import { presetActionButtonClassName, PresetEmptyState, presetInputClassName, PresetMetadataPanel, presetStatusLabel } from '../preset-config/PresetEditorChrome'

export function GamePlanningEditor({ draft, setDraft, onValidityChange }: {
  draft: GamePlanningTemplate | null
  setDraft: (draft: GamePlanningTemplate | null) => void
  onValidityChange: (valid: boolean) => void
}) {
  const { t } = useTranslation()
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 6 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  )
  const validation = useMemo(() => {
    const sections = draft?.sections || []
    const seen = new Set<string>()
    const duplicates = new Set<string>()
    for (const s of sections) {
      const key = s.title.trim().toLocaleLowerCase()
      if (!key) continue
      if (seen.has(key)) duplicates.add(s.id)
      else seen.add(key)
    }
    return { valid: sections.length > 0 && sections.every((s) => Boolean(s.title.trim())) && duplicates.size === 0, duplicates }
  }, [draft?.sections])
  const nameValid = Boolean(draft?.name.trim())

  useEffect(() => onValidityChange(Boolean(draft) && nameValid && validation.valid), [draft, nameValid, onValidityChange, validation.valid])

  if (!draft) {
    return <PresetEmptyState title={t('settingPanel.editor.noGamePlanningSelected')} description={t('settingPanel.editor.noGamePlanningSelectedDesc')} />
  }

  const displayName = gamePlanningTemplateName(draft, t)
  const displayDescription = gamePlanningTemplateDescription(draft, t)
  const editableSnapshot = (): GamePlanningTemplate => (
    draft.custom || draft.builtin_overridden
      ? draft
      : {
          ...draft,
          name: displayName,
          description: displayDescription,
          sections: draft.sections.map((s) => ({ ...s, title: gamePlanningSectionTitle(draft, s, t), description: gamePlanningSectionDescription(draft, s, t) })),
          builtin_overridden: true,
        }
  )
  const update = (fn: (cur: GamePlanningTemplate) => GamePlanningTemplate) => setDraft(fn(editableSnapshot()))

  const onDragEnd = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return
    update((cur) => {
      const from = cur.sections.findIndex((s) => s.id === active.id)
      const to = cur.sections.findIndex((s) => s.id === over.id)
      return from >= 0 && to >= 0 ? { ...cur, sections: arrayMove(cur.sections, from, to) } : cur
    })
  }

  return (
    <div data-testid="game-planning-editor" className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
      <PresetMetadataPanel
        name={displayName}
        description={displayDescription}
        status={presetStatusLabel(draft, t)}
        hint={t(draft.custom ? 'settingPanel.storyDirector.customEditable' : 'settingPanel.storyDirector.builtInEditHint')}
        onNameChange={(name) => update((cur) => ({ ...cur, name }))}
        onDescriptionChange={(description) => update((cur) => ({ ...cur, description }))}
      />
      {!nameValid && <p role="alert" className="border-b border-[var(--preset-line)] px-3 py-2 text-xs text-[var(--nova-danger)] sm:px-4">{t('settingPanel.gamePlanning.nameRequired')}</p>}

      <section className="shrink-0 bg-[var(--preset-surface)]" aria-labelledby="game-planning-sections-title">
        <header className="flex items-center justify-between gap-3 p-3 sm:p-4">
          <div className="min-w-0">
            <h3 id="game-planning-sections-title" className="text-xs font-medium text-[var(--nova-text)]">{t('settingPanel.gamePlanning.sections')}</h3>
            <p className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('settingPanel.gamePlanning.sectionsDescription')}</p>
          </div>
          <Button
            className={presetActionButtonClassName}
            type="button"
            variant="outline"
            size="sm"
            onClick={() => update((cur) => ({
              ...cur,
              sections: [...cur.sections, { id: typeof crypto !== 'undefined' && 'randomUUID' in crypto ? crypto.randomUUID() : `section-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`, title: '', description: '' }],
            }))}
          >
            <Plus data-icon="inline-start" />
            {t('settingPanel.gamePlanning.addSection')}
          </Button>
        </header>
        <Separator />

        {draft.sections.length === 0 ? (
          <p role="alert" className="px-3 py-4 text-xs text-[var(--nova-danger)] sm:px-4">{t('settingPanel.gamePlanning.sectionsRequired')}</p>
        ) : (
          <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={onDragEnd}>
            <SortableContext items={draft.sections.map((s) => s.id)} strategy={verticalListSortingStrategy}>
              {draft.sections.map((section, index) => (
                <Fragment key={section.id}>
                  {index > 0 && <Separator />}
                  <PlanningSectionItem
                    section={section}
                    displayTitle={gamePlanningSectionTitle(draft, section, t)}
                    displayDescription={gamePlanningSectionDescription(draft, section, t)}
                    duplicateTitle={validation.duplicates.has(section.id)}
                    canRemove={draft.sections.length > 1}
                    onChange={(next) => update((cur) => ({ ...cur, sections: cur.sections.map((s) => (s.id === section.id ? { ...s, ...next } : s)) }))}
                    onRemove={() => update((cur) => (cur.sections.length <= 1 ? cur : { ...cur, sections: cur.sections.filter((s) => s.id !== section.id) }))}
                  />
                </Fragment>
              ))}
            </SortableContext>
          </DndContext>
        )}
      </section>
    </div>
  )
}

function PlanningSectionItem({ section, displayTitle, displayDescription, duplicateTitle, canRemove, onChange, onRemove }: {
  section: GamePlanningSection
  displayTitle: string
  displayDescription: string
  duplicateTitle: boolean
  canRemove: boolean
  onChange: (next: Partial<GamePlanningSection>) => void
  onRemove: () => void
}) {
  const { t } = useTranslation()
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition, isDragging } = useSortable({ id: section.id })
  const titleMissing = !section.title.trim()

  return (
    <article
      ref={setNodeRef}
      style={{ transform: CSS.Transform.toString(transform), transition }}
      className={cn('grid grid-cols-[1.75rem_minmax(0,1fr)_1.75rem] items-start gap-x-2 px-2 py-2.5 transition-colors sm:gap-x-3 sm:px-3 sm:py-3', isDragging && 'relative z-10 bg-[var(--nova-active)] shadow-lg')}
    >
      <Button ref={setActivatorNodeRef} type="button" variant="ghost" size="icon-xs" aria-label={t('settingPanel.gamePlanning.reorderSection')} {...attributes} {...listeners}><GripVertical /></Button>
      <FieldGroup className="gap-2">
        <Field className="gap-1" data-invalid={titleMissing || duplicateTitle || undefined}>
          <FieldLabel className="sr-only" htmlFor={`planning-section-title-${section.id}`}>{t('settingPanel.gamePlanning.sectionTitle')}</FieldLabel>
          <Input id={`planning-section-title-${section.id}`} className={cn(presetInputClassName, 'font-medium')} value={displayTitle} placeholder={t('settingPanel.gamePlanning.sectionTitle')} aria-invalid={titleMissing || duplicateTitle || undefined} onChange={(e) => onChange({ title: e.target.value })} />
          {titleMissing && <FieldError>{t('settingPanel.gamePlanning.sectionTitleRequired')}</FieldError>}
          {duplicateTitle && <FieldError>{t('settingPanel.gamePlanning.duplicateSectionTitle')}</FieldError>}
        </Field>
        <Field className="gap-1">
          <FieldLabel className="sr-only" htmlFor={`planning-section-description-${section.id}`}>{t('settingPanel.gamePlanning.sectionDescription')}</FieldLabel>
          <Textarea id={`planning-section-description-${section.id}`} value={displayDescription} placeholder={t('settingPanel.gamePlanning.sectionDescription')} minRows={1} maxRows={6} className="nova-field min-h-0 text-xs leading-5 focus-visible:ring-0" onChange={(e) => onChange({ description: e.target.value })} />
        </Field>
      </FieldGroup>
      <Button type="button" variant="ghost" size="icon-xs" disabled={!canRemove} aria-label={t('settingPanel.gamePlanning.removeSection')} onClick={onRemove}><Trash2 /></Button>
    </article>
  )
}

import type { TFunction } from 'i18next'
import type { GamePlanningSection, GamePlanningTemplate } from './types'

export const DEFAULT_GAME_PLANNING_TEMPLATE_ID = 'default'

function localizeBuiltin(template: GamePlanningTemplate, t: TFunction, key: string, fallback: string) {
  return template.custom || template.builtin_overridden
    ? fallback
    : t(`storyPicker.planningTemplates.${template.id}.${key}`, { defaultValue: fallback })
}

/** Localize built-in templates while preserving custom creator content. */
export const gamePlanningTemplateName = (template: GamePlanningTemplate, t: TFunction) =>
  localizeBuiltin(template, t, 'name', template.name || template.id)

export const gamePlanningTemplateDescription = (template: GamePlanningTemplate, t: TFunction) =>
  localizeBuiltin(template, t, 'description', template.description || '')

export const gamePlanningSectionTitle = (template: GamePlanningTemplate, section: GamePlanningSection, t: TFunction) =>
  localizeBuiltin(template, t, `sections.${section.id}.title`, section.title)

export const gamePlanningSectionDescription = (template: GamePlanningTemplate, section: GamePlanningSection, t: TFunction) =>
  localizeBuiltin(template, t, `sections.${section.id}.description`, section.description || '')

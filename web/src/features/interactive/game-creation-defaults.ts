import type { LoreItem } from '@/lib/api'
import type { StoryCheckSettings, StoryDirectorModuleRefs, StoryImageSettings, StoryPresentationSettings, StoryProtagonist, StoryStateSchemaMode } from './types'

export interface GameCreationDefaults {
  narrative_style_id?: string; image_preset_id?: string; planning_template_id?: string
  actor_state_id?: string; rule_system_id?: string; event_package_ids?: string[]
  default_background?: { mode: 'none' | 'image'; item_id?: string; asset_id?: string }
}

export interface GameCreationPreferences {
  resources: GameCreationDefaults; protagonist?: StoryProtagonist
  disabled_modules: Array<'narrative_style_disabled' | 'image_preset_disabled' | 'actor_state_disabled' | 'rule_system_disabled' | 'event_packages_disabled'>
  custom_agent_id: string; planning_enabled: boolean; reply_target_chars: number; choice_count: number
  image_mode: StoryImageSettings['mode']; image_interval_turns: number; image_preset_id: string
  difficulty_shift: number; roll_modifier: number
  rule_state_consumption_mode: StoryCheckSettings['rule_state_consumption_mode']
  rule_visibility_mode: StoryCheckSettings['rule_visibility_mode']
  state_schema_mode: StoryStateSchemaMode; background: boolean; characters: boolean; background_focus?: { x: number; y: number }
}

export const gameDefaultFields = ['default_background', 'narrative_style_id', 'actor_state_id', 'rule_system_id', 'event_package_ids', 'image_preset_id', 'planning_template_id'] as const
export type GameDefaultField = typeof gameDefaultFields[number]

export function withGameDefaultModules(refs: StoryDirectorModuleRefs, defaults: GameCreationDefaults): StoryDirectorModuleRefs {
  const next = { ...refs }
  for (const [id, dis] of [
    ['narrative_style_id', 'narrative_style_disabled'], ['actor_state_id', 'actor_state_disabled'],
    ['rule_system_id', 'rule_system_disabled'], ['image_preset_id', 'image_preset_disabled'],
  ] as const) {
    if (defaults[id] !== undefined) { next[id] = defaults[id]; next[dis] = defaults[id] === '' }
  }
  if (defaults.event_package_ids !== undefined) {
    next.event_package_ids = [...defaults.event_package_ids]
    next.event_packages_disabled = defaults.event_package_ids.length === 0
  }
  return next
}

export function gameDefaultPresentation(defaults: GameCreationDefaults, items: LoreItem[], unavailable: string): StoryPresentationSettings {
  const bg = defaults.default_background
  const asset = items.find((i) => i.id === bg?.item_id && i.enabled)?.resolved_materials?.find((a) => a.id === bg?.asset_id)
  return {
    background: true, characters: true,
    ...(bg?.mode === 'image' ? { default_background: { item_id: bg.item_id!, asset_id: bg.asset_id!, path: asset?.path || '', name: asset?.name || unavailable } } : {}),
  }
}

export const selectedGameDefaults = (defaults: GameCreationDefaults, fields: GameDefaultField[]): GameCreationDefaults =>
  Object.fromEntries(fields.filter((f) => defaults[f] !== undefined).map((f) => [f, defaults[f]]))

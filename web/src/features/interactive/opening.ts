import type { ThinkingLevel } from '@/features/settings/thinking-levels'
import type { InitialActorTraitRoll, StoryCheckSettings, StoryDirectorModuleRefs, StoryImageSettings, StoryOpeningConfig, StoryPlanningMode, StoryPresentationSettings, StoryProtagonist, StoryStateSchemaPolicy } from './types'

export interface StoryCreateInput {
  title: string
  custom_agent_id?: string
  profile_id: string
  thinking_level: ThinkingLevel
  origin: string
  protagonist?: StoryProtagonist
  story_teller_id: string
  planning_template_id: string
  planning_mode: StoryPlanningMode
  module_refs?: StoryDirectorModuleRefs
  reply_target_chars: number
  choice_count: number
  presentation_settings?: StoryPresentationSettings
  image_settings?: StoryImageSettings
  check_settings?: StoryCheckSettings
  opening?: StoryOpeningConfig
  initial_trait_rolls?: InitialActorTraitRoll[]
  state_schema_policy?: StoryStateSchemaPolicy
}

export const DEFAULT_INTERACTIVE_REPLY_TARGET_CHARS = 2000
export const DEFAULT_INTERACTIVE_CHOICE_COUNT = 5
export const MIN_INTERACTIVE_CHOICE_COUNT = 2
export const MAX_INTERACTIVE_CHOICE_COUNT = 10
export const INTERACTIVE_OPENING_PRESET_PATH = 'setting/interactive-openings.json'
export const LEGACY_INTERACTIVE_OPENING_PRESET_PATH = 'setting/interactive-opening.md'
export const INTERACTIVE_OPENING_PRESET_UPDATED_EVENT = 'nova:interactive-opening-preset-updated'
export const INTERACTIVE_OPENING_PRESET_ENTRY_ID = '__interactive_opening_preset__'

export interface BookOpeningPreset {
  id: string
  title: string
  content: string
}

export function parseBookOpeningPresets(content: string): BookOpeningPreset[] {
  const trimmed = content.trim()
  if (!trimmed) return []
  try {
    const parsed = JSON.parse(trimmed) as { presets?: BookOpeningPreset[] } | BookOpeningPreset[]
    const list = Array.isArray(parsed) ? parsed : parsed.presets
    return Array.isArray(list) ? normalizeBookOpeningPresets(list) : []
  } catch {
    return normalizeBookOpeningPresets([{ id: 'legacy', title: '默认开场白', content: trimmed }])
  }
}

export const serializeBookOpeningPresets = (presets: BookOpeningPreset[]) =>
  `${JSON.stringify({ version: 1, presets: normalizeBookOpeningPresets(presets) }, null, 2)}\n`

function normalizeBookOpeningPresets(presets: Array<Partial<BookOpeningPreset>>): BookOpeningPreset[] {
  const seen = new Set<string>()
  return presets
    .map((preset, index) => {
      let id = (preset.id || '').trim() || `opening-${index + 1}`
      while (seen.has(id)) id = `${id}-${index + 1}`
      seen.add(id)
      return {
        id,
        title: (preset.title || `开场白 ${index + 1}`).trim().slice(0, 80),
        content: truncateStoryOpeningText(preset.content || ''),
      }
    })
    .filter((preset) => preset.title || preset.content)
}

export const newBookOpeningPreset = (title = '新开场白'): BookOpeningPreset => ({
  id: typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID()
    : `opening-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`,
  title,
  content: '',
})

export const truncateStoryOpeningText = (text: string) => text.trim().slice(0, 4000)

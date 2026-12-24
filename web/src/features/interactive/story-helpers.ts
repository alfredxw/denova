import type { TFunction } from 'i18next'
import { searchInputCommands } from '@/components/Chat/input-command-search'
import type { ThinkingLevel } from '@/features/settings/thinking-levels'
import type {
  GamePlanningSection, GamePlanningTemplate, InitialActorTraitRoll, Snapshot, StoryCheckSettings,
  StoryDirectorModuleRefs, StoryImageSettings, StoryOpeningConfig, StoryPlanningMode,
  StoryPresentationSettings, StoryProtagonist, StoryStateSchemaPolicy, TurnPresentation, UpdateBranchPlanResult,
} from './types'

export interface StoryCreateInput {
  title: string; custom_agent_id?: string; profile_id: string; thinking_level: ThinkingLevel
  origin: string; protagonist?: StoryProtagonist; story_teller_id: string; planning_template_id: string
  planning_mode: StoryPlanningMode; module_refs?: StoryDirectorModuleRefs; reply_target_chars: number
  choice_count: number; presentation_settings?: StoryPresentationSettings; image_settings?: StoryImageSettings
  check_settings?: StoryCheckSettings; opening?: StoryOpeningConfig; initial_trait_rolls?: InitialActorTraitRoll[]
  state_schema_policy?: StoryStateSchemaPolicy
}
export interface BookOpeningPreset { id: string; title: string; content: string }
export interface StoryStageCommandItem { name: string; description: string; hint?: string; builtIn: boolean }

export const DEFAULT_INTERACTIVE_REPLY_TARGET_CHARS = 2000
export const DEFAULT_INTERACTIVE_CHOICE_COUNT = 5
export const MIN_INTERACTIVE_CHOICE_COUNT = 2
export const MAX_INTERACTIVE_CHOICE_COUNT = 10
export const INTERACTIVE_OPENING_PRESET_PATH = 'setting/interactive-openings.json'
export const LEGACY_INTERACTIVE_OPENING_PRESET_PATH = 'setting/interactive-opening.md'
export const INTERACTIVE_OPENING_PRESET_UPDATED_EVENT = 'nova:interactive-opening-preset-updated'
export const INTERACTIVE_OPENING_PRESET_ENTRY_ID = '__interactive_opening_preset__'

export const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
export const truncateText = (value: string, max: number) => { const s = value.trim(); return s.length > max ? `${s.slice(0, max - 1)}…` : s }
export const clampNum = (v: unknown, min: number, max: number, fallback: number) => { const n = typeof v === 'number' ? v : Number(v); return v != null && Number.isFinite(n) ? Math.min(max, Math.max(min, n)) : fallback }
export const uniqueStrings = (values: string[]) => Array.from(new Set(values))
export const newLocalId = (prefix: string) =>
  typeof crypto !== 'undefined' && 'randomUUID' in crypto ? crypto.randomUUID() : `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`

export const normalizeImageIntervalTurns = (value: unknown) => {
  const n = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(n) && n > 0 ? Math.min(50, Math.max(1, Math.floor(n))) : 3
}

export function normalizeStoryImageSettings(value?: Partial<StoryImageSettings> | null): StoryImageSettings {
  const rawMode = typeof value?.mode === 'string' ? String(value.mode) : ''
  return {
    mode: rawMode === 'interval' || rawMode === 'every_turn' ? 'interval' : 'manual',
    interval_turns: rawMode === 'every_turn' ? 1 : normalizeImageIntervalTurns(value?.interval_turns),
    preset_id: typeof value?.preset_id === 'string' && value.preset_id.trim() ? value.preset_id.trim() : 'game-cg',
  }
}

export const normalizeStoryCheckSettings = (value?: Partial<StoryCheckSettings> | null): StoryCheckSettings => ({
  difficulty_shift: value?.difficulty_shift ?? 0,
  roll_modifier: value?.roll_modifier ?? 0,
  rule_state_consumption_mode: value?.rule_state_consumption_mode || 'hybrid_auto',
  rule_visibility_mode: value?.rule_visibility_mode || 'audit_only',
})

/** A committed presentation can explicitly clear its background; only an absent snapshot uses opening defaults. */
export const visibleStoryPresentation = (stage?: TurnPresentation, settings?: StoryPresentationSettings): TurnPresentation => ({
  background: stage ? stage.background : settings?.default_background,
  ambient: stage ? stage.ambient : settings?.default_ambient,
  characters: settings?.characters !== false ? stage?.characters : undefined,
})

const localizePlan = (tpl: GamePlanningTemplate, t: TFunction, key: string, fallback: string) =>
  tpl.custom || tpl.builtin_overridden ? fallback : t(`storyPicker.planningTemplates.${tpl.id}.${key}`, { defaultValue: fallback })
export const gamePlanningTemplateName = (tpl: GamePlanningTemplate, t: TFunction) => localizePlan(tpl, t, 'name', tpl.name || tpl.id)
export const gamePlanningTemplateDescription = (tpl: GamePlanningTemplate, t: TFunction) => localizePlan(tpl, t, 'description', tpl.description || '')
export const gamePlanningSectionTitle = (tpl: GamePlanningTemplate, sec: GamePlanningSection, t: TFunction) => localizePlan(tpl, t, `sections.${sec.id}.title`, sec.title)
export const gamePlanningSectionDescription = (tpl: GamePlanningTemplate, sec: GamePlanningSection, t: TFunction) => localizePlan(tpl, t, `sections.${sec.id}.description`, sec.description || '')

/** Applies a completed plan save only when its story and branch are still selected. */
export function branchPlanSnapshotAfterUpdate(input: {
  currentStoryId: string; currentBranchId: string; snapshot: Snapshot | null
  updatedStoryId: string; updatedBranchId: string; result: UpdateBranchPlanResult
}): Snapshot | null {
  const { currentStoryId, currentBranchId, snapshot, updatedStoryId, updatedBranchId, result } = input
  if (currentStoryId !== updatedStoryId || currentBranchId !== updatedBranchId || snapshot?.story_id !== updatedStoryId || snapshot.branch_id !== updatedBranchId) return null
  return { ...snapshot, branch_plan: result.branch_plan, context_revision: result.context_revision }
}

// --- Opening presets --------------------------------------------------------

export const truncateStoryOpeningText = (text: string) => text.trim().slice(0, 4000)
export const newBookOpeningPreset = (title = '新开场白'): BookOpeningPreset => ({ id: newLocalId('opening'), title, content: '' })

function normalizeOpeningPresets(presets: Array<Partial<BookOpeningPreset>>): BookOpeningPreset[] {
  const seen = new Set<string>()
  return presets.map((p, i) => {
    let id = (p.id || '').trim() || `opening-${i + 1}`
    while (seen.has(id)) id = `${id}-${i + 1}`
    seen.add(id)
    return { id, title: (p.title || `开场白 ${i + 1}`).trim().slice(0, 80), content: truncateStoryOpeningText(p.content || '') }
  }).filter((p) => p.title || p.content)
}

export function parseBookOpeningPresets(content: string): BookOpeningPreset[] {
  const trimmed = content.trim()
  if (!trimmed) return []
  try {
    const parsed = JSON.parse(trimmed) as { presets?: BookOpeningPreset[] } | BookOpeningPreset[]
    const list = Array.isArray(parsed) ? parsed : parsed.presets
    return Array.isArray(list) ? normalizeOpeningPresets(list) : []
  } catch { return normalizeOpeningPresets([{ id: 'legacy', title: '默认开场白', content: trimmed }]) }
}

export const serializeBookOpeningPresets = (presets: BookOpeningPreset[]) => `${JSON.stringify({ version: 1, presets: normalizeOpeningPresets(presets) }, null, 2)}\n`

// --- Stage slash commands ---------------------------------------------------

export function buildStoryStageCommandMenu(query: string | null, skills: Array<{ name: string; description?: string }>, labels: { compactDescription: string; compactHint: string }) {
  if (query === null) return { commands: [] as StoryStageCommandItem[], builtInItems: [] as Array<{ command: StoryStageCommandItem; index: number }>, skillItems: [] as Array<{ command: StoryStageCommandItem; index: number }> }
  const seen = new Set(['compact'])
  const builtins: StoryStageCommandItem[] = [{ name: 'compact', description: labels.compactDescription, hint: labels.compactHint, builtIn: true }]
  const skillCmds = skills.filter((s) => !seen.has(s.name) && (seen.add(s.name), true)).map((s) => ({ name: s.name, description: s.description || s.name, builtIn: false }))
  const commands = [builtins, skillCmds].flatMap((g) => searchInputCommands(g, query, (c) => c.name))
  const indexed = commands.map((command, index) => ({ command, index }))
  return { commands, builtInItems: indexed.filter((i) => i.command.builtIn), skillItems: indexed.filter((i) => !i.command.builtIn) }
}

// --- Narrative `<think>` stream filter --------------------------------------

const TAG_PREFIXES = ['<think', '</think']
const START_THINK = /^<\s*think\s*>/i, END_THINK = /^<\s*\/\s*think\s*>/i, ANY_THINK = /<\s*\/?\s*think\s*>/i, FIND_END_THINK = /<\s*\/\s*think\s*>/i

function partialTagSuffixLength(value: string): number {
  const lower = value.toLowerCase()
  for (let len = Math.min(value.length, 11); len > 0; len--) {
    const raw = lower.slice(lower.length - len)
    const suffix = raw.startsWith('<') ? raw.replace(/^<\s*\/\s*/, '</').replace(/^<\s*/, '<').replace(/\s+$/, '') : raw
    if (TAG_PREFIXES.some((tag) => tag.startsWith(suffix))) return len
  }
  return 0
}

/** Streaming filter that passes narrative prose through while hiding `<think>` blocks and orphan `</think>` preambles. */
export function createInteractiveNarrativeFilter() {
  let buf = '', inThink = false, emittedVisible = false
  const drain = (flushAll: boolean) => {
    let text = '', reset = false
    const clearVisible = () => { if (emittedVisible || text) { reset = true; text = ''; emittedVisible = false } }
    while (buf) {
      if (inThink) {
        const end = FIND_END_THINK.exec(buf)
        if (end) { buf = buf.slice(end.index + end[0].length).replace(/^\s+/, ''); inThink = false; continue }
        buf = buf.slice(buf.length - (flushAll ? 0 : partialTagSuffixLength(buf)))
        return { text, reset }
      }
      const start = START_THINK.exec(buf)
      if (start) { buf = buf.slice(start[0].length); inThink = true; clearVisible(); continue }
      const end = END_THINK.exec(buf)
      if (end) { buf = buf.slice(end[0].length).replace(/^\s+/, ''); clearVisible(); continue }
      const next = ANY_THINK.exec(buf)
      if (next && next.index > 0) { text += buf.slice(0, next.index); emittedVisible = true; buf = buf.slice(next.index); continue }
      if (next && next.index === 0) continue
      const keep = flushAll ? 0 : partialTagSuffixLength(buf), emit = buf.slice(0, buf.length - keep)
      if (emit) { text += emit; emittedVisible = true }
      buf = buf.slice(buf.length - keep)
      return { text, reset }
    }
    return { text, reset }
  }
  return { push: (chunk: string) => (chunk ? ((buf += chunk), drain(false)) : { text: '', reset: false }), flush: () => drain(true) }
}

/** Strips `<think>` blocks and orphan `</think>` preambles from stored narrative prose. */
export function sanitizeStoredNarrative(text: string): string {
  if (!text) return text
  let res = text.replace(/<think>[\s\S]*?(?:<\/think>|$)/gi, '')
  const close = res.search(FIND_END_THINK)
  if (close >= 0) res = res.slice(close).replace(FIND_END_THINK, '')
  return res.replace(/<\/?\s*think\s*>/gi, '').trim()
}

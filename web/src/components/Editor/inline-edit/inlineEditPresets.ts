import type { InlineEditMode } from '@/lib/api-client/inline-edit'
import type { LoreEntityMatcher } from '@/features/lore/lore-entity-matcher'

export interface InlineEditPreset { id: string; labelKey: string; instructionKey: string }

const p = (id: string, label = id, prompt = label): InlineEditPreset => ({
  id,
  labelKey: `editor.inlineEdit.preset.${label}`,
  instructionKey: `editor.inlineEdit.presetPrompt.${prompt}`,
})

const PROSE_REWRITE = [p('polish'), p('expand'), p('shorten'), p('dialogue'), p('deai')] as const
const REWRITE_PRESETS: Record<InlineEditMode, readonly InlineEditPreset[]> = {
  writing: PROSE_REWRITE,
  game_turn: PROSE_REWRITE,
  lore: [p('polish', 'polish', 'lorePolish'), p('expand', 'loreExpand'), p('shorten', 'loreDistill')],
}
const INSERT_PRESETS: Record<InlineEditMode, readonly InlineEditPreset[]> = {
  writing: [p('continue'), p('scene', 'sceneDetail'), p('transition')],
  game_turn: [p('continue'), p('scene', 'sceneDetail')],
  lore: [p('expand', 'loreExpand', 'loreInsertDetail'), p('hooks', 'loreHooks')],
}

export function inlineEditPresetsFor(mode: InlineEditMode, hasSelection: boolean): readonly InlineEditPreset[] {
  return hasSelection ? REWRITE_PRESETS[mode] : INSERT_PRESETS[mode]
}

export const INLINE_EDIT_BEFORE_BUDGET = 2000
export const INLINE_EDIT_AFTER_BUDGET = 1500
export const INLINE_EDIT_MAX_LORE_IDS = 6

/** Extracts bounded unique Lore IDs from the selection and nearby context, prioritizing the selection. */
export function matchInlineEditLoreIds(matcher: LoreEntityMatcher | null, selection: string, before: string, after: string, maxItems = INLINE_EDIT_MAX_LORE_IDS): string[] {
  if (!matcher?.hasTerms || maxItems <= 0) return []
  const seen = new Set<string>()
  for (const slice of [selection, before.slice(-800), after.slice(0, 600)]) {
    if (!slice || seen.size >= maxItems) continue
    for (const m of matcher.findMatches(slice)) {
      seen.add(m.itemId)
      if (seen.size >= maxItems) break
    }
  }
  return [...seen]
}

export const LORE_PROTAGONIST_TAG = '主角'

export const splitLoreTags = (value: string): string[] => value.split(/[，,]/).map(t => t.trim()).filter(Boolean)
export const isLoreProtagonistTag = (tag: string): boolean => {
  const n = tag.trim().toLowerCase()
  return n === LORE_PROTAGONIST_TAG || n === 'protagonist'
}
export const hasLoreProtagonistTag = (tags: readonly string[]): boolean => tags.some(isLoreProtagonistTag)
export const toggleLoreProtagonistTag = (tags: readonly string[]): string[] =>
  hasLoreProtagonistTag(tags) ? tags.filter(t => !isLoreProtagonistTag(t)) : [...tags, LORE_PROTAGONIST_TAG]

import { fontStackFor } from './font-size-steps'

export const DEFAULT_SOURCE_EDITOR_FONT = 'mono'

const listeners = new Set<() => void>()
let currentFontFamily = fontStackFor(DEFAULT_SOURCE_EDITOR_FONT, DEFAULT_SOURCE_EDITOR_FONT)

/** Returns the literal stack Monaco needs for reliable glyph measurement. */
export const getSourceEditorFontFamily = () => currentFontFamily
/** Subscribes mounted Monaco editors so a saved setting triggers updateOptions. */
export const subscribeSourceEditorFont = (listener: () => void) => { listeners.add(listener); return () => listeners.delete(listener) }
/** Resolves one persisted preset or local family and publishes only real changes. */
export function setSourceEditorFont(font?: string | null) {
  const next = fontStackFor(font, DEFAULT_SOURCE_EDITOR_FONT)
  if (next === currentFontFamily) return
  currentFontFamily = next
  listeners.forEach(fn => fn())
}

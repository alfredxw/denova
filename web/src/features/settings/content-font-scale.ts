export interface ContentFontScale { sourceEditor: number; terminal: number }

const listeners = new Set<() => void>()
let currentScale: ContentFontScale = { sourceEditor: 14, terminal: 12 }
const roundPx = (v: number) => Math.round(v * 10) / 10

export const getContentFontScale = (): ContentFontScale => currentScale
export const subscribeContentFontScale = (listener: () => void) => { listeners.add(listener); return () => listeners.delete(listener) }

/** Publishes the content ramp used by canvas-backed editors and terminals. */
export function setContentFontScale(readingFontSize: number): ContentFontScale {
  const ratio = readingFontSize / 18
  const next: ContentFontScale = { sourceEditor: roundPx(14 * ratio), terminal: roundPx(12 * ratio) }
  if (next.sourceEditor === currentScale.sourceEditor && next.terminal === currentScale.terminal) return currentScale
  currentScale = next
  listeners.forEach(fn => fn())
  return currentScale
}

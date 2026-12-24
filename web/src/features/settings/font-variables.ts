import { setContentFontScale } from './content-font-scale'
import { DEFAULT_READING_FONT_SIZE, DEFAULT_UI_FONT_SIZE, fontStackFor } from './font-size-steps'
import { getSourceEditorFontFamily, setSourceEditorFont } from './source-editor-font'
import type { Settings } from './types'

export interface FontSettingsInput {
  uiFont?: string | null; uiFontSize?: number | null; readingFont?: string | null
  readingFontSize?: number | null; sourceEditorFont?: string | null
}

const UI_RAMP = [
  ['nano', 10, 14], ['micro', 12, 16], ['compact', 13, 18], ['body', 14, 20],
  ['large', 16, 22], ['title', 18, 24], ['heading', 20, 28], ['display', 24, 32],
] as const
const ALIAS_TOKENS = [['--nova-ui', 'body'], ['--nova-ui-sm', 'large'], ['--nova-ui-compact', 'compact'], ['--nova-ui-micro', 'micro']] as const

const setPx = (name: string, value: number) => document.documentElement.style.setProperty(name, `${value}px`)
const clampSize = (v: unknown, min: number, max: number, fb: number) => {
  const n = typeof v === 'number' ? v : Number(v)
  return Number.isFinite(n) ? Math.min(max, Math.max(min, Math.round(n))) : fb
}

export const fontSettingsFromEffective = (effective?: Settings | null): FontSettingsInput => ({
  uiFont: effective?.ui_font_family, uiFontSize: effective?.ui_font_size,
  readingFont: effective?.reading_font_family, readingFontSize: effective?.reading_font_size,
  sourceEditorFont: effective?.source_editor_font_family,
})

export function applyFontSettings(settings: FontSettingsInput) {
  if (typeof document === 'undefined') return
  document.documentElement.style.setProperty('--nova-ui-font-family', fontStackFor(settings.uiFont, 'apple-system'))
  applyReadingTypographySettings(settings)
  setSourceEditorFont(settings.sourceEditorFont)
  document.documentElement.style.setProperty('--nova-source-editor-font-family', getSourceEditorFontFamily())
  applyUIFontSize(settings.uiFontSize)
}

export function applyUIFontSize(value: number | null | undefined) {
  if (typeof document === 'undefined') return
  const ratio = clampSize(value, 11, 18, DEFAULT_UI_FONT_SIZE) / DEFAULT_UI_FONT_SIZE
  const ramp: Record<string, { size: number; lh: number }> = {}
  for (const [name, size, lh] of UI_RAMP) {
    const token = { size: Math.max(10, Math.round(size * ratio * 10) / 10), lh: Math.max(14, Math.round(lh * ratio * 10) / 10) }
    ramp[name] = token
    setPx(`--nova-ui-${name}-font-size`, token.size)
    setPx(`--nova-ui-${name}-line-height`, token.lh)
  }
  for (const [prefix, key] of ALIAS_TOKENS) {
    setPx(`${prefix}-font-size`, ramp[key].size)
    setPx(`${prefix}-line-height`, ramp[key].lh)
  }
}

export function applyReadingTypographySettings(settings: Pick<FontSettingsInput, 'readingFont' | 'readingFontSize'>) {
  if (typeof document === 'undefined') return
  const size = clampSize(settings.readingFontSize, 14, 28, DEFAULT_READING_FONT_SIZE)
  const scale = setContentFontScale(size)
  document.documentElement.style.setProperty('--nova-reading-font-family', fontStackFor(settings.readingFont, 'apple-system'))
  setPx('--nova-reading-font-size', size)
  setPx('--nova-source-editor-font-size', scale.sourceEditor)
  setPx('--nova-terminal-font-size', scale.terminal)
}

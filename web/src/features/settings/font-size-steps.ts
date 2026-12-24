export const DEFAULT_UI_FONT_SIZE = 14
export const DEFAULT_READING_FONT_SIZE = 18

/** Stable persisted pixel values behind the user-facing Dynamic Type-style steps. */
export const UI_FONT_SIZE_STEPS = [11, 12, 13, DEFAULT_UI_FONT_SIZE, 15, 16, 18] as const
export const READING_FONT_SIZE_STEPS = [14, 16, 17, DEFAULT_READING_FONT_SIZE, 20, 23, 28] as const
export const TEXT_SIZE_LABEL_KEYS = [
  'settings.textSize.smallest', 'settings.textSize.smaller', 'settings.textSize.small',
  'settings.textSize.default', 'settings.textSize.large', 'settings.textSize.larger', 'settings.textSize.largest',
] as const

export function nearestFontSizeStepIndex(value: number | null | undefined, steps: readonly number[], fallback: number) {
  const target = typeof value === 'number' && Number.isFinite(value) ? value : fallback
  return steps.reduce((best, step, i) => Math.abs(step - target) < Math.abs(steps[best] - target) ? i : best, 0)
}

export interface FontOption { value: string; labelKey: string; stack: string }
export const CUSTOM_FONT_PREFIX = 'custom:'
export const MAX_CUSTOM_FONT_FAMILY_LENGTH = 200
const INVALID_FONT_CHARS = /[\u0000-\u001f\u007f-\u009f]/

export const FONT_OPTIONS: FontOption[] = [
  { value: 'system-sans', labelKey: 'settings.font.systemSans', stack: '-apple-system, BlinkMacSystemFont, "SF Pro Text", "SF Pro Display", "PingFang SC", "HarmonyOS Sans SC", "MiSans", "Microsoft YaHei UI", "Microsoft YaHei", "Noto Sans CJK SC", sans-serif' },
  { value: 'humanist-sans', labelKey: 'settings.font.humanistSans', stack: '"Inter", "Aptos", "Segoe UI Variable", "Segoe UI", "PingFang SC", "Microsoft YaHei UI", "Noto Sans CJK SC", sans-serif' },
  { value: 'apple-system', labelKey: 'settings.font.appleSystem', stack: '"SF Pro Text", "SF Pro Display", "PingFang SC", "Hiragino Sans GB", -apple-system, BlinkMacSystemFont, sans-serif' },
  { value: 'microsoft-yahei', labelKey: 'settings.font.microsoftYahei', stack: '"Microsoft YaHei UI", "Microsoft YaHei", "Segoe UI", "Noto Sans CJK SC", sans-serif' },
  { value: 'source-han-serif', labelKey: 'settings.font.sourceHanSerif', stack: '"Source Han Serif SC", "Noto Serif CJK SC", "Songti SC", "STSong", "SimSun", serif' },
  { value: 'system-serif', labelKey: 'settings.font.systemSerif', stack: '"Songti SC", "STSong", "Noto Serif CJK SC", "Source Han Serif SC", Georgia, serif' },
  { value: 'lxgw-wenkai', labelKey: 'settings.font.lxgwWenkai', stack: '"LXGW WenKai Screen", "LXGW WenKai", "霞鹜文楷屏幕阅读版", "霞鹜文楷", "Kaiti SC", "KaiTi", serif' },
  { value: 'mono', labelKey: 'settings.font.mono', stack: '"SFMono-Regular", "SF Mono", "Cascadia Mono", "Cascadia Code", "JetBrains Mono", "Sarasa Mono SC", "Noto Sans Mono CJK SC", Menlo, Monaco, Consolas, "Liberation Mono", "Noto Sans SC", "Microsoft YaHei UI", "Microsoft YaHei", "PingFang SC", monospace' },
]

const normalizeCustomFamily = (v: string) => {
  const s = v.trim()
  return !s || s.length > MAX_CUSTOM_FONT_FAMILY_LENGTH || INVALID_FONT_CHARS.test(s) ? null : s
}

/** Creates the persisted identifier for one local family, never an arbitrary CSS stack. */
export const customFontValue = (family: string): string | null => {
  const n = normalizeCustomFamily(family)
  return n ? `${CUSTOM_FONT_PREFIX}${n}` : null
}
export const customFontFamilyFromValue = (value?: string | null): string | null =>
  value?.startsWith(CUSTOM_FONT_PREFIX) ? normalizeCustomFamily(value.slice(CUSTOM_FONT_PREFIX.length)) : null
export const fontLabelKeyFor = (value?: string | null) => FONT_OPTIONS.find(o => o.value === value)?.labelKey

export function fontStackFor(value?: string | null, fallback = 'system-sans') {
  const fb = FONT_OPTIONS.find(o => o.value === fallback) || FONT_OPTIONS[0]
  const custom = customFontFamilyFromValue(value)
  if (custom) return `"${custom.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}", ${fb.stack}`
  return FONT_OPTIONS.find(o => o.value === value)?.stack || fb.stack
}

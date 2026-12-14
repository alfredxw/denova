export type PresetConfigViewMode = 'visual' | 'json'

const VIEW_STORAGE_KEY = 'nova.settingPanel.presetConfigView.v1'

export const formatPresetJSON = (value: unknown) => JSON.stringify(value || {}, null, 2)
export const isPlainObject = (value: unknown): value is Record<string, unknown> =>
  Boolean(value) && typeof value === 'object' && !Array.isArray(value)

export function loadPresetConfigViewMode(sectionId: string): PresetConfigViewMode {
  if (typeof window === 'undefined') return 'visual'
  try {
    const parsed = JSON.parse(window.localStorage.getItem(VIEW_STORAGE_KEY) || '{}') as Record<string, PresetConfigViewMode>
    return parsed[sectionId] === 'json' ? 'json' : 'visual'
  } catch {
    return 'visual'
  }
}

export function savePresetConfigViewMode(sectionId: string, mode: PresetConfigViewMode) {
  if (typeof window === 'undefined') return
  try {
    const parsed = JSON.parse(window.localStorage.getItem(VIEW_STORAGE_KEY) || '{}') as Record<string, PresetConfigViewMode>
    window.localStorage.setItem(VIEW_STORAGE_KEY, JSON.stringify({ ...parsed, [sectionId]: mode }))
  } catch { /* view preference is optional */ }
}

export function parseNumberInput(value: string) {
  const trimmed = value.trim()
  if (!trimmed) return undefined
  const parsed = Number(trimmed)
  return Number.isFinite(parsed) ? parsed : undefined
}

export const splitListInput = (value: string) => value.split(/[，,\n]/).map((s) => s.trim()).filter(Boolean)
export const joinListInput = (value: string[] | undefined) => (value || []).join('，')
export const nextPresetId = (prefix: string) => `${prefix}-${Date.now().toString(36)}`
export const itemKey = (item: { id?: string }, index: number, prefix: string) => item.id || `${prefix}-${index}`

export function cloneWithNewId<T extends { id?: string; name?: string }>(item: T, fallbackPrefix: string): T {
  return {
    ...item,
    id: `${item.id || fallbackPrefix}-copy-${Date.now().toString(36)}`,
    name: item.name ? `${item.name} Copy` : undefined,
  }
}

import type { LoreItem } from '@/lib/api'

export const IMPORTANCE_OPTIONS = [{ value: 'major' }, { value: 'important' }, { value: 'minor' }] as const
export const LOAD_MODE_OPTIONS = [{ value: 'resident' }, { value: 'auto' }, { value: 'manual' }] as const
export const LORE_RESIDENT_TOTAL_WARNING_BYTES = 32 * 1024

const translateOrFallback = (key: string, fallback: string, t: (k: string) => string) => {
  const label = t(key)
  return label === key ? t(fallback) : label
}

export const loreTypeLabel = (type: LoreItem['type'], t: (k: string) => string) =>
  translateOrFallback(`lore.type.${type}`, 'lore.type.default', t)

export const loreImportanceLabel = (importance: LoreItem['importance'], t: (k: string) => string) =>
  translateOrFallback(`lore.importance.${importance}`, 'lore.importance.important', t)

export const loreLoadModeLabel = (loadMode: LoreItem['load_mode'] | undefined, t: (k: string) => string) =>
  translateOrFallback(`lore.loadMode.${loadMode || 'auto'}`, 'lore.loadMode.auto', t)

export const loadModeDescription = (loadMode: LoreItem['load_mode'] | undefined, t: (k: string) => string) =>
  t(loadMode === 'resident' ? 'settingPanel.lore.residentDesc'
    : loadMode === 'manual' ? 'settingPanel.lore.manualDesc'
      : loadMode === 'auto' ? 'settingPanel.lore.autoDesc'
        : 'settingPanel.lore.indexDesc')

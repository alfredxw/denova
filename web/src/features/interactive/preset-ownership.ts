export type PresetResourceKind = 'teller' | 'event' | 'rule' | 'actor-state' | 'director' | 'image'
export type PresetUsageMode = 'writing' | 'game'

/** All preset catalogs are user-wide resources, independent of the active Project. */
export const PRESET_RESOURCE_SCOPE = 'global'

const SHARED_KINDS = new Set<PresetResourceKind>(['teller', 'image'])
export const presetModuleOwnership = (kind: PresetResourceKind) => (SHARED_KINDS.has(kind) ? 'shared' : 'gameOnly') as 'shared' | 'gameOnly'
export const presetResourceVisibleInMode = (kind: PresetResourceKind, mode: PresetUsageMode) => SHARED_KINDS.has(kind) || mode === 'game'

import { modelProfileID, modelProfileLabel, modelProfilesWithDefault, selectableModelProfiles } from './model-profiles'
import type { LayeredSettings } from './types'

export interface ModelProfileOption { id: string; label: string; modelLabel: string }

export function buildModelProfileOptions(
  settings: LayeredSettings | null,
  t: (key: string, options?: Record<string, unknown>) => string,
): ModelProfileOption[] {
  if (!settings) return []
  const profiles = new Map<string, string>()
  for (const p of selectableModelProfiles(settings.effective)) {
    const id = modelProfileID(p)
    if (id) profiles.set(id, modelProfileLabel(p))
  }
  if (modelProfilesWithDefault(settings.effective).length === 0) profiles.set('default', t('chat.modelProfile.defaultModel'))
  return Array.from(profiles, ([id, modelLabel]) => ({
    id, modelLabel,
    label: id === 'default' ? t('chat.modelProfile.defaultProfile', { label: modelLabel }) : t('chat.modelProfile.profile', { id, label: modelLabel }),
  }))
}

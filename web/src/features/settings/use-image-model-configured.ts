import { useQuery } from '@tanstack/react-query'
import { queryClient } from '@/lib/query-client'
import { hasConfiguredImageModel } from './image-profiles'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, settingsQueryOptions } from './query'

/** Share live model availability between image controls and generation actions. */
export const useImageModelConfigured = (projectId?: string): boolean =>
  hasConfiguredImageModel(useQuery(settingsQueryOptions(projectId ? projectSettingsTarget(projectId) : GLOBAL_SETTINGS_TARGET), queryClient).data?.effective)
